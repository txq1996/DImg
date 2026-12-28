// dimg-gui: 极简图形界面，用于选择磁盘和镜像并执行备份/恢复。
// 依赖同目录下的 dimg 命令行程序（找不到时会尝试 PATH）。
//
// 构建（需 Alpine/musl 环境并安装 X11/GL 开发头文件，见 README）：
//   CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o dimg-gui .
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const (
	appTitle  = "磁盘镜像备份&恢复工具"
	imgSuffix = ".dimg"
	rowHeight = 40
)

type partitionInfo struct {
	Path   string   `json:"path"`
	Name   string   `json:"name"`
	Size   uint64   `json:"size"`
	Start  uint64   `json:"start"`
	FSType string   `json:"fstype"`
	Label  string   `json:"label"`
	PartN  int      `json:"partn"`
	Mounts []string `json:"mountpoints"`
}

type diskInfo struct {
	Name     string          `json:"name"`
	Path     string          `json:"path"`
	Type     string          `json:"type"`
	Size     uint64          `json:"size"`
	Model    string          `json:"model"`
	FSType   string          `json:"fstype"`
	Mounts   []string        `json:"mountpoints"`
	Children []partitionInfo `json:"children"`
}

type lsblkResult struct {
	Blockdevices []diskInfo `json:"blockdevices"`
}

type imageHeader struct {
	Format     string `json:"format"`
	Version    int    `json:"version"`
	SourceDisk string `json:"source_disk"`
	DiskBytes  uint64 `json:"disk_bytes"`
	Partitions []struct {
		Path   string `json:"path"`
		FSType string `json:"fstype"`
		PartN  int    `json:"partn"`
	} `json:"partitions"`
}

type fileEntry struct {
	name string
	path string
	dir  bool
	size int64
}

type guiTheme struct {
	fyne.Theme
}

func (t guiTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameText:
		return 15
	case theme.SizeNameSubHeadingText:
		return 17
	case theme.SizeNameHeadingText:
		return 23
	case theme.SizeNamePadding:
		return 5
	case theme.SizeNameInnerPadding:
		return 10
	}
	return t.Theme.Size(n)
}

type gui struct {
	app fyne.App
	win fyne.Window

	disks        []diskInfo
	diskOptions  []string
	selectedDisk int

	diskSelect *widget.Select
	pathEntry  *widget.Entry
	hint       *widget.Label
	refreshBtn *widget.Button
	backupBtn  *widget.Button
	restoreBtn *widget.Button
	browseBtn  *widget.Button

	running   bool
	browseWin fyne.Window
}

func main() {
	g := &gui{selectedDisk: -1}
	g.app = app.NewWithID("dimg.gui")
	g.app.Settings().SetTheme(guiTheme{Theme: theme.DarkTheme()})
	g.win = g.app.NewWindow(appTitle)
	g.win.Resize(fyne.NewSize(700, 460))
	g.win.SetMaster()
	g.buildUI()
	g.loadDisks()
	g.updateHint()
	g.win.CenterOnScreen()
	g.win.ShowAndRun()
}

