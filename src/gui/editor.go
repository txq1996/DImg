package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jezek/xgb/xproto"
)

const (
	edRowStep   = 40
	edRowH      = 36
	edGrowItemH = 32
)

type editGrowOption struct {
	label   string
	value   string // 写入输入框的值；空表示不扩容
	elastic bool   // 选择“剩余空间”（弹性分区）
}

var editGrowOptions = []editGrowOption{
	{label: "不扩容"},
	{label: "剩余空间", elastic: true},
	{label: "+10G", value: "+10G"},
	{label: "+5G", value: "+5G"},
	{label: "+1G", value: "+1G"},
	{label: "+100M", value: "+100M"},
}

func normGrowValue(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSpace(strings.TrimPrefix(s, "+"))
	if s == "0" {
		return ""
	}
	return strings.ToUpper(s)
}

func editGrowOptionActive(elastic bool, text string, opt editGrowOption) bool {
	if opt.elastic {
		return elastic
	}
	if elastic {
		return false
	}
	return normGrowValue(text) == normGrowValue(opt.value)
}

func guiExpandableFS(fs string) bool {
	switch fs {
	case "ext2", "ext3", "ext4", "ntfs", "xfs", "btrfs", "swap":
		return true
	}
	return false
}

func formatGrowBytes(b uint64) string {
	if b == 0 {
		return ""
	}
	units := []struct {
		name string
		val  uint64
	}{
		{"T", 1 << 40}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10},
	}
	for _, u := range units {
		if b%u.val == 0 {
			return fmt.Sprintf("+%d%s", b/u.val, u.name)
		}
	}
	return fmt.Sprintf("+%d", b)
}

func (a *App) editSaveRect() rect {
	return rect{a.winW - 20 - actionBtnW, edSaveY, actionBtnW, 38}
}

func (a *App) editRowGrowRect(rowY int) rect {
	return rect{a.winW - 36 - 168, rowY + 3, 168, 30}
}

func (a *App) editRowGrowArrowRect(rowY int) rect {
	r := a.editRowGrowRect(rowY)
	return rect{r.x + r.w - 28, r.y + 1, 26, r.h - 2}
}

func (a *App) editGrowListRect(rowY int) rect {
	anchor := a.editRowGrowRect(rowY)
	h := len(editGrowOptions)*edGrowItemH + 4
	y := anchor.y + anchor.h + 2
	if y+h > a.winH-12 {
		y = anchor.y - 2 - h
	}
	if y < 12 {
		y = 12
	}
	if y+h > a.winH-12 {
		h = a.winH - 12 - y
	}
	if h < 24 {
		h = 24
	}
	return rect{anchor.x, y, anchor.w, h}
}

func (a *App) editRowsVisible() int {
	n := (edListBottomY - edListTopY + (edRowStep - edRowH)) / edRowStep
	if n < 1 {
		n = 1
	}
	return n
}

// resolveImagePath 返回主窗镜像路径的绝对路径（空则返回空串）。
func (a *App) resolveImagePath() string {
	raw := strings.TrimSpace(a.pathE.text)
	if raw == "" {
		return ""
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join("/", raw)
	}
	return filepath.Clean(raw)
}

func (a *App) loadEditTab() {
	path := a.resolveImagePath()
	a.editHeader = nil
	a.editEntries = nil
	a.editGrowEligible = nil
	a.editElasticIdx = -1
	a.editFocusIdx = -1
	a.editGrowOpen = -1
	a.editScroll = 0
	a.editPath = path
	a.editErr = ""
	a.notice = ""
	a.noticeErr = false
	if path == "" {
		a.dirtyMain = true
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		a.editErr = "镜像文件不存在: " + path
		a.dirtyMain = true
		return
	}
	h, err := readImageHeader(path)
	if err != nil {
		a.editErr = err.Error()
		a.dirtyMain = true
		return
	}
	a.editHeader = h
	n := len(h.Partitions)
	a.editEntries = make([]entry, n)
	a.editGrowEligible = make([]bool, n)
	for i, p := range h.Partitions {
		if p.Elastic {
			a.editElasticIdx = i
		}
		fsOK := guiExpandableFS(p.FSType)
		// 与 CLI 规则一致：partclone 备份的分区可调大小；swap 无需保留内容，raw 备份同样支持。
		a.editGrowEligible[i] = fsOK && (p.Payload == "part" || p.FSType == "swap")
		if p.GrowBytes > 0 {
			a.editEntries[i].set(formatGrowBytes(p.GrowBytes))
		}
	}
	a.editErr = ""
	a.dirtyMain = true
}

