package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

const (
	mainW   = 840
	mainH   = 660
	browseW = 780
	browseH = 700
)

// 深色主题配色
var (
	colBg       = color.RGBA{0x1e, 0x1f, 0x22, 255}
	colPanel    = color.RGBA{0x2b, 0x2d, 0x31, 255}
	colPanelHi  = color.RGBA{0x35, 0x37, 0x3c, 255}
	colBorder   = color.RGBA{0x45, 0x47, 0x4c, 255}
	colInput    = color.RGBA{0x11, 0x12, 0x14, 255}
	colText     = color.RGBA{0xf2, 0xf3, 0xf5, 255}
	colMuted    = color.RGBA{0x9a, 0xa0, 0xa6, 255}
	colAccent   = color.RGBA{0x3b, 0x82, 0xf6, 255}
	colAccentHi = color.RGBA{0x25, 0x63, 0xeb, 255}
	colDanger   = color.RGBA{0xdc, 0x26, 0x26, 255}
	colDangerHi = color.RGBA{0xb9, 0x1c, 0x1c, 255}
	colDisabled = color.RGBA{0x2a, 0x2c, 0x30, 255}
	colErr      = color.RGBA{0xf8, 0x71, 0x71, 255}
	colWhite    = color.RGBA{0xff, 0xff, 0xff, 255}
)

const (
	btnSecondary = iota
	btnPrimary
	btnDanger
)

type rect struct{ x, y, w, h int }

func (r rect) hit(x, y int) bool {
	return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

// 主窗口布局（三个 Tab：备份 / 恢复 / 修改镜像元数据）
var (
	rTabBackup  = rect{24, 16, 130, 36}
	rTabRestore = rect{162, 16, 130, 36}
	rTabEdit    = rect{300, 16, 156, 36}

	rSelect  = rect{112, 96, mainW - 24 - 94 - 8 - 112, 36}
	rRefresh = rect{mainW - 24 - 94, 96, 94, 36}
	rPath    = rect{112, 148, mainW - 24 - 94 - 8 - 112, 36}
	rBrowse  = rect{mainW - 24 - 94, 148, 94, 36}
	rElastic = rect{112, 200, mainW - 24 - 112, 36}
	rExpand  = rect{112, 200, mainW - 24 - 112, 26}

	rEditPath   = rect{112, 92, mainW - 24 - 94 - 8 - 94 - 8 - 112, 36}
	rEditBrowse = rect{mainW - 24 - 94 - 8 - 94, 92, 94, 36}
	rEditLoad   = rect{mainW - 24 - 94, 92, 94, 36}

	rRestore = rect{mainW - 24 - 190, mainH - 24 - 44, 190, 44}
	rBackup  = rect{mainW - 24 - 190, mainH - 24 - 44, 190, 44}
)

// 文件选择窗口顶部一行布局
var (
	rBPath   = rect{24, 24, 330, 38}
	rBName   = rect{362, 24, 234, 38}
	rBCancel = rect{604, 24, 72, 38}
	rBOK     = rect{684, 24, 72, 38}
)

var gFaces map[int]font.Face

func initFonts() error {
	cands := []string{
		"/usr/share/fonts/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/google-noto-cjk/NotoSansCJK-Regular.ttc",
	}
	var data []byte
	for _, p := range cands {
		if b, err := os.ReadFile(p); err == nil {
			data = b
			break
		}
	}
	if data == nil {
		_ = filepath.Walk("/usr/share/fonts", func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			n := strings.ToLower(info.Name())
			if strings.HasSuffix(n, ".ttc") && strings.Contains(n, "cjk") {
				if b, e := os.ReadFile(p); e == nil {
					data = b
					return filepath.SkipAll
				}
			}
			return nil
		})
	}
	if data == nil {
		for _, p := range []string{
			"/usr/share/fonts/dejavu/DejaVuSans.ttf",
			"/usr/share/fonts/Adwaita/AdwaitaSans-Regular.ttf",
			"/usr/share/fonts/liberation/LiberationSans-Regular.ttf",
		} {
			if b, err := os.ReadFile(p); err == nil {
				data = b
				break
			}
		}
	}
	if data == nil {
		return fmt.Errorf("未找到可用字体（需要 Noto Sans CJK 或 DejaVu Sans）")
	}
	coll, err := opentype.ParseCollection(data)
	if err != nil {
		return fmt.Errorf("解析字体失败: %v", err)
	}
	idx := 0
	for i := 0; i < coll.NumFonts(); i++ {
		f, err := coll.Font(i)
		if err != nil {
			continue
		}
		name, _ := f.Name(nil, sfnt.NameIDFamily)
		ln := strings.ToLower(name)
		if strings.Contains(ln, "cjk sc") && !strings.Contains(ln, "mono") {
			idx = i
			break
		}
	}
	f, err := coll.Font(idx)
	if err != nil {
		return fmt.Errorf("选择字体失败: %v", err)
	}
	gFaces = map[int]font.Face{}
	for _, sz := range []int{12, 13, 14, 15, 16, 17, 18, 22} {
		fc, err := opentype.NewFace(f, &opentype.FaceOptions{
			Size: float64(sz), DPI: 72, Hinting: font.HintingFull,
		})
		if err != nil {
			return fmt.Errorf("创建字体尺寸失败: %v", err)
		}
		gFaces[sz] = fc
	}
	return nil
}

