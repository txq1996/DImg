package main

import (
	"fmt"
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
	logScroll   int  // 日志向上滚动的行数（0 表示自动跟随末尾）
	stopConfirm bool // 是否显示停止警告确认框
}

func (a *App) flowButtonRects() (cancel, ok rect, hasCancel, hasOK bool) {
	bottomY := a.winH - 22 - 42
	btnW := 130
	switch a.flow.phase {
	case flowConfirm:
		ok = rect{a.winW - 32 - btnW, bottomY, btnW, 42}
		cancel = rect{ok.x - 12 - btnW, bottomY, btnW, 42}
		return cancel, ok, true, true
	case flowRunning:
		cancel = rect{a.winW - 32 - btnW, bottomY, btnW, 42}
		return cancel, ok, true, false
	default:
		ok = rect{a.winW - 32 - btnW, bottomY, btnW, 42}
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

func (a *App) renderFlowProgress(c *canvas) {
	f := a.flow
	W, H := a.winW, a.winH
	x := 32
	y := 66
	c.text(17, x, y, colText, fitText(17, f.title, W-64))
	y += 32
	elapsed := time.Since(f.start).Round(time.Second)
	c.text(13, x, y, colMuted, fmt.Sprintf("总用时 %s    总进度 %.0f%%", formatClock(elapsed), a.prog.overall))

	stageTop := y + 26
	bottomY := H - 22 - 42
	logBottom := bottomY - 12
	avail := logBottom - stageTop
	if avail < 100 {
		avail = 100
	}
	stages := a.prog.stages
	n := len(stages)
	rowH := 30
	maxStageH := avail - 100
	if maxStageH < 60 {
		maxStageH = 60
	}
	if n*rowH > maxStageH && n > 0 {
		rowH = maxStageH / n
		if rowH < 20 {
			rowH = 20
		}
	}
	// 分区进度列表
	nameW := (W - 64) * 34 / 100
	barW := (W - 64) * 20 / 100
	barX := x + nameW + 14
	pctX := barX + barW + 10
	elapsedX := W - 32 - 64
	for i, st := range stages {
		ry := stageTop + i*rowH
		top := ry + (rowH-18)/2
		name := fitText(13, st.name, nameW)
		nameCol := colText
		if st.status == stageWait {
			nameCol = colMuted
		}
		c.text(13, x, top, nameCol, name)

		barY := ry + (rowH-10)/2
		bar := rect{barX, barY, barW, 10}
		c.rbox(bar.x, bar.y, bar.w, bar.h, 5, colInput, colBorder)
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
		pw := int(float64(barW-2) * fr)
		if pw > 0 {
			fillCol := colAccent
			if st.status == stageDone {
				fillCol = colOk
			} else if st.status == stageFail {
				fillCol = colDanger
			}
			c.rrect(bar.x+1, bar.y+1, pw, bar.h-2, 4, fillCol)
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
		c.text(12, pctX, top, colMuted, pctText)
		el := st.elapsed
		if st.status == stageRunning && !st.start.IsZero() {
			el = time.Since(st.start)
		}
		if st.status == stageWait {
			c.text(12, elapsedX, top, colMuted, "--:--")
		} else {
			c.text(12, elapsedX, top, colMuted, formatClock(el))
		}
	}

	// 实时日志区域
	logTop := stageTop + n*rowH + 10
	if n == 0 {
		logTop = stageTop + 10
	}
	c.text(13, x, logTop, colMuted, "实时日志")
	logBox := rect{x, logTop + 20, W - 64, logBottom - (logTop + 20)}
	if logBox.h < 40 {
		logBox.h = 40
	}
	c.rbox(logBox.x, logBox.y, logBox.w, logBox.h, 6, colInput, colBorder)
	logs := a.prog.logs
	lineH := 18
	visible := (logBox.h - 12) / lineH
	if visible < 1 {
		visible = 1
	}
	maxScroll := len(logs) - visible
	if maxScroll < 0 {
		maxScroll = 0
	}
	if f.logScroll > maxScroll {
		f.logScroll = maxScroll
	}
	if f.logScroll < 0 {
		f.logScroll = 0
	}
	end := len(logs) - f.logScroll
	if end < 0 {
		end = 0
	}
	start := end - visible
	if start < 0 {
		start = 0
	}
	ly := logBox.y + 6
	for i := start; i < end; i++ {
		c.text(12, logBox.x+10, ly, colMuted, fitText(12, logs[i], logBox.w-20))
		ly += lineH
	}
	if len(logs) == 0 {
		c.text(12, logBox.x+10, ly, colMuted, "等待输出...")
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
		y := 72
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
	if btn == 4 || btn == 5 {
		if f.phase == flowRunning {
			if btn == 4 {
				f.logScroll += 3
			} else {
				f.logScroll -= 3
				if f.logScroll < 0 {
					f.logScroll = 0
				}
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