func (a *App) switchTab(tab int) {
	if a.tab == tab {
		return
	}
	a.tab = tab
	a.ddOpen = false
	a.ddElasticOpen = false
	a.focusField = 0
	a.editFocusIdx = -1
	a.editGrowOpen = -1
	a.notice = ""
	a.noticeErr = false
	a.layoutMain()
	if tab == 2 {
		a.loadEditTab()
	}
	a.updateHint()
	a.dirtyMain = true
}

func (a *App) cycleEditFocus(dir int) {
	if a.editHeader == nil {
		return
	}
	var elig []int
	for i, ok := range a.editGrowEligible {
		if ok && i != a.editElasticIdx {
			elig = append(elig, i)
		}
	}
	if len(elig) == 0 {
		return
	}
	for j, idx := range elig {
		if idx == a.editFocusIdx {
			a.editFocusIdx = elig[(j+dir+len(elig))%len(elig)]
			a.editGrowOpen = -1
			a.dirtyMain = true
			return
		}
	}
	a.editGrowOpen = -1
	if dir < 0 {
		a.editFocusIdx = elig[len(elig)-1]
	} else {
		a.editFocusIdx = elig[0]
	}
	a.dirtyMain = true
}

func (a *App) editEntryKey(ks xproto.Keysym, ctrl, shift bool) {
	if a.editGrowOpen >= 0 {
		if ks == ksEscape {
			a.editGrowOpen = -1
			a.dirtyMain = true
			return
		}
		a.editGrowOpen = -1
	}
	if a.editFocusIdx < 0 || a.editFocusIdx >= len(a.editEntries) {
		return
	}
	e := &a.editEntries[a.editFocusIdx]
	act := e.key(ks, ctrl, shift)
	switch act {
	case "paste":
		a.requestPaste(a.winMain, 100+a.editFocusIdx)
	case "copy":
		if s := e.selString(); s != "" {
			a.setClipboard(a.winMain, s)
		}
	case "cut":
		if s := e.selString(); s != "" {
			a.setClipboard(a.winMain, s)
			e.insert("")
			a.dirtyMain = true
		}
	case "tab":
		a.cycleEditFocus(1)
	case "submit", "esc":
		a.editFocusIdx = -1
		a.dirtyMain = true
	default:
		a.dirtyMain = true
	}
}

func (a *App) applyEditGrowOption(idx int, opt editGrowOption) {
	if idx < 0 || idx >= len(a.editEntries) {
		return
	}
	if opt.elastic {
		a.editElasticIdx = idx
		a.editEntries[idx].set("")
	} else {
		if a.editElasticIdx == idx {
			a.editElasticIdx = -1
		}
		a.editEntries[idx].set(opt.value)
	}
	a.editFocusIdx = -1
	a.editGrowOpen = -1
	a.dirtyMain = true
}