func face(px int) font.Face {
	if f, ok := gFaces[px]; ok {
		return f
	}
	return gFaces[15]
}

func tw(px int, s string) int {
	if s == "" {
		return 0
	}
	return font.MeasureString(face(px), s).Ceil()
}

// vtop 计算文字在 [y, y+h) 内垂直居中时的顶部坐标
func vtop(px, y, h int) int {
	m := face(px).Metrics()
	th := (m.Ascent + m.Descent).Ceil()
	return y + (h-th)/2
}

func fitText(px int, s string, maxW int) string {
	if tw(px, s) <= maxW {
		return s
	}
	rs := []rune(s)
	for len(rs) > 0 {
		rs = rs[:len(rs)-1]
		if tw(px, string(rs)+"…") <= maxW {
			return string(rs) + "…"
		}
	}
	return "…"
}

func wrapText(px int, s string, maxW int) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if para == "" {
			out = append(out, "")
			continue
		}
		var cur []rune
		for _, r := range para {
			if len(cur) > 0 && tw(px, string(cur)+string(r)) > maxW {
				out = append(out, string(cur))
				cur = cur[:0]
			}
			cur = append(cur, r)
		}
		out = append(out, string(cur))
	}
	return out
}

type canvas struct {
	img *image.RGBA
	w   int
	h   int
}

func newCanvas(w, h int, bg color.RGBA) *canvas {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := &canvas{img: img, w: w, h: h}
	c.fill(0, 0, w, h, bg)
	return c
}

func (c *canvas) fill(x, y, w, h int, col color.RGBA) {
	x0, y0 := maxInt(x, 0), maxInt(y, 0)
	x1, y1 := minInt(x+w, c.w), minInt(y+h, c.h)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	pix := c.img.Pix
	for yy := y0; yy < y1; yy++ {
		off := yy*c.img.Stride + x0*4
		for xx := x0; xx < x1; xx++ {
			pix[off] = col.R
			pix[off+1] = col.G
			pix[off+2] = col.B
			pix[off+3] = 255
			off += 4
		}
	}
}

func (c *canvas) blend(x, y, w, h int, col color.RGBA, alpha uint8) {
	x0, y0 := maxInt(x, 0), maxInt(y, 0)
	x1, y1 := minInt(x+w, c.w), minInt(y+h, c.h)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	a := int(alpha)
	pix := c.img.Pix
	for yy := y0; yy < y1; yy++ {
		off := yy*c.img.Stride + x0*4
		for xx := x0; xx < x1; xx++ {
			pix[off] = uint8((int(pix[off])*(255-a) + int(col.R)*a) / 255)
			pix[off+1] = uint8((int(pix[off+1])*(255-a) + int(col.G)*a) / 255)
			pix[off+2] = uint8((int(pix[off+2])*(255-a) + int(col.B)*a) / 255)
			off += 4
		}
	}
}

