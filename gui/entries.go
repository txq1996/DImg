package main

import (
	"strings"

	"github.com/jezek/xgb/xproto"
)

// X11 keysym 常量
const (
	ksBackSpace = 0xff08
	ksTab       = 0xff09
	ksReturn    = 0xff0d
	ksEscape    = 0xff1b
	ksHome      = 0xff50
	ksLeft      = 0xff51
	ksRight     = 0xff53
	ksEnd       = 0xff57
	ksDelete    = 0xffff
	ksKPEnter   = 0xff8d
)

type entry struct {
	text  string
	caret int // rune 下标
	selA  int // 选区起点（含）
	selB  int // 选区终点（不含），selA <= selB
}

func (e *entry) runes() []rune { return []rune(e.text) }

func (e *entry) set(s string) {
	e.text = s
	n := len([]rune(s))
	e.caret = n
	e.selA, e.selB = n, n
}

func (e *entry) clearSel() {
	e.selA, e.selB = e.caret, e.caret
}

func (e *entry) hasSel() bool { return e.selA < e.selB }

func (e *entry) selRange() (int, int) {
	a, b := e.selA, e.selB
	if a > b {
		a, b = b, a
	}
	return a, b
}

func (e *entry) selString() string {
	if !e.hasSel() {
		return ""
	}
	a, b := e.selRange()
	rs := e.runes()
	if a < 0 {
		a = 0
	}
	if b > len(rs) {
		b = len(rs)
	}
	if a >= b {
		return ""
	}
	return string(rs[a:b])
}

func (e *entry) selectAll() {
	n := len(e.runes())
	e.selA, e.selB = 0, n
	e.caret = n
}

func sanitizeInput(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r == 127 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (e *entry) insert(raw string) {
	s := sanitizeInput(raw)
	if s == "" {
		return
	}
	rs := e.runes()
	a, b := e.caret, e.caret
	if e.hasSel() {
		a, b = e.selRange()
	}
	ins := []rune(s)
	out := make([]rune, 0, len(rs)-(b-a)+len(ins))
	out = append(out, rs[:a]...)
	out = append(out, ins...)
	out = append(out, rs[b:]...)
	e.text = string(out)
	e.caret = a + len(ins)
	e.clearSel()
}

func (e *entry) deleteSel() bool {
	if !e.hasSel() {
		return false
	}
	a, b := e.selRange()
	rs := e.runes()
	if a < 0 {
		a = 0
	}
	if b > len(rs) {
		b = len(rs)
	}
	out := append(rs[:a], rs[b:]...)
	e.text = string(out)
	e.caret = a
	e.clearSel()
	return true
}

func (e *entry) anchor() int {
	if e.hasSel() {
		if e.caret == e.selA {
			return e.selB
		}
		return e.selA
	}
	return e.caret
}

func (e *entry) setSelFromAnchor(anchor int) {
	if anchor < e.caret {
		e.selA, e.selB = anchor, e.caret
	} else {
		e.selA, e.selB = e.caret, anchor
	}
}

func (e *entry) moveCaret(dx int, extend bool) {
	n := len(e.runes())
	anchor := e.anchor()
	nc := e.caret + dx
	if nc < 0 {
		nc = 0
	}
	if nc > n {
		nc = n
	}
	e.caret = nc
	if extend {
		e.setSelFromAnchor(anchor)
	} else {
		e.clearSel()
	}
}

// key 处理按键，返回动作:
// "" 无变化, "edit" 内容改变, "move" 光标/选区改变,
// "paste"/"copy"/"cut", "submit", "tab", "esc"
func (e *entry) key(ks xproto.Keysym, ctrl, shift bool) string {
	n := len(e.runes())
	switch ks {
	case ksBackSpace:
		if e.deleteSel() {
			return "edit"
		}
		if e.caret > 0 {
			rs := e.runes()
			rs = append(rs[:e.caret-1], rs[e.caret:]...)
			e.text = string(rs)
			e.caret--
			e.clearSel()
			return "edit"
		}
		return ""
	case ksDelete:
		if e.deleteSel() {
			return "edit"
		}
		rs := e.runes()
		if e.caret < len(rs) {
			rs = append(rs[:e.caret], rs[e.caret+1:]...)
			e.text = string(rs)
			e.clearSel()
			return "edit"
		}
		return ""
	case ksLeft:
		e.moveCaret(-1, shift)
		return "move"
	case ksRight:
		e.moveCaret(1, shift)
		return "move"
	case ksHome:
		anchor := e.anchor()
		e.caret = 0
		if shift {
			e.setSelFromAnchor(anchor)
		} else {
			e.clearSel()
		}
		return "move"
	case ksEnd:
		anchor := e.anchor()
		e.caret = n
		if shift {
			e.setSelFromAnchor(anchor)
		} else {
			e.clearSel()
		}
		return "move"
	case ksTab:
		return "tab"
	case ksReturn, ksKPEnter:
		return "submit"
	case ksEscape:
		return "esc"
	}
	if ctrl {
		switch ks {
		case 'a', 'A':
			e.selectAll()
			return "move"
		case 'v', 'V':
			return "paste"
		case 'c', 'C':
			return "copy"
		case 'x', 'X':
			return "cut"
		case 'u', 'U':
			// 删除光标前内容（简化：清空到行首）
			rs := e.runes()
			if e.caret > 0 {
				rs = rs[e.caret:]
				e.text = string(rs)
				e.caret = 0
				e.clearSel()
				return "edit"
			}
			return ""
		}
		return ""
	}
	var r rune
	switch {
	case ks >= 0x20 && ks <= 0x7e:
		r = rune(ks)
	case ks >= 0x01000000:
		r = rune(ks - 0x01000000)
	default:
		return ""
	}
	e.insert(string(r))
	return "edit"
}

// caretFromX 根据点击位置设置光标（innerX 为文本区域左边缘）
func (e *entry) caretFromX(px, innerX, clickX int) {
	rs := []rune(e.text)
	x := innerX
	best := 0
	bestD := absInt(clickX - x)
	for i := 0; i < len(rs); i++ {
		x += tw(px, string(rs[i]))
		d := absInt(clickX - x)
		if d < bestD {
			bestD = d
			best = i + 1
		}
	}
	e.caret = best
	e.clearSel()
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
