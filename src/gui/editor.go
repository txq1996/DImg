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
	edRowStep = 46
	edRowH    = 42
)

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
	return rect{a.winW - 32 - 110, edSaveY, 110, 38}
}

func (a *App) editRowGrowRect(rowY int) rect {
	ex := a.winW - 32 - 150
	return rect{ex - 20 - 150, rowY + 4, 150, 34}
}

func (a *App) editRowElasticRect(rowY int) rect {
	return rect{a.winW - 32 - 150, rowY + 4, 150, 34}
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
	a.editElasticEligible = nil
	a.editElasticIdx = -1
	a.editFocusIdx = -1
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
	a.editElasticEligible = make([]bool, n)
	for i, p := range h.Partitions {
		if p.Elastic {
			a.editElasticIdx = i
		}
		fsOK := guiExpandableFS(p.FSType)
		a.editElasticEligible[i] = fsOK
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
	a.notice = ""
	a.noticeErr = false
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
			a.dirtyMain = true
			return
		}
	}
	if dir < 0 {
		a.editFocusIdx = elig[len(elig)-1]
	} else {
		a.editFocusIdx = elig[0]
	}
	a.dirtyMain = true
}

func (a *App) editEntryKey(ks xproto.Keysym, ctrl, shift bool) {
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

func (a *App) editTabClick(x, y int, btn xproto.Button) {
	if btn == 4 || btn == 5 {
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
			if a.editRowElasticRect(rowY).hit(x, y) {
				if a.editElasticEligible[idx] {
					if a.editElasticIdx == idx {
						a.editElasticIdx = -1
					} else {
						a.editElasticIdx = idx
						a.editEntries[idx].set("")
						if a.editFocusIdx == idx {
							a.editFocusIdx = -1
						}
					}
				}
				a.dirtyMain = true
				return
			}
			if a.editGrowEligible[idx] && idx != a.editElasticIdx {
				a.editFocusIdx = idx
				a.editEntries[idx].caretFromX(14, a.editRowGrowRect(rowY).x+10, x)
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
	a.notice = "镜像元数据已更新（" + filepath.Base(path) + "）：原始分区数据未改动，恢复时按新的分区大小布局并扩容对应文件系统。"
	a.noticeErr = false
	a.dirtyMain = true
}

func (a *App) renderEditTab(c *canvas) {
	W := a.winW
	c.text(15, 32, vtop(15, rEditPath.y, rEditPath.h), colText, "镜像路径")
	drawEntry(c, rEditPath, &a.pathE, a.focusField == 1, "例如 /mnt/disk/sda.dimg，可直接粘贴路径", 15)
	drawButton(c, rEditBrowse, "浏览...", btnSecondary, a.running)
	drawButton(c, rEditLoad, "加载", btnSecondary, a.running)

	rowX := 24
	rowW := W - 48
	growX := a.editRowGrowRect(0).x
	elasticX := a.editRowElasticRect(0).x

	if a.editHeader == nil {
		msg := a.editErr
		col := colErr
		if msg == "" {
			msg = "请填写镜像路径并点击“加载”"
			col = colMuted
		}
		c.text(14, 32, edInfoY+4, col, fitText(14, msg, W-72))
	} else {
		h := a.editHeader
		info := fmt.Sprintf("源盘 %s · 原始容量 %s · %d 个分区   （仅支持扩大 partclone 备份或 swap 的可扩容主分区；原始数据保持不变）",
			h.SourceDisk, fmtSize(h.DiskBytes), len(h.Partitions))
		c.text(13, 32, edInfoY, colMuted, fitText(13, info, W-64))
		c.text(14, 32, edColHdrY, colMuted, "分区 / 文件系统 / 原始大小")
		c.text(14, growX, edColHdrY, colMuted, "扩容大小（如 +20G）")
		c.text(14, elasticX, edColHdrY, colMuted, "自动扩容")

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
			c.text(14, 36, vtop(14, rowY, edRowH), colText, fitText(14, label, growX-48))

			growR := a.editRowGrowRect(rowY)
			if a.editGrowEligible[idx] && idx != a.editElasticIdx {
				drawEntry(c, growR, &a.editEntries[idx], a.editFocusIdx == idx, "+20G", 14)
			} else {
				c.rbox(growR.x, growR.y, growR.w, growR.h, 6, colDisabled, colBorder)
				txt := "不支持"
				if a.editGrowEligible[idx] && idx == a.editElasticIdx {
					txt = "由自动扩容决定"
				}
				c.text(13, growR.x+10, vtop(13, growR.y, growR.h), colMuted, fitText(13, txt, growR.w-20))
			}

			er := a.editRowElasticRect(rowY)
			cb := rect{er.x, rowY + (edRowH-18)/2, 18, 18}
			c.rbox(cb.x, cb.y, cb.w, cb.h, 4, colInput, colBorder)
			if idx == a.editElasticIdx {
				c.rbox(cb.x, cb.y, cb.w, cb.h, 4, colAccent, colAccent)
				for k := 0; k < 4; k++ {
					c.fill(cb.x+4+k, cb.y+9+k, 2, 2, colWhite)
				}
				for k := 0; k < 7; k++ {
					c.fill(cb.x+8+k, cb.y+12-k, 2, 2, colWhite)
				}
			}
			ecol := colText
			if !a.editElasticEligible[idx] {
				ecol = colMuted
			}
			c.text(14, cb.x+26, vtop(14, rowY, edRowH), ecol, "自动扩容")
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
		if a.editErr != "" {
			c.text(13, 32, edErrorY, colErr, fitText(13, a.editErr, W-64))
		} else if a.notice != "" {
			col := colOk
			if a.noticeErr {
				col = colErr
			}
			c.text(13, 32, edErrorY, col, fitText(13, a.notice, W-64))
		}
	}
	c.fill(24, edDividerY, W-48, 1, colBorder)
	if a.editHeader != nil {
		drawButton(c, a.editSaveRect(), "保存修改", btnPrimary, a.running)
	}
}