func (c *canvas) rrect(x, y, w, h, r int, col color.RGBA) {
	if r <= 0 || w < 2 || h < 2 {
		c.fill(x, y, w, h, col)
		return
	}
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	rr := float64(r)
	for yy := 0; yy < h; yy++ {
		inset := 0
		if yy < r || yy >= h-r {
			var dy float64
			if yy < r {
				dy = rr - float64(yy) - 0.5
			} else {
				dy = float64(yy) - (float64(h-r) + 0.5)
			}
			hw := math.Sqrt(rr*rr - dy*dy)
			inset = int(math.Ceil(rr - hw))
			if inset < 0 {
				inset = 0
			}
			if inset > r {
				inset = r
			}
		}
		if w-2*inset > 0 {
			c.fill(x+inset, y+yy, w-2*inset, 1, col)
		}
	}
}

func (c *canvas) rbox(x, y, w, h, r int, fill, border color.RGBA) {
	c.rrect(x, y, w, h, r, border)
	if w > 2 && h > 2 {
		ir := r - 1
		if ir < 0 {
			ir = 0
		}
		c.rrect(x+1, y+1, w-2, h-2, ir, fill)
	}
}

func (c *canvas) text(px, x, top int, col color.RGBA, s string) int {
	if s == "" {
		return 0
	}
	m := face(px).Metrics()
	d := font.Drawer{
		Dst:  c.img,
		Src:  image.NewUniform(col),
		Face: face(px),
		Dot:  fixed.P(x, top+m.Ascent.Ceil()),
	}
	d.DrawString(s)
	return d.Dot.X.Ceil() - x
}

func drawButton(c *canvas, r rect, label string, style int, disabled bool) {
	bg := colPanelHi
	fg := colText
	switch style {
	case btnPrimary:
		bg = colAccent
		fg = colWhite
	case btnDanger:
		bg = colDanger
		fg = colWhite
	}
	if disabled {
		bg = colDisabled
		fg = colMuted
	}
	c.rrect(r.x, r.y, r.w, r.h, 6, bg)
	w := tw(15, label)
	c.text(15, r.x+(r.w-w)/2, vtop(15, r.y, r.h), fg, label)
}

func drawEntry(c *canvas, r rect, e *entry, focused bool, placeholder string, px int) {
	border := colBorder
	if focused {
		border = colAccent
	}
	c.rbox(r.x, r.y, r.w, r.h, 6, colInput, border)
	innerX := r.x + 10
	innerW := r.w - 20
	if innerW < 4 {
		return
	}
	top := vtop(px, r.y, r.h)
	rs := []rune(e.text)
	if len(rs) == 0 {
		if placeholder != "" {
			c.text(px, innerX, top, colMuted, fitText(px, placeholder, innerW))
		}
		if focused {
			c.fill(innerX, r.y+9, 2, r.h-18, colText)
		}
		return
	}
	start := 0
	for start < e.caret && tw(px, string(rs[start:e.caret])) > innerW-4 {
		start++
	}
	end := start
	for end < len(rs) && tw(px, string(rs[start:end+1])) <= innerW {
		end++
	}
	if e.hasSel() {
		sa, sb := e.selRange()
		a := maxInt(sa, start)
		b := minInt(sb, end)
		if a < b {
			x1 := innerX + tw(px, string(rs[start:a]))
			x2 := innerX + tw(px, string(rs[start:b]))
			c.blend(x1, r.y+7, x2-x1, r.h-14, colAccent, 110)
		}
	}
	c.text(px, innerX, top, colText, string(rs[start:end]))
	if focused {
		cc := e.caret
		if cc < start {
			cc = start
		}
		if cc > end {
			cc = end
		}
		cx := innerX + tw(px, string(rs[start:cc]))
		c.fill(cx, r.y+9, 2, r.h-18, colText)
	}
}