func (g *gui) buildUI() {
	title := widget.NewLabelWithStyle(appTitle, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	title.Wrapping = fyne.TextWrapOff
	sub := widget.NewLabel("先选择要操作的磁盘，再填写或浏览选择镜像路径")
	header := container.NewVBox(title, sub)

	// 磁盘下拉框（刷新按钮放在下拉框右侧，与浏览按钮同宽同高，保证两行完全对齐）
	g.refreshBtn = widget.NewButtonWithIcon("刷新", theme.ViewRefreshIcon(), g.onRefresh)
	g.diskSelect = widget.NewSelect(nil, g.onDiskChanged)
	g.diskSelect.PlaceHolder = "请选择磁盘"
	diskBtn := container.NewGridWrap(fyne.NewSize(94, rowHeight), container.NewStack(g.refreshBtn))
	diskRow := labeledRow("选择磁盘", container.NewBorder(nil, nil, nil, diskBtn, g.diskSelect))

	// 镜像路径：可手动输入/粘贴，也可点“浏览...”弹出文件选择框
	g.pathEntry = widget.NewEntry()
	g.pathEntry.PlaceHolder = "例如 /mnt/disk/sda.dimg，可直接粘贴路径"
	g.pathEntry.OnChanged = func(string) { g.updateHint() }
	g.pathEntry.OnSubmitted = func(string) { g.updateHint() }
	g.browseBtn = widget.NewButtonWithIcon("浏览...", theme.FolderOpenIcon(), g.openBrowse)
	pathBtn := container.NewGridWrap(fyne.NewSize(94, rowHeight), container.NewStack(g.browseBtn))
	pathRow := labeledRow("镜像路径", container.NewBorder(nil, nil, nil, pathBtn, g.pathEntry))

	g.hint = widget.NewLabel("")
	g.hint.Truncation = fyne.TextTruncateEllipsis

	g.restoreBtn = widget.NewButtonWithIcon("从镜像恢复", theme.DownloadIcon(), g.onRestore)
	g.restoreBtn.Importance = widget.DangerImportance
	g.backupBtn = widget.NewButtonWithIcon("备份到镜像", theme.UploadIcon(), g.onBackup)
	g.backupBtn.Importance = widget.HighImportance
	buttons := container.NewHBox(
		layout.NewSpacer(),
		container.NewGridWrap(fyne.NewSize(190, 46), g.restoreBtn),
		container.NewGridWrap(fyne.NewSize(190, 46), g.backupBtn),
	)

	body := container.NewVBox(
		layout.NewSpacer(),
		diskRow,
		pathRow,
		g.hint,
		layout.NewSpacer(),
	)
	content := container.NewBorder(
		container.NewVBox(header, widget.NewSeparator()),
		container.NewVBox(widget.NewSeparator(), buttons),
		nil, nil,
		container.NewPadded(body),
	)
	g.win.SetContent(content)
	g.win.SetCloseIntercept(func() {
		if g.running {
			return
		}
		g.win.Close()
	})
}

func labeledRow(label string, control fyne.CanvasObject) fyne.CanvasObject {
	lbl := container.NewVBox(layout.NewSpacer(), widget.NewLabel(label), layout.NewSpacer())
	return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(90, rowHeight), lbl), nil, control)
}

// ---------- 数据加载 ----------

func (g *gui) onRefresh() {
	g.loadDisks()
	g.updateHint()
}

func (g *gui) loadDisks() {
	out, err := exec.Command("lsblk", "-J", "-b", "-o",
		"NAME,PATH,TYPE,SIZE,FSTYPE,LABEL,MOUNTPOINTS,PARTN,PKNAME,MODEL").Output()
	if err != nil {
		dialog.ShowError(fmt.Errorf("读取磁盘列表失败: %v", err), g.win)
		return
	}
	var res lsblkResult
	if err := json.Unmarshal(out, &res); err != nil {
		dialog.ShowError(fmt.Errorf("解析磁盘列表失败: %v", err), g.win)
		return
	}
	prevPath := ""
	if g.selectedDisk >= 0 && g.selectedDisk < len(g.disks) {
		prevPath = g.disks[g.selectedDisk].Path
	}
	var disks []diskInfo
	var opts []string
	for _, d := range res.Blockdevices {
		if d.Type != "disk" || d.Size == 0 {
			continue
		}
		if strings.HasPrefix(d.Name, "loop") || strings.HasPrefix(d.Name, "ram") {
			continue
		}
		disks = append(disks, d)
		opts = append(opts, d.display())
	}
	g.disks = disks
	g.diskOptions = opts
	g.selectedDisk = -1
	sel := ""
	if prevPath != "" {
		for i, d := range disks {
			if d.Path == prevPath {
				g.selectedDisk = i
				sel = opts[i]
				break
			}
		}
	}
	g.diskSelect.Options = opts
	g.diskSelect.Refresh()
	if g.selectedDisk >= 0 {
		g.diskSelect.SetSelected(sel)
	} else {
		g.diskSelect.ClearSelected()
	}
	g.updateHint()
}