func (a *App) editTabClick(x, y int, btn xproto.Button) {
	if btn == 4 || btn == 5 {
		a.editGrowOpen = -1
		visible := a.editRowsVisible()
		maxScroll := 0
		if a.editHeader != nil {
			maxScroll = len(a.editHeader.Partitions) - visible
			if maxScroll < 0 {
				maxScroll = 0
			}
		}
		if btn == 4 {
			a.editScroll--
		} else {
			a.editScroll++
		}
		if a.editScroll < 0 {
			a.editScroll = 0
		}
		if a.editScroll > maxScroll {
			a.editScroll = maxScroll
		}
		a.dirtyMain = true
		return
	}
	if btn != 1 {
		return
	}
	if a.editGrowOpen >= 0 {
		if a.editHeader != nil {
			row := a.editGrowOpen - a.editScroll
			if row >= 0 && row < a.editRowsVisible() {
				rowY := edListTopY + row*edRowStep
				listR := a.editGrowListRect(rowY)
				if listR.hit(x, y) {
					optIdx := (y - (listR.y + 2)) / edGrowItemH
					if optIdx >= 0 && optIdx < len(editGrowOptions) && listR.y+2+optIdx*edGrowItemH+edGrowItemH <= listR.y+listR.h {
						a.applyEditGrowOption(a.editGrowOpen, editGrowOptions[optIdx])
						return
					}
				}
			}
		}
		a.editGrowOpen = -1
		a.dirtyMain = true
		return
	}
	a.editFocusIdx = -1
	a.focusField = 0
	a.notice = ""
	a.noticeErr = false
	a.editErr = ""
	switch {
	case rEditPath.hit(x, y):
		a.focusField = 1
		a.pathE.caretFromX(15, rEditPath.x+10, x)
		a.dirtyMain = true
		return
	case rEditBrowse.hit(x, y):
		a.openBrowse()
		return
	case rEditLoad.hit(x, y):
		a.focusField = 0
		a.loadEditTab()
		return
	case a.editSaveRect().hit(x, y):
		a.editorSave()
		return
	}
	if a.editHeader == nil {
		a.dirtyMain = true
		return
	}
	if y >= edListTopY && y < edListBottomY && x >= 24 && x < a.winW-24 {
		row := (y - edListTopY) / edRowStep
		idx := a.editScroll + row
		if row >= 0 && row < a.editRowsVisible() && idx >= 0 && idx < len(a.editHeader.Partitions) {
			rowY := edListTopY + row*edRowStep
			growR := a.editRowGrowRect(rowY)
			if a.editGrowEligible[idx] && growR.hit(x, y) {
				if idx == a.editElasticIdx || a.editRowGrowArrowRect(rowY).hit(x, y) {
					a.editGrowOpen = idx
				} else {
					a.editFocusIdx = idx
					a.editEntries[idx].caretFromX(fontBody, growR.x+10, x)
				}
			}
			a.dirtyMain = true
			return
		}
	}
	a.dirtyMain = true
}

func (a *App) editorSave() {
	if a.editHeader == nil || a.running {
		return
	}
	a.editGrowOpen = -1
	cli, err := findCLI()
	if err != nil {
		a.editErr = err.Error()
		a.dirtyMain = true
		return
	}
	if cur := a.resolveImagePath(); cur != a.editPath {
		a.editErr = "镜像路径已更改，请先点击“加载”"
		a.dirtyMain = true
		return
	}
	path := a.editPath
	if path == "" {
		a.editErr = "请先加载镜像"
		a.dirtyMain = true
		return
	}
	args := []string{"edit", path}
	for i, p := range a.editHeader.Partitions {
		if !a.editGrowEligible[i] || i == a.editElasticIdx {
			continue
		}
		val := strings.TrimSpace(a.editEntries[i].text)
		val = strings.TrimSpace(strings.TrimPrefix(val, "+"))
		if val == "" || val == "0" {
			args = append(args, "--grow", fmt.Sprintf("%d=+0", p.PartN))
		} else {
			args = append(args, "--grow", fmt.Sprintf("%d=+%s", p.PartN, val))
		}
	}
	if a.editElasticIdx >= 0 && a.editElasticIdx < len(a.editHeader.Partitions) {
		args = append(args, "--elastic", strconv.Itoa(a.editHeader.Partitions[a.editElasticIdx].PartN))
	} else {
		args = append(args, "--elastic", "none")
	}
	out, err := exec.Command(cli, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		a.editErr = msg
		a.editFocusIdx = -1
		a.dirtyMain = true
		return
	}
	a.loadEditTab()
	a.notice = "已保存（" + filepath.Base(path) + "）"
	a.noticeErr = false
	a.dirtyMain = true
}