func drawTriangleDown(c *canvas, cx, cy int, col color.RGBA) {
	for i := 0; i < 4; i++ {
		c.fill(cx-4+i, cy-2+i, 9-2*i, 1, col)
	}
}

// ---------- 主窗口 ----------

func (a *App) renderMain() {
	if a.winMain == 0 {
		return
	}
	c := newCanvas(mainW, mainH, colBg)
	a.drawTabs(c)
	switch a.tab {
	case 0:
		a.renderBackupTab(c)
	case 1:
		a.renderRestoreTab(c)
	case 2:
		a.renderEditTab(c)
	}
	if a.modal != nil {
		a.drawModal(c)
	}
	a.present(a.winMain, a.pixMain, a.gcMain, c)
}

func (a *App) drawTabs(c *canvas) {
	tabs := []struct {
		r     rect
		label string
		idx   int
	}{
		{rTabBackup, "备份", 0},
		{rTabRestore, "恢复", 1},
		{rTabEdit, "修改镜像元数据", 2},
	}
	for _, t := range tabs {
		bg := colPanel
		fg := colMuted
		border := colBorder
		if a.tab == t.idx {
			bg = colPanelHi
			fg = colText
			border = colAccent
		}
		c.rbox(t.r.x, t.r.y, t.r.w, t.r.h, 8, bg, border)
		w := tw(15, t.label)
		c.text(15, t.r.x+(t.r.w-w)/2, vtop(15, t.r.y, t.r.h), fg, t.label)
	}
	c.fill(0, 66, mainW, 1, colBorder)
}

func (a *App) drawDiskSelect(c *canvas, label string) {
	c.text(15, 24, vtop(15, rSelect.y, rSelect.h), colText, label)
	selBorder := colBorder
	if a.ddOpen {
		selBorder = colAccent
	}
	c.rbox(rSelect.x, rSelect.y, rSelect.w, rSelect.h, 6, colInput, selBorder)
	selText := "请选择磁盘"
	selCol := colMuted
	if a.selectedDisk >= 0 && a.selectedDisk < len(a.diskOptions) {
		selText = a.diskOptions[a.selectedDisk]
		selCol = colText
	}
	c.text(15, rSelect.x+10, vtop(15, rSelect.y, rSelect.h), selCol,
		fitText(15, selText, rSelect.w-36))
	drawTriangleDown(c, rSelect.x+rSelect.w-16, rSelect.y+rSelect.h/2, colMuted)
	drawButton(c, rRefresh, "刷新", btnSecondary, a.running)
}

func (a *App) drawDiskDropdown(c *canvas) {
	if !a.ddOpen {
		return
	}
	itemH := 38
	n := len(a.diskOptions)
	if n == 0 {
		n = 1
	}
	listR := rect{rSelect.x, rSelect.y + rSelect.h + 2, rSelect.w, n*itemH + 4}
	if listR.y+listR.h > mainH-76 {
		listR.h = mainH - 76 - listR.y
	}
	c.rbox(listR.x, listR.y, listR.w, listR.h, 6, colPanel, colBorder)
	for i := 0; i < len(a.diskOptions); i++ {
		iy := listR.y + 2 + i*itemH
		if iy+itemH > listR.y+listR.h {
			break
		}
		if i == a.selectedDisk {
			c.rrect(listR.x+2, iy, listR.w-4, itemH, 4, colPanelHi)
		}
		c.text(14, listR.x+10, vtop(14, iy, itemH), colText,
			fitText(14, a.diskOptions[i], listR.w-20))
	}
	if len(a.diskOptions) == 0 {
		iy := listR.y + 2
		c.text(14, listR.x+10, vtop(14, iy, itemH), colMuted, "（未检测到磁盘）")
	}
}