func (g *gui) onDiskChanged(s string) {
	for i, o := range g.diskOptions {
		if o == s {
			g.selectedDisk = i
			break
		}
	}
	g.updateHint()
}

func (g *gui) currentDisk() (diskInfo, bool) {
	if g.selectedDisk < 0 || g.selectedDisk >= len(g.disks) {
		return diskInfo{}, false
	}
	return g.disks[g.selectedDisk], true
}

func (g *gui) defaultBackupPath(d diskInfo) string {
	return filepath.Join(defaultDir(), defaultImageName(d))
}

func defaultImageName(d diskInfo) string {
	dev := strings.TrimPrefix(d.Path, "/dev/")
	dev = strings.ReplaceAll(dev, "/", "_")
	return fmt.Sprintf("%s_%s%s", dev, time.Now().Format("20060102-150405"), imgSuffix)
}

func defaultDir() string {
	return "/"
}

func (g *gui) updateHint() {
	if g.running {
		return
	}
	d, hasDisk := g.currentDisk()
	p := strings.TrimSpace(g.pathEntry.Text)
	switch {
	case !hasDisk && p == "":
		g.hint.SetText("请选择磁盘，并填写或浏览选择镜像路径（.dimg）")
	case !hasDisk:
		g.hint.SetText("请选择要操作的磁盘")
	case p == "":
		g.hint.SetText("请填写或浏览选择镜像路径（.dimg）")
	default:
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			g.hint.SetText(fmt.Sprintf("恢复模式：用镜像 %s 恢复到 %s（%s）", filepath.Base(p), d.Path, fmtSize(d.Size)))
		} else if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			g.hint.SetText(fmt.Sprintf("备份模式：把 %s（%s）备份为 %s", d.Path, fmtSize(d.Size), filepath.Join(p, defaultImageName(d))))
		} else {
			g.hint.SetText(fmt.Sprintf("备份模式：把 %s（%s）备份到 %s", d.Path, fmtSize(d.Size), p))
		}
	}
}

func (d diskInfo) mountedList() []string {
	var ms []string
	for _, m := range d.Mounts {
		if m != "" {
			ms = append(ms, m)
		}
	}
	for _, p := range d.Children {
		for _, m := range p.Mounts {
			if m != "" {
				ms = append(ms, p.Path+" "+m)
			}
		}
	}
	return ms
}

func (d diskInfo) display() string {
	parts := []string{d.Path}
	if m := strings.TrimSpace(d.Model); m != "" {
		parts = append(parts, m)
	}
	parts = append(parts, fmtSize(d.Size), fmt.Sprintf("%d 个分区", len(d.Children)))
	if len(d.mountedList()) > 0 {
		parts = append(parts, "已挂载")
	} else {
		parts = append(parts, "未挂载")
	}
	return strings.Join(parts, " · ")
}

// ---------- 文件选择框（路径可编辑/粘贴） ----------

type browser struct {
	g         *gui
	dir       string
	entries   []fileEntry
	pathEntry *widget.Entry
	nameEntry *widget.Entry
	errLabel  *widget.Label
	list      *widget.List
	win       fyne.Window
}

