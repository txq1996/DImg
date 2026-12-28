package main

import (
	"image/color"
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

const (
	repoURL      = "https://github.com/txq1996/DImg"
	licenseTitle = "GNU General Public License v3.0 (GPL-3.0)"
)

// 由构建脚本通过 -ldflags "-X main.buildDate=... -X main.buildCommit=..." 注入。
var (
	buildDate   = ""
	buildCommit = ""
)

type infoRow struct {
	text    string
	px      int
	col     color.RGBA
	h       int
	gap     int
	divider bool
}

func formatBuildDate(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2006-01-02 15:04 UTC")
	}
	return s
}

func buildMetadata() (string, string) {
	date, commit := buildDate, buildCommit
	dirty := false
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if commit == "" {
					commit = s.Value
				}
			case "vcs.time":
				if date == "" {
					date = s.Value
				}
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
	}
	if commit == "" {
		commit = "未知"
	} else {
		if len(commit) > 7 {
			commit = commit[:7]
		}
		if dirty && buildCommit == "" {
			commit += "（本地修改）"
		}
	}
	if date == "" {
		if exe, err := os.Executable(); err == nil {
			if fi, err := os.Stat(exe); err == nil {
				date = fi.ModTime().UTC().Format(time.RFC3339)
			}
		}
	}
	if date == "" {
		date = "未知"
	} else {
		date = formatBuildDate(date)
	}
	return date, commit
}

func buildInfoRows() []infoRow {
	date, commit := buildMetadata()
	return []infoRow{
		{text: "dimg磁盘工具", px: fontTitle, col: colText, h: 28},
		{text: "轻量级整盘备份 / 恢复 / 镜像分区扩容工具", px: fontSmall, col: colMuted, h: 18},
		{divider: true, h: 10},
		{text: "GitHub", px: fontSmall, col: colMuted, h: 16},
		{text: repoURL, px: fontBody, col: colAccent, h: 22},
		{text: "构建信息", px: fontSmall, col: colMuted, h: 16, gap: 6},
		{text: "构建时间  " + date, px: fontSmall, col: colText, h: 16},
		{text: "Git 提交  " + commit + "  ·  " + runtime.GOOS + "/" + runtime.GOARCH, px: fontSmall, col: colText, h: 16},
		{text: "许可协议", px: fontSmall, col: colMuted, h: 16, gap: 6},
		{text: licenseTitle, px: fontBody, col: colText, h: 22},
	}
}

var (
	infoRowsOnce  sync.Once
	infoRowsCache []infoRow
)

func (a *App) infoRows() []infoRow {
	infoRowsOnce.Do(func() {
		infoRowsCache = buildInfoRows()
	})
	return infoRowsCache
}

func rowsHeight(rows []infoRow) int {
	h := 0
	for _, r := range rows {
		h += r.gap + r.h
	}
	return h
}

func (a *App) infoMaxFirst(rows []infoRow, viewH int) int {
	if rowsHeight(rows) <= viewH {
		return 0
	}
	for i := 1; i < len(rows); i++ {
		if rowsHeight(rows[i:]) <= viewH {
			return i
		}
	}
	return len(rows) - 1
}

func (a *App) infoBtnRect() rect {
	return rect{a.winW - 20 - 24, 6, 24, 24}
}

func (a *App) infoLayout(rows []infoRow) (panel, closeR rect, viewH, maxFirst int) {
	pw := 560
	if pw > a.winW-40 {
		pw = a.winW - 40
	}
	if pw < 280 {
		pw = 280
	}
	ph := rowsHeight(rows) + 28
	if maxH := a.winH - 24; ph > maxH {
		ph = maxH
	}
	panel = rect{(a.winW - pw) / 2, (a.winH - ph) / 2, pw, ph}
	closeR = rect{panel.x + pw - 20 - 72, panel.y + 12, 72, 28}
	viewH = ph - 28
	maxFirst = a.infoMaxFirst(rows, viewH)
	if a.infoFirstRow > maxFirst {
		a.infoFirstRow = maxFirst
	}
	if a.infoFirstRow < 0 {
		a.infoFirstRow = 0
	}
	return
}

func (a *App) infoScroll(delta int) {
	rows := a.infoRows()
	_, _, _, maxFirst := a.infoLayout(rows)
	next := a.infoFirstRow + delta
	if next < 0 {
		next = 0
	}
	if next > maxFirst {
		next = maxFirst
	}
	if next != a.infoFirstRow {
		a.infoFirstRow = next
		a.dirtyMain = true
	}
}

func (a *App) drawInfoButton(c *canvas) {
	r := a.infoBtnRect()
	bg := colPanel
	border := colBorder
	fg := colMuted
	if a.infoOpen {
		bg = colAccent
		border = colAccent
		fg = colWhite
	}
	c.rbox(r.x, r.y, r.w, r.h, r.w/2, bg, border)
	cx := r.x + r.w/2
	c.rrect(cx-1, r.y+6, 3, 3, 1, fg)
	c.rrect(cx-1, r.y+11, 3, 8, 1, fg)
}

func (a *App) renderInfo(c *canvas) {
	rows := a.infoRows()
	panel, closeR, viewH, maxFirst := a.infoLayout(rows)
	c.blend(0, 0, a.winW, a.winH, colBg, 180)
	c.rbox(panel.x, panel.y, panel.w, panel.h, 8, colPanel, colBorder)
	x := panel.x + 28
	y := panel.y + 14
	viewBottom := panel.y + panel.h - 14
	for i := a.infoFirstRow; i < len(rows); i++ {
		row := rows[i]
		if y+row.gap+row.h > viewBottom {
			break
		}
		y += row.gap
		if row.divider {
			c.fill(panel.x+24, y+row.h/2, panel.w-48, 1, colBorder)
		} else if row.text != "" {
			c.text(row.px, x, y, row.col, fitText(row.px, row.text, panel.w-72))
		}
		y += row.h
	}
	if maxFirst > 0 {
		trackX := panel.x + panel.w - 12
		trackY := panel.y + 14
		trackH := viewH
		c.rrect(trackX, trackY, 4, trackH, 2, colPanelHi)
		thumbH := trackH / 3
		if thumbH < 24 {
			thumbH = 24
		}
		thumbY := trackY
		if maxFirst > 0 {
			thumbY = trackY + (trackH-thumbH)*a.infoFirstRow/maxFirst
		}
		c.rrect(trackX, thumbY, 4, thumbH, 2, colMuted)
	}
	drawButton(c, closeR, "关闭", btnPrimary, false)
}
