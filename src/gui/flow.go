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

// opFlow 表示在主窗口内容区原地显示的备份/恢复流程（确认 / 进度 / 结果），不使用弹窗。
type opFlow struct {
	kind       string
	phase      int
	title      string
	lines      []string
	okText     string
	cancelText string
	danger     bool
	start      time.Time
	resultMsg  string
	resultErr  bool
	onConfirm  func()
	onCancel   func()
}

func (a *App) flowButtonRects() (cancel, ok rect, hasCancel, hasOK bool) {
	bottomY := a.winH - 12 - 20 - 42
	okW := 130
	switch a.flow.phase {
	case flowConfirm:
		ok = rect{a.winW - 32 - okW, bottomY, okW, 42}
		cancel = rect{ok.x - 12 - okW, bottomY, okW, 42}
		return cancel, ok, true, true
	case flowRunning:
		cancel = rect{a.winW - 32 - okW, bottomY, okW, 42}
		return cancel, ok, true, false
	default:
		ok = rect{a.winW - 32 - okW, bottomY, okW, 42}
		return cancel, ok, false, true
	}
}

func (a *App) renderFlow(c *canvas) {
	f := a.flow
	if f == nil {
		return
	}
	W := a.winW
	x := 36
	maxW := W - 72
	y := 80

	titleCol := colText
	if f.phase == flowError || (f.phase == flowDone && f.resultErr) {
		titleCol = colErr
	}
	c.text(18, x, y, titleCol, fitText(18, f.title, maxW))
	y += 40

	switch f.phase {
	case flowConfirm:
		for _, raw := range f.lines {
			for _, ln := range wrapText(14, raw, maxW) {
				c.text(14, x, y, colText, ln)
				y += 24
			}
		}
	case flowRunning:
		elapsed := time.Since(f.start).Round(time.Second)
		status := fmt.Sprintf("%s   已用时 %s", a.prog.stageName, elapsed)
		if a.prog.frac > 0 {
			status = fmt.Sprintf("%s  %.0f%%   已用时 %s", a.prog.stageName, a.prog.frac*100, elapsed)
		}
		c.text(15, x, y, colText, fitText(15, status, maxW))
		y += 30
		bar := rect{x, y, maxW, 14}
		c.rbox(bar.x, bar.y, bar.w, bar.h, 7, colInput, colBorder)
		pw := int(float64(maxW-4) * a.prog.overall / 100)
		if pw > 0 {
			c.rrect(bar.x+2, bar.y+2, pw, bar.h-4, 5, colAccent)
		}
		y += bar.h + 14
		c.text(13, x, y, colMuted, fmt.Sprintf("总进度 %.0f%%", a.prog.overall))
		y += 24
		if a.prog.log != "" {
			c.text(13, x, y, colMuted, fitText(13, a.prog.log, maxW))
		}
	default:
		for _, ln := range wrapText(14, f.resultMsg, maxW) {
			c.text(14, x, y, colText, ln)
			y += 24
		}
	}

	cancel, ok, hasCancel, hasOK := a.flowButtonRects()
	if hasCancel {
		label := f.cancelText
		if label == "" {
			label = "取消"
		}
		drawButton(c, cancel, label, btnSecondary, false)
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
}

func (a *App) flowClick(x, y int) {
	f := a.flow
	if f == nil {
		return
	}
	cancel, ok, hasCancel, hasOK := a.flowButtonRects()
	if hasCancel && cancel.hit(x, y) {
		if f.phase == flowConfirm {
			a.flow = nil
			a.dirtyMain = true
		} else if f.phase == flowRunning && f.onCancel != nil {
			f.onCancel()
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
	if f.phase == flowRunning {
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