func (g *gui) openBrowse() {
	if g.browseWin != nil {
		g.browseWin.RequestFocus()
		return
	}
	start := strings.TrimSpace(g.pathEntry.Text)
	dir := defaultDir()
	fileName := ""
	if start != "" {
		if fi, err := os.Stat(start); err == nil {
			if fi.IsDir() {
				dir = start
			} else {
				dir = filepath.Dir(start)
				fileName = filepath.Base(start)
			}
		} else if strings.HasSuffix(start, string(os.PathSeparator)) {
			if fi, err := os.Stat(filepath.Clean(start)); err == nil && fi.IsDir() {
				dir = filepath.Clean(start)
			}
		}
	}
	if fileName == "" {
		if d, ok := g.currentDisk(); ok {
			fileName = defaultImageName(d)
		} else {
			fileName = "backup.dimg"
		}
	}
	b := &browser{g: g, dir: dir}
	b.show(fileName)
}

func (b *browser) show(fileName string) {
	b.pathEntry = widget.NewEntry()
	b.pathEntry.SetText(b.dir)
	b.pathEntry.PlaceHolder = "路径（可输入或粘贴，回车跳转）"
	b.pathEntry.OnSubmitted = func(s string) { b.navigate(strings.TrimSpace(s)) }

	b.errLabel = widget.NewLabel("")
	b.errLabel.Truncation = fyne.TextTruncateEllipsis
	b.errLabel.Hide()

	b.list = widget.NewList(
		func() int { return len(b.entries) },
		func() fyne.CanvasObject { return widget.NewLabel("") },
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id < 0 || id >= len(b.entries) {
				return
			}
			e := b.entries[id]
			lbl := o.(*widget.Label)
			switch {
			case e.name == "..":
				lbl.SetText("↑ 上级目录")
			case e.dir:
				lbl.SetText("▸ " + e.name + "/")
			default:
				lbl.SetText("  " + e.name + "    (" + fmtSize(uint64(e.size)) + ")")
			}
		},
	)
	b.list.OnSelected = func(id widget.ListItemID) {
		if id < 0 || id >= len(b.entries) {
			return
		}
		e := b.entries[id]
		if e.dir {
			b.goDir(e.path)
			return
		}
		b.setErr("")
		b.nameEntry.SetText(e.name)
	}

	b.nameEntry = widget.NewEntry()
	b.nameEntry.SetText(fileName)
	b.nameEntry.PlaceHolder = "文件名，例如 sda.dimg"
	b.nameEntry.OnSubmitted = func(string) { b.confirm() }
	okBtn := widget.NewButton("确定", b.confirm)
	okBtn.Importance = widget.HighImportance
	cancelBtn := widget.NewButton("取消", b.close)
	cancelGrid := container.NewGridWrap(fyne.NewSize(88, rowHeight), container.NewStack(cancelBtn))
	okGrid := container.NewGridWrap(fyne.NewSize(88, rowHeight), container.NewStack(okBtn))
	// 顶部只保留一行：路径 + 文件名 + 取消 + 确定，下方全部给目录列表
	topRow := container.NewBorder(nil, nil, nil, container.NewHBox(cancelGrid, okGrid),
		container.NewGridWithColumns(2, b.pathEntry, b.nameEntry))

	body := container.NewBorder(
		container.NewVBox(topRow, b.errLabel),
		nil,
		nil, nil,
		b.list,
	)

	w := b.g.app.NewWindow("选择镜像文件或保存位置")
	w.Resize(fyne.NewSize(780, 700))
	b.win = w
	b.g.browseWin = w
	w.SetContent(container.NewPadded(body))
	w.SetCloseIntercept(b.close)
	b.goDir(b.dir)
	w.CenterOnScreen()
	w.Show()
	w.RequestFocus()
}

func (b *browser) setErr(msg string) {
	if msg == "" {
		b.errLabel.SetText("")
		b.errLabel.Hide()
		return
	}
	b.errLabel.SetText(msg)
	b.errLabel.Show()
}

func (b *browser) close() {
	b.g.browseWin = nil
	if b.win != nil {
		w := b.win
		b.win = nil
		w.Close()
	}
}