func (a *App) renderEditTab(c *canvas) {
	W := a.winW
	c.text(fontBody, 32, vtop(fontBody, rEditPath.y, rEditPath.h), colText, "镜像路径")
	drawEntry(c, rEditPath, &a.pathE, a.focusField == 1, "镜像路径（.dimg）", fontBody)
	drawButton(c, rEditBrowse, "浏览...", btnSecondary, a.running)
	drawButton(c, rEditLoad, "加载", btnSecondary, a.running)

	rowX := 24
	rowW := W - 48
	growX := a.editRowGrowRect(0).x

	if a.editHeader != nil {
		h := a.editHeader
		info := fmt.Sprintf("%s · %s · %d 个分区", h.SourceDisk, fmtSize(h.DiskBytes), len(h.Partitions))
		c.text(fontSmall, 32, edInfoY, colMuted, fitText(fontSmall, info, W-56))
		c.text(fontSmall, 32, edColHdrY, colMuted, "分区")
		c.text(fontSmall, growX, edColHdrY, colMuted, "扩容大小")

		visible := a.editRowsVisible()
		n := len(h.Partitions)
		maxScroll := n - visible
		if maxScroll < 0 {
			maxScroll = 0
		}
		if a.editScroll > maxScroll {
			a.editScroll = maxScroll
		}
		if a.editScroll < 0 {
			a.editScroll = 0
		}
		for i := 0; i < visible; i++ {
			idx := a.editScroll + i
			if idx >= n {
				break
			}
			rowY := edListTopY + i*edRowStep
			c.rrect(rowX, rowY, rowW, edRowH, 6, colPanel)
			p := h.Partitions[idx]
			fs := p.FSType
			if fs == "" {
				fs = "未知"
			}
			label := fmt.Sprintf("%s  %s  %s", p.Path, fs, fmtSize(p.Size))
			c.text(fontBody, 36, vtop(fontBody, rowY, edRowH), colText, fitText(fontBody, label, growX-48))

			growR := a.editRowGrowRect(rowY)
			if a.editGrowEligible[idx] {
				open := a.editGrowOpen == idx
				if idx == a.editElasticIdx {
					border := colBorder
					if open {
						border = colAccent
					}
					c.rbox(growR.x, growR.y, growR.w, growR.h, 6, colInput, border)
					c.text(fontBody, growR.x+10, vtop(fontBody, growR.y, growR.h), colText, "剩余空间")
				} else {
					drawEntryPad(c, growR, &a.editEntries[idx], a.editFocusIdx == idx || open, "无", fontBody, 26)
				}
				drawTriangleDown(c, growR.x+growR.w-16, growR.y+growR.h/2, colMuted)
			} else {
				c.rbox(growR.x, growR.y, growR.w, growR.h, 6, colDisabled, colBorder)
				c.text(fontSmall, growR.x+10, vtop(fontSmall, growR.y, growR.h), colMuted, fitText(fontSmall, "不支持", growR.w-20))
			}
		}
		if n > visible {
			trackX := W - 18
			trackY := edListTopY
			trackH := edListBottomY - edListTopY
			c.rrect(trackX, trackY, 4, trackH, 2, colPanelHi)
			thumbH := trackH * visible / n
			if thumbH < 24 {
				thumbH = 24
			}
			thumbY := trackY
			if maxScroll > 0 {
				thumbY = trackY + (trackH-thumbH)*a.editScroll/maxScroll
			}
			c.rrect(trackX, thumbY, 4, thumbH, 2, colMuted)
		}
	}
	c.fill(24, edDividerY, W-48, 1, colBorder)
	if a.editHeader != nil {
		drawButton(c, a.editSaveRect(), "保存", btnPrimary, a.running)
	}
	a.drawEditFooter(c, a.editSaveRect().x)
	a.drawEditGrowDropdown(c)
}

func (a *App) drawEditGrowDropdown(c *canvas) {
	if a.editHeader == nil || a.editGrowOpen < 0 {
		return
	}
	idx := a.editGrowOpen
	if idx < 0 || idx >= len(a.editHeader.Partitions) {
		return
	}
	row := idx - a.editScroll
	if row < 0 || row >= a.editRowsVisible() {
		return
	}
	rowY := edListTopY + row*edRowStep
	listR := a.editGrowListRect(rowY)
	c.rbox(listR.x, listR.y, listR.w, listR.h, 6, colPanel, colBorder)
	elastic := idx == a.editElasticIdx
	text := ""
	if idx < len(a.editEntries) {
		text = a.editEntries[idx].text
	}
	for i, opt := range editGrowOptions {
		iy := listR.y + 2 + i*edGrowItemH
		if iy+edGrowItemH > listR.y+listR.h {
			break
		}
		if editGrowOptionActive(elastic, text, opt) {
			c.rrect(listR.x+2, iy, listR.w-4, edGrowItemH, 4, colPanelHi)
		}
		c.text(fontBody, listR.x+10, vtop(fontBody, iy, edGrowItemH), colText, opt.label)
	}
}
