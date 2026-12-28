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
	c.text(17, box.x+24, box.y+20, colErr, "警告")
	c.text(14, box.x+24, box.y+56, colText, "确定要停止当前操作吗？")
	c.text(13, box.x+24, box.y+84, colMuted, fitText(13, "停止可能导致镜像不完整或目标磁盘数据不完整。", box.w-48))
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
	x := 28
	y := 52
	c.text(16, x, y, colText, fitText(16, f.title, W-56))
	y += 26
	elapsed := time.Since(f.start).Round(time.Second)
	info := fmt.Sprintf("总用时 %s    总进度 %.0f%%    读取 %s/s    写入 %s/s",
		formatClock(elapsed), a.prog.overall, fmtSize(uint64(a.prog.readSpeed)), fmtSize(uint64(a.prog.writeSpeed)))
	if f.kind == "backup" && f.outPath != "" {
		if sz, ok := liveBackupSize(f.outPath); ok {
			info += "    镜像大小 " + fmtSize(sz)
		}
	}
	c.text(12, x, y, colMuted, fitText(12, info, W-56))

	stageTop := y + 22
	bottomY := H - 16 - 38
	stageBottom := bottomY - 10
	avail := stageBottom - stageTop
	if avail < 40 {
		avail = 40
	}
	stages := a.prog.stages
	n := len(stages)
	rowH := 30
	if n > 0 && n*rowH > avail {
		rowH = avail / n
		if rowH < 20 {
			rowH = 20
		}
	}
	nameW := (W - 56) * 34 / 100
	barW := (W - 56) * 20 / 100
	barX := x + nameW + 12
	pctX := barX + barW + 10
	elapsedX := W - 24 - 56
	for i, st := range stages {
		ry := stageTop + i*rowH
		top := ry + (rowH-16)/2
		nameCol := colText
		if st.status == stageWait {
			nameCol = colMuted
		}
		c.text(12, x, top, nameCol, fitText(12, st.name, nameW))

		bar := rect{barX, ry + (rowH-8)/2, barW, 8}
		c.rbox(bar.x, bar.y, bar.w, bar.h, 4, colInput, colBorder)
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
			c.rrect(bar.x+1, bar.y+1, pw, bar.h-2, 3, fillCol)
		}
		pctText := ""
		switch st.status {
		case stageWait:
			pctText = "等待"
		case stageRunning:
			if st.frac > 0 {
				pctText = fmt.Sprintf("%.0f%%", st.frac*100)
			} else {
				pctText = "进行中"
			}
		case stageDone:
			pctText = "完成"
		case stageFail:
			pctText = "失败"
		}
		c.text(11, pctX, top, colMuted, pctText)
		el := st.elapsed
		if st.status == stageRunning && !st.start.IsZero() {
			el = time.Since(st.start)
		}
		if st.status == stageWait {
			c.text(11, elapsedX, top, colMuted, "--:--")
		} else {
			c.text(11, elapsedX, top, colMuted, formatClock(el))
		}
	}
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
		c.text(18, x, y, titleCol, fitText(18, f.title, maxW))
		y += 40
		if f.phase == flowConfirm {
			for _, raw := range f.lines {
				for _, ln := range wrapText(14, raw, maxW) {
					c.text(14, x, y, colText, ln)
					y += 24
				}
			}
		} else {
			for _, ln := range wrapText(14, f.resultMsg, maxW) {
				c.text(14, x, y, colText, ln)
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
