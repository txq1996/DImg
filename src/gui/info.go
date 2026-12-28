package main

import (
	"fmt"
	"runtime/debug"
)

const (
	repoURL      = "https://github.com/txq1996/DImg"
	licenseTitle = "GNU General Public License v3.0 (GPL-3.0)"
)

func buildModuleLines() []string {
	goVer := ""
	var deps []string
	if bi, ok := debug.ReadBuildInfo(); ok {
		goVer = bi.GoVersion
		for _, d := range bi.Deps {
			ver := d.Version
			if d.Replace != nil && d.Replace.Version != "" {
				ver = d.Replace.Version
			}
			if ver == "" {
				ver = "(devel)"
			}
			line := fmt.Sprintf("%s %s", d.Path, ver)
			deps = append(deps, line)
		}
	}
	if goVer == "" {
		goVer = "unknown"
	}
	if len(deps) == 0 {
		deps = []string{
			"github.com/jezek/xgb v1.3.1",
			"golang.org/x/image v0.49.0",
			"golang.org/x/sys v0.51.0",
			"golang.org/x/text v0.45.0",
		}
	}
	lines := []string{
		"Go 工具链  " + goVer,
		"dimg (CLI)  Go 标准库",
		"dimg-gui  Go 标准库 + 以下模块",
	}
	for _, d := range deps {
		lines = append(lines, "  "+d)
	}
	return lines
}

var infoModuleLinesCache = buildModuleLines()

func (a *App) infoBtnRect() rect {
	return rect{a.winW - 20 - 24, 6, 24, 24}
}

func (a *App) infoLayout() (panel, closeR rect, lines []string) {
	lines = infoModuleLinesCache
	pw := 560
	if pw > a.winW-40 {
		pw = a.winW - 40
	}
	if pw < 280 {
		pw = 280
	}
	ph := 250 + len(lines)*18
	if maxH := a.winH - 24; ph > maxH {
		ph = maxH
	}
	panel = rect{(a.winW - pw) / 2, (a.winH - ph) / 2, pw, ph}
	closeR = rect{panel.x + pw - 24 - 80, panel.y + ph - 18 - 34, 80, 34}
	return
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
	panel, closeR, modLines := a.infoLayout()
	c.blend(0, 0, a.winW, a.winH, colBg, 180)
	c.rbox(panel.x, panel.y, panel.w, panel.h, 8, colPanel, colBorder)
	x := panel.x + 28
	y := panel.y + 18
	c.text(fontTitle, x, y, colText, "dimg磁盘工具")
	y += 26
	c.text(fontSmall, x, y, colMuted, "轻量级整盘备份 / 恢复 / 镜像分区扩容工具")
	y += 20
	c.fill(panel.x+24, y, panel.w-48, 1, colBorder)
	y += 12
	c.text(fontSmall, x, y, colMuted, "GitHub")
	y += 16
	c.text(fontBody, x, y, colAccent, fitText(fontBody, repoURL, panel.w-56))
	y += 24
	c.text(fontSmall, x, y, colMuted, "使用模块")
	y += 18
	for _, ln := range modLines {
		c.text(fontSmall, x, y, colText, fitText(fontSmall, ln, panel.w-56))
		y += 18
	}
	y += 10
	c.text(fontSmall, x, y, colMuted, "许可协议")
	y += 18
	c.text(fontBody, x, y, colText, fitText(fontBody, licenseTitle, panel.w-56))
	drawButton(c, closeR, "关闭", btnPrimary, false)
}
