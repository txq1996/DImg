package main

import (
	"fmt"
	"os"
	"time"

	"github.com/jezek/xgb/xproto"
)

const (
	flowConfirm = iota
	flowRunning
	flowDone
	flowError
)

const (
	stageWait = iota
	stageRunning
	stageDone
	stageFail
)

// stageItem 表示备份/恢复过程中的一个阶段（磁盘头部、某分区或扩容步骤）。
type stageItem struct {
	name    string
	status  int
	frac    float64
	start   time.Time
	elapsed time.Duration
	size    uint64
}

// opFlow 表示在主窗口内容区原地显示的备份/恢复流程（确认 / 进度 / 结果），不使用弹窗（停止警告除外）。
type opFlow struct {
	kind        string
	phase       int
	title       string
	lines       []string
	okText      string
	cancelText  string
	danger      bool
	start       time.Time
	resultMsg   string
	resultErr   bool
	onConfirm   func()
	onCancel    func()
	outPath     string // 备份输出镜像路径（用于实时显示镜像大小）
	stopConfirm bool   // 是否显示停止警告确认框
}

func (a *App) flowButtonRects() (cancel, ok rect, hasCancel, hasOK bool) {
	bottomY := a.winH - 16 - 38
	btnW := 120
	switch a.flow.phase {
	case flowConfirm:
		ok = rect{a.winW - 24 - btnW, bottomY, btnW, 38}
		cancel = rect{ok.x - 10 - btnW, bottomY, btnW, 38}
		return cancel, ok, true, true
	case flowRunning:
		cancel = rect{a.winW - 24 - btnW, bottomY, btnW, 38}
		return cancel, ok, true, false
	default:
		ok = rect{a.winW - 24 - btnW, bottomY, btnW, 38}
		return cancel, ok, false, true
	}
}

func (a *App) stopDialogRects() (cont, stop, box rect) {
	w, h := 480, 200
	box = rect{(a.winW - w) / 2, (a.winH - h) / 2, w, h}
	btnY := box.y + h - 24 - 38
	stop = rect{box.x + w - 24 - 110, btnY, 110, 38}
	cont = rect{stop.x - 12 - 110, btnY, 110, 38}
	return
}

func formatClock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d.Seconds())
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

func (a *App) renderStopWarning(c *canvas) {
	cont, stop, box := a.stopDialogRects()
	c.blend(0, 0, a.winW, a.winH, colBg, 170)
	c.rbox(box.x, box.y, box.w, box.h, 8, colPanel, colBorder)
	c.text(fontTitle, box.x+24, box.y+20, colErr, "警告")
	c.text(fontBody, box.x+24, box.y+56, colText, "确定要停止当前操作吗？")
	c.text(fontSmall, box.x+24, box.y+84, colMuted, fitText(fontSmall, "停止可能导致镜像不完整或目标磁盘数据不完整。", box.w-48))
	drawButton(c, cont, "继续运行", btnSecondary, false)
	drawButton(c, stop, "停止", btnDanger, false)
}

func liveBackupSize(path string) (uint64, bool) {
	for _, p := range []string{path + ".partial", path} {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return uint64(fi.Size()), true
		}
	}
	return 0, false
}