func (b *browser) goDir(dir string) {
	if dir == "" {
		dir = "/"
	}
	entries, err := readDirEntries(dir)
	if err != nil {
		b.setErr("无法打开目录: " + dir)
		return
	}
	b.dir = dir
	b.entries = entries
	b.pathEntry.SetText(dir)
	b.setErr("")
	b.list.UnselectAll()
	b.list.Refresh()
}

func (b *browser) navigate(input string) {
	if input == "" {
		b.setErr("请输入路径")
		return
	}
	if fi, err := os.Stat(input); err == nil {
		if fi.IsDir() {
			b.goDir(input)
			return
		}
		// 指向已存在的文件：跳到其目录并选中文件名
		b.goDir(filepath.Dir(input))
		b.nameEntry.SetText(filepath.Base(input))
		return
	}
	// 不存在：若父目录存在且像是镜像文件路径，则当作新文件名
	parent := filepath.Dir(input)
	if pf, err := os.Stat(parent); err == nil && pf.IsDir() {
		if strings.HasSuffix(strings.ToLower(input), imgSuffix) {
			b.goDir(parent)
			b.nameEntry.SetText(filepath.Base(input))
			return
		}
		b.setErr("该目录下不存在文件: " + input)
		return
	}
	b.setErr("路径不存在: " + input)
}

func (b *browser) confirm() {
	name := strings.TrimSpace(b.nameEntry.Text)
	if name == "" {
		b.setErr("请填写镜像文件名，例如 sda.dimg")
		return
	}
	var full string
	if filepath.IsAbs(name) {
		full = filepath.Clean(name)
	} else {
		full = filepath.Join(b.dir, name)
	}
	if fi, err := os.Stat(full); err == nil && fi.IsDir() {
		b.setErr("这是目录，请填写镜像文件名")
		return
	}
	if pf, err := os.Stat(filepath.Dir(full)); err != nil || !pf.IsDir() {
		b.setErr("目录不存在: " + filepath.Dir(full))
		return
	}
	b.close()
	b.g.pathEntry.SetText(full)
	b.g.updateHint()
}

func readDirEntries(dir string) ([]fileEntry, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var dirs, files []fileEntry
	for _, de := range des {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		if de.IsDir() {
			dirs = append(dirs, fileEntry{name: name, path: full, dir: true})
			continue
		}
		if strings.HasSuffix(strings.ToLower(name), imgSuffix) {
			var sz int64
			if fi, e := de.Info(); e == nil {
				sz = fi.Size()
			}
			files = append(files, fileEntry{name: name, path: full, size: sz})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].name) < strings.ToLower(dirs[j].name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].name) < strings.ToLower(files[j].name) })
	var out []fileEntry
	if dir != "/" {
		out = append(out, fileEntry{name: "..", path: filepath.Dir(dir), dir: true})
	}
	out = append(out, dirs...)
	out = append(out, files...)
	return out, nil
}

// ---------- 操作 ----------