func (a *App) renderBackupTab(c *canvas) {
	a.drawDiskSelect(c, "源磁盘")

	c.text(15, 24, vtop(15, rPath.y, rPath.h), colText, "输出镜像")
	drawEntry(c, rPath, &a.pathE, a.focusField == 1, "例如 /mnt/disk/sda.dimg（保存位置）", 15)
	drawButton(c, rBrowse, "浏览...", btnSecondary, a.running)

	// 弹性分区
	c.text(15, 24, vtop(15, rElastic.y, rElastic.h), colText, "弹性分区")
	eb := colBorder
	if a.ddElasticOpen {
		eb = colAccent
	}
	c.rbox(rElastic.x, rElastic.y, rElastic.w, rElastic.h, 6, colInput, eb)
	eText := "不设置（不启用弹性分区扩容）"
	eCol := colMuted
	if opts := a.elasticOptions(); len(opts) > 0 {
		sel := a.elasticSel
		if sel < 0 || sel >= len(opts) {
			sel = 0
		}
		eText = opts[sel]
		if sel > 0 {
			eCol = colText
		}
	}
	c.text(15, rElastic.x+10, vtop(15, rElastic.y, rElastic.h), eCol,
		fitText(15, eText, rElastic.w-36))
	drawTriangleDown(c, rElastic.x+rElastic.w-16, rElastic.y+rElastic.h/2, colMuted)

	c.text(14, 24, 264, colMuted, fitText(14, a.hint, mainW-48))

	c.fill(0, 584, mainW, 1, colBorder)
	drawButton(c, rBackup, "开始备份", btnPrimary, a.running)

	a.drawDiskDropdown(c)
	a.drawElasticDropdown(c)
}

func (a *App) drawElasticDropdown(c *canvas) {
	if !a.ddElasticOpen {
		return
	}
	itemH := 38
	opts := a.elasticOptions()
	listR := rect{rElastic.x, rElastic.y + rElastic.h + 2, rElastic.w, len(opts)*itemH + 4}
	if listR.y+listR.h > mainH-76 {
		listR.h = mainH - 76 - listR.y
	}
	c.rbox(listR.x, listR.y, listR.w, listR.h, 6, colPanel, colBorder)
	for i := range opts {
		iy := listR.y + 2 + i*itemH
		if iy+itemH > listR.y+listR.h {
			break
		}
		if i == a.elasticSel {
			c.rrect(listR.x+2, iy, listR.w-4, itemH, 4, colPanelHi)
		}
		c.text(14, listR.x+10, vtop(14, iy, itemH), colText,
			fitText(14, opts[i], listR.w-20))
	}
}

func (a *App) renderRestoreTab(c *canvas) {
	a.drawDiskSelect(c, "目标磁盘")

	c.text(15, 24, vtop(15, rPath.y, rPath.h), colText, "输入镜像")
	drawEntry(c, rPath, &a.pathE, a.focusField == 1, "例如 /mnt/disk/sda.dimg，可直接粘贴路径", 15)
	drawButton(c, rBrowse, "浏览...", btnSecondary, a.running)

	// 扩容选项
	cb := rect{rExpand.x, rExpand.y + (rExpand.h-18)/2, 18, 18}
	c.rbox(cb.x, cb.y, cb.w, cb.h, 4, colInput, colBorder)
	if a.expand {
		c.rbox(cb.x, cb.y, cb.w, cb.h, 4, colAccent, colAccent)
		for i := 0; i < 4; i++ {
			c.fill(cb.x+4+i, cb.y+9+i, 2, 2, colWhite)
		}
		for i := 0; i < 7; i++ {
			c.fill(cb.x+8+i, cb.y+12-i, 2, 2, colWhite)
		}
	}
	expCol := colText
	if a.running {
		expCol = colMuted
	}
	c.text(14, rExpand.x+28, vtop(14, rExpand.y, rExpand.h), expCol,
		fitText(14, "恢复时自动扩容到目标盘剩余空间（优先弹性分区，未标记时扩容最后分区）", rExpand.w-28))

	c.text(14, 24, 264, colMuted, fitText(14, a.hint, mainW-48))

	c.fill(0, 584, mainW, 1, colBorder)
	drawButton(c, rRestore, "开始恢复", btnDanger, a.running)

	a.drawDiskDropdown(c)
}

