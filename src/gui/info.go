package main

import (
	"context"
	"image/color"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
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

var (
	reBusyBox   = regexp.MustCompile(`(?i)BusyBox\s+v([0-9][^\s]*)`)
	reUtilLinux = regexp.MustCompile(`util-linux\s+([0-9][^\s]*)`)
	reCoreutils = regexp.MustCompile(`coreutils\)\s+([0-9][^\s]*)`)
	reVersion   = regexp.MustCompile(`v?([0-9]+\.[0-9][0-9A-Za-z.+~-]*)`)
)

func toolExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func toolOutput(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	out, _ := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out)
}

func firstGroup(out string, re *regexp.Regexp) string {
	if m := re.FindStringSubmatch(out); len(m) > 1 {
		return m[1]
	}
	return ""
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

func toolInfoRow(label, version string, tools []string) infoRow {
	var have, miss []string
	for _, t := range tools {
		if toolExists(t) {
			have = append(have, t)
		} else {
			miss = append(miss, t)
		}
	}
	head := label
	if version != "" {
		if head != "" {
			head += " " + version
		} else {
			head = version
		}
	}
	if len(have) == 0 {
		text := head
		list := strings.Join(tools, "/")
		if text == "" {
			text = list + "  未安装"
		} else if len(tools) > 0 && head != list {
			text += "  未安装（" + list + "）"
		} else {
			text += "  未安装"
		}
		return infoRow{text: text, px: fontSmall, col: colMuted, h: 16}
	}
	if head == "" {
		head = strings.Join(tools, "/")
	}
	text := head
	if len(miss) > 0 {
		text += " · " + strings.Join(have, "/") + "（缺少 " + strings.Join(miss, "/") + "）"
	} else if len(tools) > 0 && !strings.Contains(head, tools[0]) {
		text += " · " + strings.Join(tools, "/")
	}
	return infoRow{text: text, px: fontSmall, col: colText, h: 16}
}

func buildToolRows() []infoRow {
	var rows []infoRow

	utilVer := firstGroup(toolOutput("lsblk", "--version"), reUtilLinux)
	rows = append(rows, toolInfoRow("util-linux", utilVer, []string{"lsblk", "sfdisk", "blockdev", "wipefs", "mkswap"}))

	mountVer := ""
	out := toolOutput("umount", "--version")
	if v := firstGroup(out, reBusyBox); v != "" {
		mountVer = "BusyBox " + v
	} else if v := firstGroup(out, reUtilLinux); v != "" {
		mountVer = "util-linux " + v
	} else if v := firstGroup(toolOutput("mount", "--version"), reUtilLinux); v != "" {
		mountVer = "util-linux " + v
	}
	if mountVer == "" {
		mountVer = "mount/umount"
	}
	rows = append(rows, toolInfoRow(mountVer, "", []string{"mount", "umount"}))

	ddOut := toolOutput("dd", "--version")
	ddVer := ""
	if v := firstGroup(ddOut, reBusyBox); v != "" {
		ddVer = "BusyBox " + v
	} else if v := firstGroup(ddOut, reCoreutils); v != "" {
		ddVer = "coreutils " + v
	}
	if ddVer == "" {
		ddVer = "dd/sync"
	}
	rows = append(rows, toolInfoRow(ddVer, "", []string{"dd", "sync"}))

	zstdVer := firstGroup(toolOutput("zstd", "--version"), reVersion)
	rows = append(rows, toolInfoRow("zstd", zstdVer, []string{"zstd"}))

	partedVer := firstGroup(toolOutput("partprobe", "--version"), regexp.MustCompile(`parted\)\s+([0-9][^\s]*)`))
	rows = append(rows, toolInfoRow("parted", partedVer, []string{"partprobe"}))

	e2Ver := firstGroup(toolOutput("e2fsck", "-V"), regexp.MustCompile(`e2fsck\s+([0-9][^\s]*)`))
	rows = append(rows, toolInfoRow("e2fsprogs", e2Ver, []string{"e2fsck", "resize2fs"}))

	ntfsVer := ""
	if toolExists("ntfsresize") {
		ntfsVer = firstGroup(toolOutput("ntfsresize", "--version"), reVersion)
	}
	rows = append(rows, toolInfoRow("ntfs-3g", ntfsVer, []string{"ntfsresize"}))

	xfsVer := ""
	if toolExists("xfs_growfs") {
		xfsVer = firstGroup(toolOutput("xfs_growfs", "-V"), regexp.MustCompile(`version\s+([0-9][^\s]*)`))
	}
	rows = append(rows, toolInfoRow("xfsprogs", xfsVer, []string{"xfs_growfs"}))

	btrfsVer := firstGroup(toolOutput("btrfs", "--version"), regexp.MustCompile(`v([0-9][^\s-]*)`))
	rows = append(rows, toolInfoRow("btrfs-progs", btrfsVer, []string{"btrfs"}))

	// partclone 系列：列出已安装的文件系统后端与通用 restore 工具。
	var pcNames, pcTools []string
	for _, fs := range []string{"ext4", "fat", "ntfs", "xfs", "btrfs", "exfat", "f2fs", "reiserfs", "hfsplus", "ufs"} {
		bin := "partclone." + fs
		if toolExists(bin) {
			pcTools = append(pcTools, bin)
			pcNames = append(pcNames, fs)
		}
	}
	if toolExists("partclone.restore") {
		pcTools = append(pcTools, "partclone.restore")
		pcNames = append(pcNames, "restore")
	}
	if len(pcTools) == 0 {
		rows = append(rows, infoRow{text: "partclone  未安装（不支持的分区将使用 raw/dd 备份）", px: fontSmall, col: colMuted, h: 16})
	} else {
		pcVer := ""
		out := toolOutput(pcTools[0], "--version")
		if v := firstGroup(out, regexp.MustCompile(`Partclone\s*:\s*v?([0-9][^\s(]*)`)); v != "" {
			pcVer = "partclone " + v
		} else {
			pcVer = "partclone"
		}
		rows = append(rows, infoRow{text: pcVer + " · " + strings.Join(pcNames, "/"), px: fontSmall, col: colText, h: 16})
	}
	return rows
}

func buildInfoRows() []infoRow {
	date, commit := buildMetadata()
	rows := []infoRow{
		{text: "dimg磁盘工具", px: fontTitle, col: colText, h: 28},
		{text: "轻量级整盘备份 / 恢复 / 镜像分区扩容工具", px: fontSmall, col: colMuted, h: 18},
		{divider: true, h: 10},
		{text: "GitHub", px: fontSmall, col: colMuted, h: 16},
		{text: repoURL, px: fontBody, col: colAccent, h: 22},
		{text: "构建信息", px: fontSmall, col: colMuted, h: 16, gap: 6},
		{text: "构建时间  " + date, px: fontSmall, col: colText, h: 16},
		{text: "Git 提交  " + commit + "  ·  " + runtime.GOOS + "/" + runtime.GOARCH, px: fontSmall, col: colText, h: 16},
		{text: "命令行工具", px: fontSmall, col: colMuted, h: 16, gap: 6},
	}
	rows = append(rows, buildToolRows()...)
	rows = append(rows,
		infoRow{text: "许可协议", px: fontSmall, col: colMuted, h: 16, gap: 6},
		infoRow{text: licenseTitle, px: fontBody, col: colText, h: 22},
	)
	return rows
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