func (g *gui) onBackup() {
	if g.running {
		return
	}
	d, ok := g.currentDisk()
	if !ok {
		dialog.ShowInformation("提示", "请先在下拉框中选择磁盘", g.win)
		return
	}
	raw := strings.TrimSpace(g.pathEntry.Text)
	if raw == "" {
		dialog.ShowInformation("提示", "请填写镜像路径，或点击“浏览...”选择保存位置", g.win)
		return
	}
	target := raw
	if fi, err := os.Stat(target); err == nil && fi.IsDir() {
		target = filepath.Join(target, defaultImageName(d))
	}
	if filepath.Ext(target) == "" {
		target += imgSuffix
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(defaultDir(), target)
	}
	if ms := d.mountedList(); len(ms) > 0 {
		dialog.ShowError(fmt.Errorf("磁盘 %s 有分区仍处于挂载状态:\n%s\n\n请先卸载后再备份", d.Path, strings.Join(ms, "\n")), g.win)
		return
	}
	exists := false
	if fi, err := os.Stat(target); err == nil {
		if fi.IsDir() {
			dialog.ShowError(fmt.Errorf("目标路径是目录: %s", target), g.win)
			return
		}
		exists = true
	}
	pf, err := os.Stat(filepath.Dir(target))
	if err != nil || !pf.IsDir() {
		dialog.ShowError(fmt.Errorf("目录不存在: %s", filepath.Dir(target)), g.win)
		return
	}
	g.pathEntry.SetText(target)

	msg := fmt.Sprintf("源磁盘: %s (%s，%d 个分区)\n输出镜像: %s\n\n备份过程请勿断电或拔出磁盘。",
		d.Path, fmtSize(d.Size), len(d.Children), target)
	if exists {
		msg = fmt.Sprintf("源磁盘: %s (%s，%d 个分区)\n输出镜像: %s\n\n目标镜像已存在，开始备份将覆盖它！\n备份过程请勿断电或拔出磁盘。",
			d.Path, fmtSize(d.Size), len(d.Children), target)
	}
	dialog.NewCustomConfirm("确认备份", "开始备份", "取消", widget.NewLabel(msg), func(ok bool) {
		if !ok {
			return
		}
		if exists {
			if err := os.Remove(target); err != nil {
				dialog.ShowError(fmt.Errorf("无法覆盖已有文件: %v", err), g.win)
				return
			}
		}
		g.startOp("backup", d, target, nil)
	}, g.win).Show()
}

func (g *gui) onRestore() {
	if g.running {
		return
	}
	d, ok := g.currentDisk()
	if !ok {
		dialog.ShowInformation("提示", "请先在下拉框中选择磁盘", g.win)
		return
	}
	raw := strings.TrimSpace(g.pathEntry.Text)
	if raw == "" {
		dialog.ShowInformation("提示", "请填写镜像路径，或点击“浏览...”选择 .dimg 镜像文件", g.win)
		return
	}
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(defaultDir(), path)
	}
	if fi, err := os.Stat(path); err != nil || fi.IsDir() {
		dialog.ShowError(fmt.Errorf("镜像文件不存在: %s", path), g.win)
		return
	}
	h, err := readImageHeader(path)
	if err != nil {
		dialog.ShowError(err, g.win)
		return
	}
	if ms := d.mountedList(); len(ms) > 0 {
		dialog.ShowError(fmt.Errorf("目标磁盘 %s 有分区仍处于挂载状态:\n%s\n\n请先卸载后再恢复", d.Path, strings.Join(ms, "\n")), g.win)
		return
	}
	if d.Size < h.DiskBytes {
		dialog.ShowError(fmt.Errorf("目标盘容量不足：镜像需要 %s，目标盘只有 %s", fmtSize(h.DiskBytes), fmtSize(d.Size)), g.win)
		return
	}
	msg := fmt.Sprintf("镜像文件: %s\n镜像源盘: %s (%s，%d 个分区)\n目标磁盘: %s (%s)\n\n警告：恢复将清空目标磁盘上的全部数据，且无法撤销！",
		filepath.Base(path), h.SourceDisk, fmtSize(h.DiskBytes), len(h.Partitions), d.Path, fmtSize(d.Size))
	dialog.NewCustomConfirm("确认恢复", "确认恢复", "取消", widget.NewLabel(msg), func(ok bool) {
		if ok {
			g.startOp("restore", d, path, h)
		}
	}, g.win).Show()
}

func (g *gui) setBusy(busy bool) {
	g.running = busy
	if busy {
		g.backupBtn.Disable()
		g.restoreBtn.Disable()
		g.refreshBtn.Disable()
		g.diskSelect.Disable()
		g.pathEntry.Disable()
		g.browseBtn.Disable()
	} else {
		g.backupBtn.Enable()
		g.restoreBtn.Enable()
		g.refreshBtn.Enable()
		g.diskSelect.Enable()
		g.pathEntry.Enable()
		g.browseBtn.Enable()
	}
}