// ---------- 弹窗 ----------

type mbtn struct {
	r       rect
	label   string
	primary bool
	danger  bool
}

type modalGeom struct {
	box   rect
	lines []string
	btns  []mbtn
}

const (
	mInfo = iota
	mConfirm
	mProgress
)

func (a *App) layoutModal(m *modal) modalGeom {
	w := 540
	pad := 28
	if m.kind == mProgress {
		w = 580
	}
	innerW := w - pad*2
	titleH := 30
	var lines []string
	var msgH int
	if m.kind == mProgress {
		msgH = 22 + 14 + 12 + 12 + 20
		if a.prog.log != "" {
			msgH += 22
		}
	} else {
		lines = wrapText(14, m.msg, innerW)
		msgH = len(lines) * 22
	}
	h := pad + titleH + 10 + msgH + 16 + 38 + pad
	box := rect{(mainW - w) / 2, (mainH - h) / 2, w, h}
	btnY := box.y + h - pad - 38
	var btns []mbtn
	switch m.kind {
	case mInfo:
		label := m.okText
		if label == "" {
			label = "确定"
		}
		btns = append(btns, mbtn{rect{box.x + w - pad - 96, btnY, 96, 38}, label, true, false})
	case mConfirm:
		okLabel := m.okText
		if okLabel == "" {
			okLabel = "确定"
		}
		cancelLabel := m.cancelText
		if cancelLabel == "" {
			cancelLabel = "取消"
		}
		okX := box.x + w - pad - 96
		cancelX := okX - 10 - 96
		btns = append(btns, mbtn{rect{cancelX, btnY, 96, 38}, cancelLabel, false, false})
		btns = append(btns, mbtn{rect{okX, btnY, 96, 38}, okLabel, true, m.danger})
	case mProgress:
		btns = append(btns, mbtn{rect{box.x + w - pad - 96, btnY, 96, 38}, "取消", false, false})
	}
	return modalGeom{box: box, lines: lines, btns: btns}
}

func (a *App) drawModal(c *canvas) {
	m := a.modal
	g := a.layoutModal(m)
	c.blend(0, 0, mainW, mainH, color.RGBA{0, 0, 0, 255}, 140)
	box := g.box
	pad := 28
	c.rbox(box.x, box.y, box.w, box.h, 10, colPanel, colBorder)
	titleCol := colText
	if m.err {
		titleCol = colErr
	}
	c.text(18, box.x+pad, box.y+pad-4, titleCol, m.title)
	curY := box.y + pad + 30 + 10
	innerW := box.w - pad*2
	if m.kind == mProgress {
		elapsed := time.Since(m.start).Round(time.Second)
		status := fmt.Sprintf("%s   已用时 %s", a.prog.stageName, elapsed)
		if a.prog.frac > 0 {
			status = fmt.Sprintf("%s  %.0f%%   已用时 %s", a.prog.stageName, a.prog.frac*100, elapsed)
		}
		c.text(14, box.x+pad, curY, colText, fitText(14, status, innerW))
		curY += 22 + 14
		bar := rect{box.x + pad, curY, innerW, 12}
		c.rbox(bar.x, bar.y, bar.w, bar.h, 6, colInput, colBorder)
		pw := int(float64(innerW-4) * a.prog.overall / 100)
		if pw > 0 {
			c.rrect(bar.x+2, bar.y+2, pw, bar.h-4, 4, colAccent)
		}
		curY += 12 + 12
		c.text(13, box.x+pad, curY, colMuted, fitText(13, a.prog.log, innerW))
	} else {
		for _, ln := range g.lines {
			c.text(14, box.x+pad, curY, colText, ln)
			curY += 22
		}
	}
	for _, b := range g.btns {
		st := btnSecondary
		if b.primary {
			st = btnPrimary
		}
		if b.danger {
			st = btnDanger
		}
		drawButton(c, b.r, b.label, st, false)
	}
}