func (a *App) renderFlowProgress(c *canvas) {
	f := a.flow
	W, H := a.winW, a.winH
	x := 32
	y := 50
	c.text(fontTitle, x, y, colText, fitText(fontTitle, f.title, W-2*x))
	y += 28
	elapsed := time.Since(f.start).Round(time.Second)
	info := fmt.Sprintf("总用时 %s    总进度 %.0f%%    读取 %s/s    写入 %s/s",
		formatClock(elapsed), a.prog.overall, fmtSize(uint64(a.prog.readSpeed)), fmtSize(uint64(a.prog.writeSpeed)))
	if f.kind == "backup" && f.outPath != "" {
		if sz, ok := liveBackupSize(f.outPath); ok {
			info += "    镜像大小 " + fmtSize(sz)
		}
	}
	c.text(fontSmall, x, y, colMuted, fitText(fontSmall, info, W-2*x))

	// 与“修改”页一致：表头 + 圆角行卡片。
	rowX := 24
	rowW := W - 48
	bottomY := H - 16 - 38
	dividerY := bottomY - 12
	listBottom := dividerY - 8
	colHdrY := y + 26
	listTop := colHdrY + 20
	avail := listBottom - listTop
	if avail < 40 {
		avail = 40
	}

	nameX := rowX + 12
	nameW := rowW * 30 / 100
	rightX := rowX + rowW - 12
	timeW := tw(fontSmall, "00:00")
	statusW := tw(fontSmall, "进行中")
	sizeW := tw(fontSmall, "9999.9 GB")
	timeRight := rightX
	statusRight := timeRight - timeW - 14
	sizeX := nameX + nameW + 16
	barX := sizeX + sizeW + 16
	barRight := statusRight - statusW - 14
	barW := barRight - barX
	if barW < 60 {
		barW = 60
	}

	c.text(fontSmall, nameX, colHdrY, colMuted, "阶段 / 分区")
	c.text(fontSmall, sizeX, colHdrY, colMuted, "大小")
	c.text(fontSmall, barX, colHdrY, colMuted, "进度")
	c.text(fontSmall, statusRight-tw(fontSmall, "状态"), colHdrY, colMuted, "状态")
	c.text(fontSmall, timeRight-tw(fontSmall, "用时"), colHdrY, colMuted, "用时")

	stages := a.prog.stages
	n := len(stages)
	rowH, rowStep := edRowH, edRowStep
	if n > 0 && n*rowStep > avail {
		rowStep = avail / n
		if rowStep < 22 {
			rowStep = 22
		}
		rowH = rowStep - 4
	}

	for i, st := range stages {
		rowY := listTop + i*rowStep
		if rowY+rowH > listBottom {
			break
		}
		c.rrect(rowX, rowY, rowW, rowH, 6, colPanel)

		nameCol := colText
		if st.status == stageWait {
			nameCol = colMuted
		}
		c.text(fontBody, nameX, vtop(fontBody, rowY, rowH), nameCol, fitText(fontBody, st.name, nameW))

		sizeText := "—"
		if st.size > 0 {
			sizeText = fmtSize(st.size)
		}
		c.text(fontSmall, sizeX, vtop(fontSmall, rowY, rowH), colMuted, fitText(fontSmall, sizeText, sizeW))

		barH := 10
		if rowH < 30 {
			barH = 8
		}
		rad := barH / 2
		bar := rect{barX, rowY + (rowH-barH)/2, barW, barH}
		c.rbox(bar.x, bar.y, bar.w, bar.h, rad, colInput, colBorder)
		fr := st.frac
		if st.status == stageDone || st.status == stageFail {
			fr = 1
		}
		if fr < 0 {
			fr = 0
		}
		if fr > 1 {
			fr = 1
		}
		if pw := int(float64(barW-2) * fr); pw > 0 {
			fillCol := colAccent
			if st.status == stageDone {
				fillCol = colOk
			} else if st.status == stageFail {
				fillCol = colDanger
			}
			c.rrect(bar.x+1, bar.y+1, pw, bar.h-2, rad-1, fillCol)
		}

		pctText := "等待"
		statusCol := colMuted
		switch st.status {
		case stageRunning:
			if st.frac > 0 {
				pctText = fmt.Sprintf("%.0f%%", st.frac*100)
			} else {
				pctText = "进行中"
			}
			statusCol = colAccent
		case stageDone:
			pctText = "完成"
			statusCol = colOk
		case stageFail:
			pctText = "失败"
			statusCol = colErr
		}
		textTop := vtop(fontSmall, rowY, rowH)
		c.text(fontSmall, statusRight-tw(fontSmall, pctText), textTop, statusCol, pctText)

		el := st.elapsed
		if st.status == stageRunning && !st.start.IsZero() {
			el = time.Since(st.start)
		}
		timeText := formatClock(el)
		if st.status == stageWait {
			timeText = "--:--"
		}
		c.text(fontSmall, timeRight-tw(fontSmall, timeText), textTop, colMuted, timeText)
	}

	c.fill(24, dividerY, W-48, 1, colBorder)
}