var pctRe = regexp.MustCompile(`Completed:\s*([0-9]+(?:\.[0-9]+)?)%`)

func (g *gui) startOp(kind string, d diskInfo, path string, h *imageHeader) {
	cli, err := findCLI()
	if err != nil {
		dialog.ShowError(err, g.win)
		return
	}
	var args []string
	totalStages := 1 + len(d.Children)
	title := "正在备份 " + d.Path
	if kind == "backup" {
		args = []string{"backup", d.Path, path}
	} else {
		totalStages = 1 + len(h.Partitions)
		args = []string{"restore", path, d.Path}
		title = "正在恢复镜像到 " + d.Path
	}

	cmd := exec.Command(cli, args...)
	cmd.Env = append(os.Environ(), "DIMG_VERBOSE=1")
	pr, pw, err := os.Pipe()
	if err != nil {
		dialog.ShowError(err, g.win)
		return
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if kind == "restore" {
		// 自动应答命令行的目标盘确认提示
		cmd.Stdin = strings.NewReader(d.Path + "\n")
	}
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		dialog.ShowError(fmt.Errorf("启动失败: %v", err), g.win)
		return
	}
	pw.Close()
	g.setBusy(true)

	status := widget.NewLabel("准备中...")
	status.Truncation = fyne.TextTruncateEllipsis
	bar := widget.NewProgressBar()
	bar.Min = 0
	bar.Max = 100
	logLabel := widget.NewLabel("")
	logLabel.Truncation = fyne.TextTruncateEllipsis
	body := container.NewVBox(status, bar, logLabel)
	dlg := dialog.NewCustomWithoutButtons(title, body, g.win)
	dlg.Resize(fyne.NewSize(620, 230))
	dlg.SetButtons([]fyne.CanvasObject{widget.NewButton("取消", func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})})
	dlg.Show()

	start := time.Now()
	go func() {
		defer pr.Close()
		reader := bufio.NewReader(pr)
		stage := 0
		stageName := "准备中..."
		frac := 0.0
		var logLines []string
		var line strings.Builder
		flush := func() {
			s := strings.TrimSpace(line.String())
			line.Reset()
			if s == "" {
				return
			}
			// 恢复时命令行会先输出 "输入目标磁盘路径以确认: "，没有换行，需剥离提示前缀
			if i := strings.Index(s, "输入目标磁盘路径以确认:"); i >= 0 {
				s = strings.TrimSpace(s[i+len("输入目标磁盘路径以确认:"):])
				if s == "" {
					return
				}
			}
			switch {
			case strings.HasPrefix(s, "Elapsed:"), strings.HasPrefix(s, "Total Time:"),
				strings.HasPrefix(s, "Partclone"), strings.HasPrefix(s, "Starting to"),
				strings.HasPrefix(s, "Reading Super"), strings.HasPrefix(s, "Calculating bitmap"),
				strings.HasPrefix(s, "done!"), strings.HasPrefix(s, "File system:"),
				strings.HasPrefix(s, "Device size:"), strings.HasPrefix(s, "Space in use:"),
				strings.HasPrefix(s, "Free Space:"), strings.HasPrefix(s, "Block size:"),
				strings.HasPrefix(s, "Syncing"), strings.HasPrefix(s, "Cloned successfully"),
				strings.HasPrefix(s, "Partclone successfully"):
				// 忽略 partclone 的样板输出
			default:
				logLines = append(logLines, s)
				if len(logLines) > 4 {
					logLines = logLines[len(logLines)-4:]
				}
			}
			if m := pctRe.FindStringSubmatch(s); m != nil {
				if v, e := strconv.ParseFloat(m[1], 64); e == nil {
					frac = v / 100.0
				}
			}
			if kind == "backup" {
				if strings.HasPrefix(s, "备份磁盘头部") {
					stage = 0
					stageName = "备份磁盘头部"
					frac = 0
				} else if strings.HasPrefix(s, "备份 /dev/") {
					stage++
					if i := strings.Index(s, "("); i > 0 {
						stageName = strings.TrimSpace(s[:i])
					} else {
						stageName = s
					}
					frac = 0
				}
			} else if strings.HasPrefix(s, "恢复 /dev/") {
				stage++
				if i := strings.Index(s, " -> "); i > 0 {
					stageName = "恢复 " + strings.TrimSpace(s[:i])
				} else {
					stageName = s
				}
				frac = 0
			}
			overall := (float64(stage) + frac) / float64(totalStages) * 100
			if overall > 99.9 && stage+1 < totalStages {
				overall = 99.9
			}
			if overall < 0 {
				overall = 0
			}
			if overall > 100 {
				overall = 100
			}
			st := fmt.Sprintf("%s   已用时 %s", stageName, time.Since(start).Round(time.Second))
			if frac > 0 {
				st = fmt.Sprintf("%s  %.0f%%   已用时 %s", stageName, frac*100, time.Since(start).Round(time.Second))
			}
			lg := strings.Join(logLines, "  |  ")
			fyne.Do(func() {
				status.SetText(st)
				bar.SetValue(overall)
				logLabel.SetText(lg)
			})
		}
		buf := make([]byte, 4096)
		for {
			n, rerr := reader.Read(buf)
			for _, b := range buf[:n] {
				if b == '\r' || b == '\n' {
					flush()
				} else if b >= 32 || b == '\t' {
					line.WriteByte(b)
				}
			}
			if rerr != nil {
				flush()
				break
			}
		}
		werr := cmd.Wait()
		elapsed := time.Since(start).Round(time.Second)
		fyne.Do(func() {
			dlg.Hide()
			g.setBusy(false)
			g.loadDisks()
			g.updateHint()
			if werr != nil {
				msg := fmt.Sprintf("操作失败: %v", werr)
				if len(logLines) > 0 {
					msg += "\n\n最近输出:\n" + strings.Join(logLines, "\n")
				}
				dialog.NewCustom("操作失败", "确定", widget.NewLabel(msg), g.win).Show()
				return
			}
			var okMsg string
			if kind == "backup" {
				okMsg = fmt.Sprintf("备份完成\n\n镜像文件: %s\n用时: %s", path, elapsed)
			} else {
				okMsg = fmt.Sprintf("恢复完成\n\n目标磁盘: %s\n用时: %s\n\n请检查目标盘启动与数据是否正常。", d.Path, elapsed)
			}
			dialog.NewCustom("完成", "确定", widget.NewLabel(okMsg), g.win).Show()
		})
	}()
}