// ---------- 文件选择窗口 ----------

func browseListRect(errMsg string) rect {
	top := 74
	if errMsg != "" {
		top = 96
	}
	return rect{24, top, browseW - 48, browseH - 24 - top}
}

func (a *App) renderBrowse() {
	b := a.browse
	if b == nil {
		return
	}
	c := newCanvas(browseW, browseH, colBg)
	drawEntry(c, rBPath, &b.pathE, a.focusField == 2, "路径（可输入或粘贴，回车跳转）", 14)
	drawEntry(c, rBName, &b.nameE, a.focusField == 3, "文件名，例如 sda.dimg", 14)
	drawButton(c, rBCancel, "取消", btnSecondary, false)
	drawButton(c, rBOK, "确定", btnPrimary, false)
	if b.errMsg != "" {
		c.text(13, 24, 66, colErr, fitText(13, b.errMsg, browseW-48))
	}
	list := browseListRect(b.errMsg)
	c.rbox(list.x, list.y, list.w, list.h, 6, colInput, colBorder)
	rowH := 32
	visible := list.h / rowH
	if visible < 1 {
		visible = 1
	}
	maxScroll := len(b.entries) - visible
	if maxScroll < 0 {
		maxScroll = 0
	}
	if b.scroll > maxScroll {
		b.scroll = maxScroll
	}
	if b.scroll < 0 {
		b.scroll = 0
	}
	for i := 0; i < visible; i++ {
		idx := b.scroll + i
		if idx >= len(b.entries) {
			break
		}
		e := b.entries[idx]
		rowY := list.y + 4 + i*rowH
		if rowY+rowH > list.y+list.h-2 {
			break
		}
		if idx == b.selected {
			c.rrect(list.x+4, rowY, list.w-8, rowH, 4, colPanelHi)
		}
		var label string
		tx := list.x + 12
		switch {
		case e.name == "..":
			label = "上级目录"
			drawTriangleUp(c, list.x+18, rowY+rowH/2, colMuted)
			tx = list.x + 30
		case e.dir:
			label = e.name + "/"
			drawTriangleRight(c, list.x+13, rowY+rowH/2, colMuted)
			tx = list.x + 30
		default:
			label = e.name + "    (" + fmtSize(uint64(e.size)) + ")"
			tx = list.x + 30
		}
		c.text(14, tx, vtop(14, rowY, rowH), colText,
			fitText(14, label, list.x+list.w-tx-10))
	}
	if len(b.entries) > visible {
		trackX := list.x + list.w - 10
		trackY := list.y + 6
		trackH := list.h - 12
		c.rrect(trackX, trackY, 4, trackH, 2, colPanelHi)
		thumbH := trackH * visible / len(b.entries)
		if thumbH < 24 {
			thumbH = 24
		}
		thumbY := trackY
		if maxScroll > 0 {
			thumbY = trackY + (trackH-thumbH)*b.scroll/maxScroll
		}
		c.rrect(trackX, thumbY, 4, thumbH, 2, colMuted)
	}
	a.present(b.win, b.pix, b.gc, c)
}

func drawTriangleRight(c *canvas, x, y int, col color.RGBA) {
	for i := 0; i < 4; i++ {
		c.fill(x+i, y-4+i, 1, 8-2*i, col)
	}
}

func drawTriangleUp(c *canvas, x, y int, col color.RGBA) {
	for i := 0; i < 4; i++ {
		c.fill(x-i, y+i, 1+2*i, 1, col)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