func (a *App) renderFlow(c *canvas) {
	f := a.flow
	if f == nil {
		return
	}
	W := a.winW
	x := 32
	maxW := W - 64

	if f.phase == flowRunning {
		a.renderFlowProgress(c)
	} else {
		y := 58
		titleCol := colText
		if f.phase == flowError || (f.phase == flowDone && f.resultErr) {
			titleCol = colErr
		}
		c.text(fontTitle, x, y, titleCol, fitText(fontTitle, f.title, maxW))
		y += 40
		if f.phase == flowConfirm {
			for _, raw := range f.lines {
				for _, ln := range wrapText(fontBody, raw, maxW) {
					c.text(fontBody, x, y, colText, ln)
					y += 24
				}
			}
		} else {
			for _, ln := range wrapText(fontBody, f.resultMsg, maxW) {
				c.text(fontBody, x, y, colText, ln)
				y += 24
			}
		}
	}

	cancel, ok, hasCancel, hasOK := a.flowButtonRects()
	if hasCancel {
		if f.phase == flowRunning {
			drawButton(c, cancel, "停止", btnDanger, false)
		} else {
			label := f.cancelText
			if label == "" {
				label = "取消"
			}
			drawButton(c, cancel, label, btnSecondary, false)
		}
	}
	if hasOK {
		label := f.okText
		if label == "" {
			label = "确定"
		}
		st := btnPrimary
		if f.danger {
			st = btnDanger
		}
		drawButton(c, ok, label, st, false)
	}
	if f.stopConfirm {
		a.renderStopWarning(c)
	}
}

func (a *App) flowClick(x, y int, btn xproto.Button) {
	f := a.flow
	if f == nil {
		return
	}
	if f.stopConfirm {
		if btn != 1 {
			return
		}
		cont, stop, _ := a.stopDialogRects()
		if cont.hit(x, y) {
			f.stopConfirm = false
			a.dirtyMain = true
			return
		}
		if stop.hit(x, y) {
			f.stopConfirm = false
			if f.onCancel != nil {
				f.onCancel()
			}
			a.dirtyMain = true
		}
		return
	}
	if btn != 1 {
		return
	}
	cancel, ok, hasCancel, hasOK := a.flowButtonRects()
	if hasCancel && cancel.hit(x, y) {
		switch f.phase {
		case flowConfirm:
			a.flow = nil
			a.dirtyMain = true
		case flowRunning:
			f.stopConfirm = true
			a.dirtyMain = true
		}
		return
	}
	if hasOK && ok.hit(x, y) {
		if f.phase == flowConfirm && f.onConfirm != nil {
			f.onConfirm()
			return
		}
		a.flow = nil
		a.dirtyMain = true
	}
}

func (a *App) flowKey(ks xproto.Keysym) {
	f := a.flow
	if f == nil {
		return
	}
	if f.stopConfirm {
		if ks == ksEscape || ks == ksReturn || ks == ksKPEnter {
			f.stopConfirm = false
			a.dirtyMain = true
		}
		return
	}
	if f.phase == flowRunning {
		if ks == ksEscape {
			f.stopConfirm = true
			a.dirtyMain = true
		}
		return
	}
	if ks != ksEscape && ks != ksReturn && ks != ksKPEnter {
		return
	}
	if f.phase == flowConfirm {
		if ks == ksEscape {
			a.flow = nil
			a.dirtyMain = true
			return
		}
		if f.onConfirm != nil {
			f.onConfirm()
		}
		return
	}
	a.flow = nil
	a.dirtyMain = true
}