func findCLI() (string, error) {
	var cands []string
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "dimg"))
	}
	if p, err := exec.LookPath("dimg"); err == nil {
		cands = append(cands, p)
	}
	cands = append(cands, "/mnt/disk/dimg")
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("未找到 dimg 程序，请把它和本程序放在同一目录")
}

func readImageHeader(path string) (*imageHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("无法打开镜像: %v", err)
	}
	defer f.Close()
	magic := make([]byte, 8)
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != "DIMG0001" {
		return nil, fmt.Errorf("不是有效的 DIMG 镜像文件")
	}
	var lb [4]byte
	if _, err := io.ReadFull(f, lb[:]); err != nil {
		return nil, fmt.Errorf("镜像头损坏")
	}
	n := binary.LittleEndian.Uint32(lb[:])
	if n == 0 || n > 16*1024*1024 {
		return nil, fmt.Errorf("镜像头长度无效")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, fmt.Errorf("镜像头损坏")
	}
	var h imageHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("镜像头解析失败: %v", err)
	}
	if h.Format != "DIMG" || h.Version != 1 {
		return nil, fmt.Errorf("不支持的镜像格式或版本")
	}
	return &h, nil
}

func fmtSize(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), []string{"KB", "MB", "GB", "TB", "PB"}[exp])
}
