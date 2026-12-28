// dimg-gui: 极简图形界面，用于选择磁盘和镜像并执行备份/恢复。
// 纯 Go + X11（xgb）绘制，不依赖 cgo、OpenGL/Mesa 或 GTK，可任意交叉编译。
// 依赖同目录下的 dimg 命令行程序（找不到时会尝试 PATH 与 /mnt/disk/dimg）。
//
// 构建（任意装有 Go 的环境，可指定 GOOS/GOARCH 交叉编译）：
//
//	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dimg-gui .
package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

type xatoms struct {
	wmProtocols xproto.Atom
	wmDelete    xproto.Atom
	wmName      xproto.Atom
	netWmName   xproto.Atom
	utf8        xproto.Atom
	str         xproto.Atom
	clipboard   xproto.Atom
	atom        xproto.Atom
}

type progState struct {
	stageName  string
	frac       float64
	overall    float64
	log        string
	stages     []stageItem
	logs       []string
	readSpeed  float64
	writeSpeed float64
}

type browser struct {
	win      xproto.Window
	gc       xproto.Gcontext
	pix      xproto.Pixmap
	dir      string
	entries  []fileEntry
	scroll   int
	selected int
	pathE    entry
	nameE    entry
	errMsg   string
}

type App struct {
	conn  *xgb.Conn
	scr   *xproto.ScreenInfo
	atoms xatoms

	minKC  xproto.Keycode
	keymap []xproto.Keysym
	kcols  int

	winMain xproto.Window
	gcMain  xproto.Gcontext
	pixMain xproto.Pixmap
	winW    int
	winH    int

	disks         []diskInfo
	diskOptions   []string
	selectedDisk  int
	ddOpen        bool
	ddElasticOpen bool
	elasticSel    int // 0 不设置；>0 为可扩容候选分区序号（1-based，按容量从大到小）

	pathE      entry
	focusField int // 0 无 1 主窗口镜像路径 2 文件选择窗路径 3 文件选择窗文件名
	hint       string
	expand     bool // 恢复自动扩容选项
	advBackup  bool // 备份：高级选项开关（默认关闭）
	advRestore bool // 恢复：高级选项开关（默认关闭）
	tab        int  // 0 备份 1 恢复 2 修改

	editHeader       *imageHeader
	editPath         string
	editEntries      []entry
	editGrowEligible []bool
	editElasticIdx   int
	editFocusIdx     int
	editGrowOpen     int
	editScroll       int
	editErr          string

	notice       string
	noticeErr    bool
	infoOpen     bool
	infoFirstRow int
	flow         *opFlow

	browse *browser

	running    bool
	opCanceled bool
	prog       progState

	ui          chan func()
	evCh        chan evMsg
	dirtyMain   bool
	dirtyBrowse bool

	clipboard  string
	pasteWin   xproto.Window
	pasteField int
	clipProp   xproto.Atom
}

type evMsg struct {
	ev  xgb.Event
	err error
}

func le32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func intern(conn *xgb.Conn, name string) xproto.Atom {
	r, err := xproto.InternAtom(conn, false, uint16(len(name)), name).Reply()
	if err != nil || r == nil {
		return 0
	}
	return r.Atom
}

func main() {
	if err := initFonts(); err != nil {
		fmt.Fprintln(os.Stderr, "字体初始化失败:", err)
		os.Exit(1)
	}
	conn, err := xgb.NewConn()
	if err != nil {
		fmt.Fprintln(os.Stderr, "连接 X11 失败:", err)
		os.Exit(1)
	}
	setup := xproto.Setup(conn)
	a := &App{
		conn:           conn,
		scr:            setup.DefaultScreen(conn),
		selectedDisk:   -1,
		expand:         true,
		editElasticIdx: -1,
		editFocusIdx:   -1,
		editGrowOpen:   -1,
		ui:             make(chan func(), 512),
		evCh:           make(chan evMsg, 128),
		clipProp:       intern(conn, "_DIMG_PASTE"),
	}
	a.atoms.wmProtocols = intern(conn, "WM_PROTOCOLS")
	a.atoms.wmDelete = intern(conn, "WM_DELETE_WINDOW")
	a.atoms.wmName = intern(conn, "WM_NAME")
	a.atoms.netWmName = intern(conn, "_NET_WM_NAME")
	a.atoms.utf8 = intern(conn, "UTF8_STRING")
	a.atoms.str = intern(conn, "STRING")
	a.atoms.clipboard = intern(conn, "CLIPBOARD")
	a.atoms.atom = intern(conn, "ATOM")

	// 键盘映射
	a.minKC = setup.MinKeycode
	count := byte(setup.MaxKeycode - setup.MinKeycode + 1)
	if km, err := xproto.GetKeyboardMapping(conn, a.minKC, count).Reply(); err == nil && km != nil {
		a.kcols = int(km.KeysymsPerKeycode)
		a.keymap = km.Keysyms
	}

	a.winMain, a.gcMain, a.pixMain = a.newWindow(mainW, mainH, appTitle)
	a.winW, a.winH = mainW, mainH
	a.layoutMain()
	a.setMinSizeHints()
	a.focusField = 1
	go func() { _ = a.infoRows() }()
	xproto.MapWindowChecked(conn, a.winMain)

	if err := a.loadDisks(); err != nil {
		a.showErr("读取磁盘失败", err.Error())
	}
	a.updateHint()
	a.dirtyMain = true

	go func() {
		for {
			ev, err := conn.WaitForEvent()
			if err != nil {
				a.evCh <- evMsg{err: err}
				return
			}
			a.evCh <- evMsg{ev: ev}
		}
	}()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case m := <-a.evCh:
			if m.err != nil {
				return
			}
			if m.ev != nil && a.handleEvent(m.ev) {
				return
			}
		case fn := <-a.ui:
			fn()
		case <-ticker.C:
			if a.running && a.flow != nil && a.flow.phase == flowRunning {
				a.dirtyMain = true
			}
		}
		if a.dirtyMain && a.winMain != 0 {
			a.renderMain()
			a.dirtyMain = false
		}
		if a.dirtyBrowse && a.browse != nil {
			a.renderBrowse()
			a.dirtyBrowse = false
		}
	}
}

func (a *App) newWindow(w, h int, title string) (xproto.Window, xproto.Gcontext, xproto.Pixmap) {
	fatal := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
		os.Exit(1)
	}
	win, err := xproto.NewWindowId(a.conn)
	if err != nil {
		fatal("NewWindowId", err)
	}
	mask := uint32(xproto.EventMaskKeyPress | xproto.EventMaskButtonPress |
		xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion |
		xproto.EventMaskExposure | xproto.EventMaskStructureNotify |
		xproto.EventMaskFocusChange | xproto.EventMaskPropertyChange)
	wx := (int(a.scr.WidthInPixels) - w) / 2
	wy := (int(a.scr.HeightInPixels) - h) / 2
	if wx < 0 {
		wx = 0
	}
	if wy < 0 {
		wy = 0
	}
	if err := xproto.CreateWindowChecked(a.conn, byte(a.scr.RootDepth), win, a.scr.Root, int16(wx), int16(wy),
		uint16(w), uint16(h), 0, xproto.WindowClassInputOutput, a.scr.RootVisual,
		xproto.CwBackPixel|xproto.CwEventMask, []uint32{0x1e1f22, mask}).Check(); err != nil {
		fatal("CreateWindow", err)
	}
	a.setWindowIcon(win)
	tb := []byte(title)
	xproto.ChangeProperty(a.conn, xproto.PropModeReplace, win, a.atoms.netWmName, a.atoms.utf8, 8, uint32(len(tb)), tb)
	xproto.ChangeProperty(a.conn, xproto.PropModeReplace, win, a.atoms.wmName, a.atoms.str, 8, uint32(len(tb)), tb)
	// WM_DELETE_WINDOW
	xproto.ChangeProperty(a.conn, xproto.PropModeReplace, win, a.atoms.wmProtocols, a.atoms.atom, 32, 1, le32(uint32(a.atoms.wmDelete)))

	gc, err := xproto.NewGcontextId(a.conn)
	if err != nil {
		fatal("NewGcontextId", err)
	}
	if err := xproto.CreateGCChecked(a.conn, gc, xproto.Drawable(win), 0, nil).Check(); err != nil {
		fatal("CreateGC", err)
	}
	pix, err := xproto.NewPixmapId(a.conn)
	if err != nil {
		fatal("NewPixmapId", err)
	}
	if err := xproto.CreatePixmapChecked(a.conn, byte(a.scr.RootDepth), pix, xproto.Drawable(a.scr.Root),
		uint16(w), uint16(h)).Check(); err != nil {
		fatal("CreatePixmap", err)
	}
	return win, gc, pix
}

func (a *App) setMinSizeHints() {
	// ICCCM WM_NORMAL_HINTS: USPosition | PMinSize | PBaseSize
	wx := (int(a.scr.WidthInPixels) - mainW) / 2
	wy := (int(a.scr.HeightInPixels) - mainH) / 2
	if wx < 0 {
		wx = 0
	}
	if wy < 0 {
		wy = 0
	}
	vals := []uint32{0x1 | 0x10 | 0x100, uint32(wx), uint32(wy), uint32(mainW), uint32(mainH), minWinW, minWinH,
		0, 0, 0, 0, 0, 0, 0, 0, minWinW, minWinH, 0}
	buf := make([]byte, len(vals)*4)
	for i, v := range vals {
		binary.LittleEndian.PutUint32(buf[i*4:], v)
	}
	xproto.ChangeProperty(a.conn, xproto.PropModeReplace, a.winMain,
		intern(a.conn, "WM_NORMAL_HINTS"), intern(a.conn, "WM_SIZE_HINTS"), 32, uint32(len(vals)), buf)
}

func (a *App) recreateMainPixmap() {
	if a.pixMain != 0 {
		xproto.FreePixmap(a.conn, a.pixMain)
		a.pixMain = 0
	}
	pix, err := xproto.NewPixmapId(a.conn)
	if err != nil {
		return
	}
	if err := xproto.CreatePixmapChecked(a.conn, byte(a.scr.RootDepth), pix, xproto.Drawable(a.scr.Root),
		uint16(a.winW), uint16(a.winH)).Check(); err != nil {
		fmt.Fprintln(os.Stderr, "pixmap:", err)
		return
	}
	a.pixMain = pix
}

func (a *App) present(win xproto.Window, pix xproto.Pixmap, gc xproto.Gcontext, c *canvas) {
	data := make([]byte, c.w*c.h*4)
	pixSrc := c.img.Pix
	for i := 0; i < len(data); i += 4 {
		data[i] = pixSrc[i+2]
		data[i+1] = pixSrc[i+1]
		data[i+2] = pixSrc[i]
		data[i+3] = 0
	}
	// X11 单个请求上限约 256KB，整窗图像需按行拆成多条 PutImage
	rowBytes := c.w * 4
	rows := (200 * 1024) / rowBytes
	if rows < 1 {
		rows = 1
	}
	for y := 0; y < c.h; y += rows {
		h := rows
		if y+h > c.h {
			h = c.h - y
		}
		part := data[y*rowBytes : (y+h)*rowBytes]
		if err := xproto.PutImageChecked(a.conn, xproto.ImageFormatZPixmap, xproto.Drawable(pix), gc,
			uint16(c.w), uint16(h), 0, int16(y), 0, byte(a.scr.RootDepth), part).Check(); err != nil {
			fmt.Fprintln(os.Stderr, "putimage:", err)
		}
	}
	if err := xproto.CopyAreaChecked(a.conn, xproto.Drawable(pix), xproto.Drawable(win), gc,
		0, 0, 0, 0, uint16(c.w), uint16(c.h)).Check(); err != nil {
		fmt.Fprintln(os.Stderr, "copyarea:", err)
	}
}

func (a *App) keysym(kc xproto.Keycode, shift bool) xproto.Keysym {
	if a.kcols == 0 {
		return 0
	}
	idx := int(kc) - int(a.minKC)
	if idx < 0 {
		return 0
	}
	off := idx * a.kcols
	if off+a.kcols > len(a.keymap) {
		return 0
	}
	col := 0
	if shift && a.kcols > 1 {
		col = 1
	}
	return a.keymap[off+col]
}

func (a *App) handleEvent(ev xgb.Event) bool {
	switch e := ev.(type) {
	case xproto.ExposeEvent:
		if e.Window == a.winMain {
			a.dirtyMain = true
		} else if a.browse != nil && e.Window == a.browse.win {
			a.dirtyBrowse = true
		}
	case xproto.MapNotifyEvent:
		if e.Window == a.winMain || (a.browse != nil && e.Window == a.browse.win) {
			_ = xproto.SetInputFocusChecked(a.conn, 2, e.Window, xproto.TimeCurrentTime).Check()
		}
	case xproto.ConfigureNotifyEvent:
		if e.Window == a.winMain {
			nw, nh := int(e.Width), int(e.Height)
			if nw < minWinW {
				nw = minWinW
			}
			if nh < minWinH {
				nh = minWinH
			}
			if nw != a.winW || nh != a.winH {
				a.winW, a.winH = nw, nh
				a.layoutMain()
				a.recreateMainPixmap()
				a.dirtyMain = true
			}
		} else if a.browse != nil && e.Window == a.browse.win {
			a.dirtyBrowse = true
		}
	case xproto.ButtonPressEvent:
		a.handleButton(e)
	case xproto.KeyPressEvent:
		a.handleKey(e)
	case xproto.ClientMessageEvent:
		if e.Type == a.atoms.wmProtocols && len(e.Data.Data32) > 0 &&
			e.Data.Data32[0] == uint32(a.atoms.wmDelete) {
			if e.Window == a.winMain {
				if a.running {
					return false
				}
				return true
			}
			if a.browse != nil && e.Window == a.browse.win {
				a.closeBrowse()
			}
		}
	case xproto.SelectionNotifyEvent:
		a.handleSelectionNotify(e)
	case xproto.SelectionRequestEvent:
		a.handleSelectionRequest(e)
	}
	return false
}

func (a *App) handleButton(e xproto.ButtonPressEvent) {
	x, y := int(e.EventX), int(e.EventY)
	if e.Event == a.winMain {
		_ = xproto.SetInputFocusChecked(a.conn, 2, a.winMain, xproto.TimeCurrentTime)
		a.mainClick(x, y, e.Detail)
	} else if a.browse != nil && e.Event == a.browse.win {
		_ = xproto.SetInputFocusChecked(a.conn, 2, a.browse.win, xproto.TimeCurrentTime)
		a.browseClick(x, y, e.Detail)
	}
}

func (a *App) mainClick(x, y int, btn xproto.Button) {
	if a.flow != nil {
		a.flowClick(x, y, btn)
		return
	}
	if btn == 1 && a.infoBtnRect().hit(x, y) {
		a.infoOpen = !a.infoOpen
		a.ddOpen = false
		a.ddElasticOpen = false
		a.editGrowOpen = -1
		a.dirtyMain = true
		return
	}
	if a.infoOpen {
		if btn == 4 {
			a.infoScroll(-1)
			return
		}
		if btn == 5 {
			a.infoScroll(1)
			return
		}
		if btn == 1 {
			panel, closeR, _, _ := a.infoLayout(a.infoRows())
			if closeR.hit(x, y) || !panel.hit(x, y) {
				a.infoOpen = false
				a.dirtyMain = true
			}
		}
		return
	}
	if btn == 1 {
		switch {
		case rTabBackup.hit(x, y):
			a.switchTab(0)
			return
		case rTabRestore.hit(x, y):
			a.switchTab(1)
			return
		case rTabEdit.hit(x, y):
			a.switchTab(2)
			return
		}
	}
	if a.ddElasticOpen {
		opts := a.elasticOptions()
		listR, itemH := a.dropdownGeom(rElastic, len(opts))
		if rElastic.hit(x, y) {
			a.ddElasticOpen = false
			a.dirtyMain = true
			return
		}
		if x >= listR.x && x < listR.x+listR.w && y >= listR.y+2 && y < listR.y+listR.h {
			idx := (y - (listR.y + 2)) / itemH
			if idx >= 0 && idx < len(opts) && listR.y+2+idx*itemH+itemH <= listR.y+listR.h {
				a.elasticSel = idx
				a.ddElasticOpen = false
				a.dirtyMain = true
				return
			}
		}
		a.ddElasticOpen = false
		a.dirtyMain = true
		return
	}
	if a.ddOpen {
		listR, itemH := a.dropdownGeom(rSelect, len(a.diskOptions))
		if rSelect.hit(x, y) {
			a.ddOpen = false
			a.dirtyMain = true
			return
		}
		if x >= listR.x && x < listR.x+listR.w && y >= listR.y+2 && y < listR.y+listR.h {
			idx := (y - (listR.y + 2)) / itemH
			if idx >= 0 && idx < len(a.diskOptions) && listR.y+2+idx*itemH+itemH <= listR.y+listR.h {
				changed := a.selectedDisk != idx
				a.selectedDisk = idx
				if changed {
					a.elasticSel = 0
				}
				a.ddOpen = false
				a.ddElasticOpen = false
				a.updateHint()
				a.dirtyMain = true
				return
			}
		}
		a.ddOpen = false
		a.dirtyMain = true
		return
	}
	if btn == 4 || btn == 5 {
		if a.tab == 2 {
			a.editTabClick(x, y, btn)
		}
		return
	}
	if btn != 1 {
		return
	}
	switch a.tab {
	case 0:
		switch {
		case rRefresh.hit(x, y):
			if a.running {
				return
			}
			a.onRefresh()
		case rSelect.hit(x, y):
			if a.running {
				return
			}
			a.ddOpen = true
			a.ddElasticOpen = false
			a.dirtyMain = true
		case rAdvBackup.hit(x, y):
			if a.running || a.advBackup {
				return
			}
			a.advBackup = true
			a.elasticSel = 0
			a.ddElasticOpen = false
			a.ddOpen = false
			a.layoutMain()
			a.dirtyMain = true
		case rElastic.hit(x, y):
			if a.running || !a.advBackup {
				return
			}
			if _, ok := a.currentDisk(); !ok {
				a.showInfo("提示", "请先在下拉框中选择磁盘")
				return
			}
			a.ddElasticOpen = !a.ddElasticOpen
			a.ddOpen = false
			a.dirtyMain = true
		case rPath.hit(x, y):
			a.focusField = 1
			a.pathE.caretFromX(15, rPath.x+10, x)
			a.dirtyMain = true
		case rBrowse.hit(x, y):
			if a.running {
				return
			}
			a.openBrowse()
		case rBackup.hit(x, y):
			if a.running {
				return
			}
			a.onBackup()
		default:
			if a.focusField == 1 {
				a.focusField = 0
				a.dirtyMain = true
			}
		}
	case 1:
		switch {
		case rRefresh.hit(x, y):
			if a.running {
				return
			}
			a.onRefresh()
		case rSelect.hit(x, y):
			if a.running {
				return
			}
			a.ddOpen = true
			a.ddElasticOpen = false
			a.dirtyMain = true
		case rPath.hit(x, y):
			a.focusField = 1
			a.pathE.caretFromX(15, rPath.x+10, x)
			a.dirtyMain = true
		case rBrowse.hit(x, y):
			if a.running {
				return
			}
			a.openBrowse()
		case rAdvRestore.hit(x, y):
			if a.running || a.advRestore {
				return
			}
			a.advRestore = true
			a.layoutMain()
			a.dirtyMain = true
		case rExpand.hit(x, y):
			if a.running || !a.advRestore {
				return
			}
			a.expand = !a.expand
			a.dirtyMain = true
		case rRestore.hit(x, y):
			if a.running {
				return
			}
			a.onRestore()
		default:
			if a.focusField == 1 {
				a.focusField = 0
				a.dirtyMain = true
			}
		}
	case 2:
		if a.running {
			return
		}
		a.editTabClick(x, y, btn)
	}
}

func (a *App) handleKey(e xproto.KeyPressEvent) {
	shift := e.State&xproto.KeyButMaskShift != 0
	ctrl := e.State&xproto.KeyButMaskControl != 0
	ks := a.keysym(e.Detail, shift)
	if e.Event == a.winMain {
		if a.infoOpen {
			switch ks {
			case ksEscape, ksReturn, ksKPEnter:
				a.infoOpen = false
				a.dirtyMain = true
			case 0xff52, 0xff55: // Up / PageUp
				a.infoScroll(-1)
			case 0xff54, 0xff56: // Down / PageDown
				a.infoScroll(1)
			}
			return
		}
		if a.flow != nil {
			a.flowKey(ks)
			return
		}
		if a.tab == 2 && a.editFocusIdx >= 0 && a.editFocusIdx < len(a.editEntries) {
			a.editEntryKey(ks, ctrl, shift)
			return
		}
		if a.focusField != 1 {
			return
		}
		act := a.pathE.key(ks, ctrl, shift)
		a.mainEntryAction(act)
		return
	}
	if a.browse != nil && e.Event == a.browse.win {
		b := a.browse
		var target *entry
		field := 0
		switch a.focusField {
		case 2:
			target = &b.pathE
			field = 2
		case 3:
			target = &b.nameE
			field = 3
		default:
			return
		}
		act := target.key(ks, ctrl, shift)
		switch act {
		case "paste":
			a.requestPaste(b.win, field)
		case "copy":
			if s := target.selString(); s != "" {
				a.setClipboard(b.win, s)
			}
		case "cut":
			if s := target.selString(); s != "" {
				a.setClipboard(b.win, s)
				target.insert("")
				a.dirtyBrowse = true
			}
		case "submit":
			if field == 2 {
				a.browseNavigate(strings.TrimSpace(b.pathE.text))
			} else {
				a.browseConfirm()
			}
		case "tab":
			if field == 2 {
				a.focusField = 3
			} else {
				a.focusField = 2
			}
			a.dirtyBrowse = true
		case "esc":
			a.closeBrowse()
		default:
			a.dirtyBrowse = true
		}
	}
}

func (a *App) mainEntryAction(act string) {
	if act == "edit" || act == "paste" || act == "cut" {
		a.notice = ""
		a.noticeErr = false
		if a.tab == 2 {
			a.editErr = ""
		}
	}
	switch act {
	case "paste":
		a.requestPaste(a.winMain, 1)
	case "copy":
		if s := a.pathE.selString(); s != "" {
			a.setClipboard(a.winMain, s)
		}
	case "cut":
		if s := a.pathE.selString(); s != "" {
			a.setClipboard(a.winMain, s)
			a.pathE.insert("")
			a.updateHint()
			a.dirtyMain = true
		}
	case "submit":
		if a.tab == 2 {
			a.focusField = 0
			a.loadEditTab()
			return
		}
		a.updateHint()
		a.dirtyMain = true
	case "esc":
		a.focusField = 0
		a.dirtyMain = true
	case "edit":
		a.updateHint()
		a.dirtyMain = true
	case "move":
		a.dirtyMain = true
	}
}

// ---------- 剪贴板 ----------

func (a *App) requestPaste(win xproto.Window, field int) {
	a.pasteWin = win
	a.pasteField = field
	xproto.ConvertSelection(a.conn, win, a.atoms.clipboard, a.atoms.utf8, a.clipProp, xproto.TimeCurrentTime)
}

func (a *App) setClipboard(win xproto.Window, text string) {
	a.clipboard = text
	_ = xproto.SetSelectionOwnerChecked(a.conn, win, a.atoms.clipboard, xproto.TimeCurrentTime).Check()
}

func (a *App) handleSelectionNotify(e xproto.SelectionNotifyEvent) {
	if e.Property == 0 {
		return
	}
	r, err := xproto.GetProperty(a.conn, true, e.Requestor, e.Property, 0, 0, 1024*1024).Reply()
	if err != nil || r == nil || len(r.Value) == 0 {
		return
	}
	text := strings.TrimSpace(string(r.Value))
	if text == "" {
		return
	}
	switch a.pasteField {
	case 1:
		a.pathE.insert(text)
		a.focusField = 1
		a.updateHint()
		a.dirtyMain = true
	case 2:
		if a.browse != nil && e.Requestor == a.browse.win {
			a.browse.pathE.insert(text)
			a.dirtyBrowse = true
		}
	case 3:
		if a.browse != nil && e.Requestor == a.browse.win {
			a.browse.nameE.insert(text)
			a.dirtyBrowse = true
		}
	default:
		if a.tab == 2 && e.Requestor == a.winMain && a.pasteField >= 100 {
			idx := a.pasteField - 100
			if idx >= 0 && idx < len(a.editEntries) {
				a.editEntries[idx].insert(text)
				a.editFocusIdx = idx
				a.dirtyMain = true
			}
		}
	}
}

func (a *App) handleSelectionRequest(e xproto.SelectionRequestEvent) {
	if e.Selection != a.atoms.clipboard {
		return
	}
	prop := e.Property
	if prop == 0 {
		prop = e.Target
	}
	ok := false
	if e.Target == a.atoms.utf8 || e.Target == a.atoms.str {
		b := []byte(a.clipboard)
		xproto.ChangeProperty(a.conn, xproto.PropModeReplace, e.Requestor, prop, e.Target, 8, uint32(len(b)), b)
		ok = true
	}
	notifyProp := prop
	if !ok {
		notifyProp = 0
	}
	ev := xproto.SelectionNotifyEvent{
		Time:      e.Time,
		Requestor: e.Requestor,
		Selection: e.Selection,
		Target:    e.Target,
		Property:  notifyProp,
	}
	xproto.SendEvent(a.conn, false, e.Requestor, xproto.EventMaskNoEvent, string(ev.Bytes()))
}

// ---------- 磁盘/提示 ----------

func (a *App) loadDisks() error {
	disks, err := listDisks()
	if err != nil {
		return err
	}
	prevPath := ""
	if a.selectedDisk >= 0 && a.selectedDisk < len(a.disks) {
		prevPath = a.disks[a.selectedDisk].Path
	}
	a.disks = disks
	a.diskOptions = a.diskOptions[:0]
	for _, d := range disks {
		a.diskOptions = append(a.diskOptions, d.display())
	}
	a.selectedDisk = -1
	if prevPath != "" {
		for i, d := range disks {
			if d.Path == prevPath {
				a.selectedDisk = i
				break
			}
		}
	}
	a.ddOpen = false
	a.ddElasticOpen = false
	if a.selectedDisk < 0 || a.selectedDisk >= len(a.disks) {
		a.elasticSel = 0
	} else if n := len(a.elasticCandidates()) + 1; a.elasticSel < 0 || a.elasticSel >= n {
		a.elasticSel = 0
	}
	a.updateHint()
	return nil
}

// elasticCandidates 返回备份时可设为自动扩容分区的候选（文件系统支持扩容），按容量从大到小排序。
func (a *App) elasticCandidates() []partitionInfo {
	d, ok := a.currentDisk()
	if !ok {
		return nil
	}
	var out []partitionInfo
	for _, p := range d.Children {
		if guiExpandableFS(p.FSType) {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Size != out[j].Size {
			return out[i].Size > out[j].Size
		}
		return out[i].PartN < out[j].PartN
	})
	return out
}

func (a *App) selectedElasticPart() (partitionInfo, bool) {
	if a.elasticSel <= 0 {
		return partitionInfo{}, false
	}
	cands := a.elasticCandidates()
	idx := a.elasticSel - 1
	if idx < 0 || idx >= len(cands) {
		return partitionInfo{}, false
	}
	return cands[idx], true
}

func (a *App) elasticOptions() []string {
	opts := []string{"不设置"}
	for i, p := range a.elasticCandidates() {
		fs := p.FSType
		if fs == "" {
			fs = "未知"
		}
		label := fmt.Sprintf("%s  (%s, %s)", p.Path, fs, fmtSize(p.Size))
		if i == 0 {
			label += "（推荐）"
		}
		opts = append(opts, label)
	}
	return opts
}

func (a *App) onRefresh() {
	if err := a.loadDisks(); err != nil {
		a.showErr("读取磁盘失败", err.Error())
		return
	}
	a.dirtyMain = true
}

func (a *App) currentDisk() (diskInfo, bool) {
	if a.selectedDisk < 0 || a.selectedDisk >= len(a.disks) {
		return diskInfo{}, false
	}
	return a.disks[a.selectedDisk], true
}

func (a *App) updateHint() {
	if a.running {
		return
	}
	if a.tab == 2 {
		a.hint = ""
		return
	}
	d, hasDisk := a.currentDisk()
	p := strings.TrimSpace(a.pathE.text)
	if a.tab == 1 {
		switch {
		case !hasDisk && p == "":
			a.hint = "请选择目标磁盘，并填写或浏览选择镜像路径（.dimg）"
		case !hasDisk:
			a.hint = "请选择目标磁盘"
		case p == "":
			a.hint = "请填写或浏览选择镜像路径（.dimg）"
		default:
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				a.hint = fmt.Sprintf("恢复模式：用镜像 %s 恢复到 %s（%s）", filepath.Base(p), d.Path, fmtSize(d.Size))
			} else {
				a.hint = "镜像文件不存在或为目录: " + p
			}
		}
		return
	}
	switch {
	case !hasDisk && p == "":
		a.hint = "请选择源磁盘，并填写或浏览选择输出镜像路径（.dimg）"
	case !hasDisk:
		a.hint = "请选择源磁盘"
	case p == "":
		a.hint = "请填写或浏览选择输出镜像路径（.dimg）"
	default:
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			a.hint = fmt.Sprintf("备份模式：把 %s（%s）备份为 %s", d.Path, fmtSize(d.Size), filepath.Join(p, defaultImageName(d)))
		} else {
			a.hint = fmt.Sprintf("备份模式：把 %s（%s）备份到 %s", d.Path, fmtSize(d.Size), p)
		}
	}
}

// ---------- 提示弹窗 ----------

func (a *App) showInfo(title, msg string) {
	if title == "" || title == "提示" {
		a.notice = msg
	} else {
		a.notice = title + "：" + msg
	}
	a.noticeErr = false
	a.dirtyMain = true
}

func (a *App) showErr(title, msg string) {
	if title == "" {
		a.notice = msg
	} else {
		a.notice = title + "：" + msg
	}
	a.noticeErr = true
	a.dirtyMain = true
}

// ---------- 文件选择窗口 ----------

func (a *App) openBrowse() {
	if a.browse != nil {
		_ = xproto.SetInputFocusChecked(a.conn, 2, a.browse.win, xproto.TimeCurrentTime)
		a.dirtyBrowse = true
		return
	}
	start := strings.TrimSpace(a.pathE.text)
	dir := "/"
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
		if d, ok := a.currentDisk(); ok {
			fileName = defaultImageName(d)
		} else {
			fileName = "backup.dimg"
		}
	}
	win, gc, pix := a.newWindow(browseW, browseH, "选择镜像文件或保存位置")
	b := &browser{win: win, gc: gc, pix: pix, dir: dir}
	b.pathE.set(dir)
	b.nameE.set(fileName)
	a.browse = b
	a.focusField = 2
	a.goDir(dir)
	_ = xproto.MapWindowChecked(a.conn, win).Check()
	a.dirtyBrowse = true
}

func (a *App) closeBrowse() {
	b := a.browse
	if b == nil {
		return
	}
	a.browse = nil
	_ = xproto.DestroyWindowChecked(a.conn, b.win).Check()
	xproto.FreePixmap(a.conn, b.pix)
	xproto.FreeGC(a.conn, b.gc)
	if a.focusField == 2 || a.focusField == 3 {
		a.focusField = 1
	}
	a.dirtyMain = true
	a.dirtyBrowse = false
}

func (a *App) goDir(dir string) {
	b := a.browse
	if b == nil {
		return
	}
	if dir == "" {
		dir = "/"
	}
	entries, err := readDirEntries(dir)
	if err != nil {
		b.errMsg = "无法打开目录: " + dir
		a.dirtyBrowse = true
		return
	}
	b.dir = dir
	b.entries = entries
	b.scroll = 0
	b.selected = -1
	b.pathE.set(dir)
	b.errMsg = ""
	a.dirtyBrowse = true
}

func (a *App) browseNavigate(input string) {
	b := a.browse
	if b == nil {
		return
	}
	if input == "" {
		b.errMsg = "请输入路径"
		a.dirtyBrowse = true
		return
	}
	if fi, err := os.Stat(input); err == nil {
		if fi.IsDir() {
			a.goDir(input)
			return
		}
		a.goDir(filepath.Dir(input))
		if a.browse != nil {
			a.browse.nameE.set(filepath.Base(input))
		}
		a.dirtyBrowse = true
		return
	}
	parent := filepath.Dir(input)
	if pf, err := os.Stat(parent); err == nil && pf.IsDir() {
		if strings.HasSuffix(strings.ToLower(input), imgSuffix) {
			a.goDir(parent)
			if a.browse != nil {
				a.browse.nameE.set(filepath.Base(input))
			}
			a.dirtyBrowse = true
			return
		}
		b.errMsg = "该目录下不存在文件: " + input
		a.dirtyBrowse = true
		return
	}
	b.errMsg = "路径不存在: " + input
	a.dirtyBrowse = true
}

func (a *App) browseConfirm() {
	b := a.browse
	if b == nil {
		return
	}
	name := strings.TrimSpace(b.nameE.text)
	if name == "" {
		b.errMsg = "请填写镜像文件名，例如 sda.dimg"
		a.dirtyBrowse = true
		return
	}
	var full string
	if filepath.IsAbs(name) {
		full = filepath.Clean(name)
	} else {
		full = filepath.Join(b.dir, name)
	}
	if fi, err := os.Stat(full); err == nil && fi.IsDir() {
		b.errMsg = "这是目录，请填写镜像文件名"
		a.dirtyBrowse = true
		return
	}
	if pf, err := os.Stat(filepath.Dir(full)); err != nil || !pf.IsDir() {
		b.errMsg = "目录不存在: " + filepath.Dir(full)
		a.dirtyBrowse = true
		return
	}
	a.closeBrowse()
	a.pathE.set(full)
	a.focusField = 1
	if a.tab == 2 {
		a.loadEditTab()
		a.dirtyMain = true
		return
	}
	a.updateHint()
	a.dirtyMain = true
}

func (a *App) browseClick(x, y int, btn xproto.Button) {
	b := a.browse
	if b == nil {
		return
	}
	if btn == 4 || btn == 5 {
		list := browseListRect(b.errMsg)
		if list.hit(x, y) {
			if btn == 4 {
				b.scroll--
			} else {
				b.scroll++
			}
			if b.scroll < 0 {
				b.scroll = 0
			}
			a.dirtyBrowse = true
		}
		return
	}
	if btn != 1 {
		return
	}
	switch {
	case rBPath.hit(x, y):
		a.focusField = 2
		b.pathE.caretFromX(14, rBPath.x+10, x)
	case rBName.hit(x, y):
		a.focusField = 3
		b.nameE.caretFromX(14, rBName.x+10, x)
	case rBCancel.hit(x, y):
		a.closeBrowse()
		return
	case rBOK.hit(x, y):
		a.browseConfirm()
		return
	default:
		list := browseListRect(b.errMsg)
		if list.hit(x, y) {
			rowH := 32
			idx := b.scroll + (y-(list.y+4))/rowH
			if idx >= 0 && idx < len(b.entries) {
				e := b.entries[idx]
				if e.dir {
					a.goDir(e.path)
					return
				}
				b.selected = idx
				b.nameE.set(e.name)
				b.errMsg = ""
				a.focusField = 3
				a.dirtyBrowse = true
				return
			}
		}
	}
	a.dirtyBrowse = true
}

// ---------- 备份 / 恢复 ----------

func (a *App) onBackup() {
	if a.running {
		return
	}
	a.notice = ""
	a.noticeErr = false
	d, ok := a.currentDisk()
	if !ok {
		a.showInfo("提示", "请先在下拉框中选择磁盘")
		return
	}
	raw := strings.TrimSpace(a.pathE.text)
	if raw == "" {
		a.showInfo("提示", "请填写镜像路径，或点击“浏览...”选择保存位置")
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
		target = filepath.Join("/", target)
	}
	if ms := d.mountedList(); len(ms) > 0 {
		a.showErr("无法备份", fmt.Sprintf("磁盘 %s 有分区仍处于挂载状态:\n%s\n\n请先卸载后再备份", d.Path, strings.Join(ms, "\n")))
		return
	}
	exists := false
	if fi, err := os.Stat(target); err == nil {
		if fi.IsDir() {
			a.showErr("无法备份", "目标路径是目录: "+target)
			return
		}
		exists = true
	}
	if pf, err := os.Stat(filepath.Dir(target)); err != nil || !pf.IsDir() {
		a.showErr("无法备份", "目录不存在: "+filepath.Dir(target))
		return
	}
	a.pathE.set(target)
	a.updateHint()

	elasticN := 0
	elasticDesc := "不设置"
	if a.advBackup {
		if ep, ok := a.selectedElasticPart(); ok {
			elasticN = ep.PartN
			fs := ep.FSType
			if fs == "" {
				fs = "未知"
			}
			elasticDesc = fmt.Sprintf("%s (%s)", ep.Path, fs)
		}
	}
	lines := []string{
		fmt.Sprintf("源磁盘: %s（%s，%d 个分区）", d.Path, fmtSize(d.Size), len(d.Children)),
		fmt.Sprintf("输出镜像: %s", target),
	}
	if a.advBackup {
		lines = append(lines, fmt.Sprintf("自动扩容分区: %s", elasticDesc))
	}
	lines = append(lines, "")
	if exists {
		lines = append(lines, "目标镜像已存在，开始备份将覆盖它！")
	}
	lines = append(lines, "备份过程请勿断电或拔出磁盘。")
	a.flow = &opFlow{
		kind: "backup", phase: flowConfirm, title: "确认备份", lines: lines,
		okText: "开始备份", cancelText: "取消",
		onConfirm: func() {
			if exists {
				if err := os.Remove(target); err != nil {
					a.flow = nil
					a.showErr("无法覆盖已有文件", err.Error())
					return
				}
			}
			a.startOp("backup", d, target, nil, elasticN)
		},
	}
	a.focusField = 0
	a.dirtyMain = true
}

func (a *App) onRestore() {
	if a.running {
		return
	}
	a.notice = ""
	a.noticeErr = false
	d, ok := a.currentDisk()
	if !ok {
		a.showInfo("提示", "请先在下拉框中选择磁盘")
		return
	}
	raw := strings.TrimSpace(a.pathE.text)
	if raw == "" {
		a.showInfo("提示", "请填写镜像路径，或点击“浏览...”选择 .dimg 镜像文件")
		return
	}
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join("/", path)
	}
	if fi, err := os.Stat(path); err != nil || fi.IsDir() {
		a.showErr("无法恢复", "镜像文件不存在: "+path)
		return
	}
	h, err := readImageHeader(path)
	if err != nil {
		a.showErr("无法恢复", err.Error())
		return
	}
	if ms := d.mountedList(); len(ms) > 0 {
		a.showErr("无法恢复", fmt.Sprintf("目标磁盘 %s 有分区仍处于挂载状态:\n%s\n\n请先卸载后再恢复", d.Path, strings.Join(ms, "\n")))
		return
	}
	if d.Size < h.DiskBytes {
		a.showErr("无法恢复", fmt.Sprintf("目标盘容量不足：镜像需要 %s，目标盘只有 %s", fmtSize(h.DiskBytes), fmtSize(d.Size)))
		return
	}
	msg := fmt.Sprintf("镜像文件: %s\n镜像源盘: %s (%s，%d 个分区)\n目标磁盘: %s (%s)\n\n警告：恢复将清空目标磁盘上的全部数据，且无法撤销！",
		filepath.Base(path), h.SourceDisk, fmtSize(h.DiskBytes), len(h.Partitions), d.Path, fmtSize(d.Size))
	elasticPath := ""
	var growNames []string
	for _, p := range h.Partitions {
		if p.Elastic {
			elasticPath = p.Path
		}
		if p.GrowBytes > 0 {
			growNames = append(growNames, fmt.Sprintf("%s +%s", p.Path, fmtSize(p.GrowBytes)))
		}
	}
	autoExpand := a.advRestore && a.expand
	if !autoExpand {
		msg += "\n\n未启用自动扩容：将按镜像原始分区元数据恢复（忽略修改后的分区大小与自动扩容分区）。"
	} else {
		if len(growNames) > 0 {
			msg += "\n\n将应用镜像中调整的分区大小: " + strings.Join(growNames, "，")
		}
		if elasticPath != "" {
			if d.Size > h.DiskBytes {
				msg += fmt.Sprintf("\n\n自动扩容分区: %s，恢复后将自动扩展到目标盘剩余空间（必要时后续分区相应右移）。", elasticPath)
			} else {
				msg += fmt.Sprintf("\n\n自动扩容分区: %s，但目标盘没有多余空间，将跳过扩容。", elasticPath)
			}
		} else if len(growNames) == 0 {
			if d.Size > h.DiskBytes {
				msg += "\n\n已勾选自动扩容：恢复完成后将把最后一个分区及其文件系统扩展到目标盘剩余空间。"
			} else {
				msg += "\n\n已勾选自动扩容：但目标盘没有多余空间，将跳过扩容。"
			}
		}
	}
	a.flow = &opFlow{
		kind: "restore", phase: flowConfirm, title: "确认恢复", lines: strings.Split(msg, "\n"),
		okText: "开始恢复", cancelText: "取消", danger: true,
		onConfirm: func() {
			a.startOp("restore", d, path, h, 0)
		},
	}
	a.focusField = 0
	a.dirtyMain = true
}

func (a *App) post(fn func()) {
	a.ui <- fn
}

func cloneStages(src []stageItem) []stageItem {
	dst := make([]stageItem, len(src))
	copy(dst, src)
	return dst
}

func fsLabel(fs string) string {
	if fs == "" {
		return "raw"
	}
	return fs
}

func buildOpStages(kind string, d diskInfo, h *imageHeader) []stageItem {
	if kind == "backup" {
		stages := []stageItem{{name: "磁盘头部 1MiB", size: 1 << 20}}
		for _, p := range d.Children {
			stages = append(stages, stageItem{name: fmt.Sprintf("%s (%s)", p.Path, fsLabel(p.FSType)), size: p.Size})
		}
		return stages
	}
	stages := []stageItem{{name: "磁盘头部 / 分区表", size: 1 << 20}}
	for _, p := range h.Partitions {
		stages = append(stages, stageItem{name: fmt.Sprintf("%s (%s)", p.Path, fsLabel(p.FSType)), size: p.Size})
	}
	return stages
}

func (a *App) startOp(kind string, d diskInfo, path string, h *imageHeader, elasticN int) {
	cli, err := findCLI()
	if err != nil {
		a.flow = nil
		a.showErr("无法启动", err.Error())
		return
	}
	if a.browse != nil {
		a.closeBrowse()
	}
	var args []string
	title := "正在备份 " + d.Path
	expand := kind == "restore" && a.advRestore && a.expand
	if kind == "backup" {
		args = []string{"backup", d.Path, path}
		if elasticN > 0 {
			args = append(args, "--elastic", strconv.Itoa(elasticN))
		}
	} else {
		hasElastic := false
		hasHeaderGrow := false
		for _, p := range h.Partitions {
			if p.Elastic {
				hasElastic = true
			}
			if p.GrowBytes > 0 {
				hasHeaderGrow = true
			}
		}
		args = []string{"restore", path, d.Path}
		if !expand {
			args = append(args, "--no-expand")
		} else if !hasElastic && !hasHeaderGrow {
			args = append(args, "--expand")
		}
		title = "正在恢复镜像到 " + d.Path
	}
	cmd := exec.Command(cli, args...)
	pr, pw, err := os.Pipe()
	if err != nil {
		a.flow = nil
		a.showErr("无法启动", err.Error())
		return
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if kind == "restore" {
		cmd.Stdin = strings.NewReader(d.Path + "\n")
	}
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		a.flow = nil
		a.showErr("启动失败", err.Error())
		return
	}
	pw.Close()
	a.running = true
	a.opCanceled = false
	flowStart := time.Now()
	if a.flow == nil {
		a.flow = &opFlow{kind: kind}
	}
	a.flow.phase = flowRunning
	a.flow.title = title
	a.flow.start = flowStart
	a.flow.resultMsg = ""
	a.flow.outPath = ""
	if kind == "backup" {
		a.flow.outPath = path
	}
	a.flow.stopConfirm = false
	a.flow.onCancel = func() {
		a.opCanceled = true
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	initStages := buildOpStages(kind, d, h)
	if len(initStages) == 0 {
		initStages = []stageItem{{name: "准备中"}}
	}
	initStages[0].status = stageRunning
	initStages[0].start = flowStart
	a.prog = progState{stages: cloneStages(initStages), logs: nil, overall: 0}
	a.dirtyMain = true

	go func() {
		defer pr.Close()
		reader := bufio.NewReader(pr)
		stages := cloneStages(initStages)
		var logs []string
		cur := 0
		readSpeed, writeSpeed := 0.0, 0.0

		overall := func() float64 {
			if len(stages) == 0 {
				return 0
			}
			sum := 0.0
			for _, st := range stages {
				if st.status == stageDone || st.status == stageFail {
					sum += 1
				} else if st.status == stageRunning {
					sum += st.frac
				}
			}
			return sum / float64(len(stages)) * 100
		}
		postProgress := func() {
			stCopy := cloneStages(stages)
			lgCopy := append([]string(nil), logs...)
			ov := overall()
			rs, ws := readSpeed, writeSpeed
			name := ""
			frac := 0.0
			if cur >= 0 && cur < len(stages) {
				name = stages[cur].name
				frac = stages[cur].frac
			}
			a.post(func() {
				a.prog.stages = stCopy
				a.prog.logs = lgCopy
				a.prog.overall = ov
				a.prog.readSpeed = rs
				a.prog.writeSpeed = ws
				a.prog.stageName = name
				a.prog.frac = frac
				a.dirtyMain = true
			})
		}
		appendLog := func(s string) {
			logs = append(logs, s)
			if len(logs) > 3000 {
				logs = logs[len(logs)-3000:]
			}
		}
		finishRunning := func(status int) {
			now := time.Now()
			for i := range stages {
				if stages[i].status == stageRunning {
					stages[i].status = status
					if status == stageDone {
						stages[i].frac = 1
					}
					if !stages[i].start.IsZero() {
						stages[i].elapsed = now.Sub(stages[i].start)
					}
				}
			}
		}
		startStage := func(idx int) {
			if idx < 0 || idx >= len(stages) {
				return
			}
			finishRunning(stageDone)
			stages[idx].status = stageRunning
			stages[idx].start = time.Now()
			stages[idx].elapsed = 0
			stages[idx].frac = 0
			cur = idx
		}
		findStageByPath := func(path string) int {
			for i := range stages {
				if stages[i].name == path || strings.HasPrefix(stages[i].name, path+" ") {
					return i
				}
			}
			return -1
		}
		var line strings.Builder
		flush := func() {
			s := strings.TrimSpace(line.String())
			line.Reset()
			if s == "" {
				return
			}
			if i := strings.Index(s, "输入目标磁盘路径以确认:"); i >= 0 {
				s = strings.TrimSpace(s[i+len("输入目标磁盘路径以确认:"):])
				if s == "" {
					return
				}
			}
			if m := speedRe.FindStringSubmatch(s); m != nil {
				readSpeed = parseRateToken(m[1])
				writeSpeed = parseRateToken(m[2])
				postProgress()
				return
			}
			if m := pctRe.FindStringSubmatch(s); m != nil {
				if v, e := strconv.ParseFloat(m[1], 64); e == nil && cur >= 0 && cur < len(stages) {
					v /= 100
					if v > 1 {
						v = 1
					}
					stages[cur].frac = v
					postProgress()
				}
				return
			}
			if m := rawProgRe.FindStringSubmatch(s); m != nil {
				if v, e := strconv.ParseFloat(m[1], 64); e == nil && cur >= 0 && cur < len(stages) {
					v /= 100
					if v > 1 {
						v = 1
					}
					stages[cur].frac = v
					postProgress()
				}
				return
			}
			if kind == "backup" && strings.HasPrefix(s, "备份磁盘头部") {
				startStage(0)
				appendLog(s)
				postProgress()
				return
			}
			if kind == "backup" && strings.HasPrefix(s, "备份 /dev/") {
				fields := strings.Fields(strings.TrimPrefix(s, "备份 "))
				if len(fields) > 0 {
					if idx := findStageByPath(fields[0]); idx >= 0 {
						startStage(idx)
					}
				}
				appendLog(s)
				postProgress()
				return
			}
			if kind == "restore" && strings.HasPrefix(s, "恢复 /dev/") {
				fields := strings.Fields(strings.TrimPrefix(s, "恢复 "))
				if len(fields) > 0 {
					if idx := findStageByPath(fields[0]); idx >= 0 {
						startStage(idx)
					}
				}
				appendLog(s)
				postProgress()
				return
			}
			if kind == "restore" && strings.HasPrefix(s, "扩容文件系统") {
				finishRunning(stageDone)
				name := strings.TrimRight(strings.TrimSpace(s), ".…")
				stages = append(stages, stageItem{name: name, status: stageRunning, start: time.Now()})
				cur = len(stages) - 1
				appendLog(s)
				postProgress()
				return
			}
			appendLog(s)
			postProgress()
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
		elapsed := time.Since(flowStart).Round(time.Second)
		finalLogs := append([]string(nil), logs...)
		finalStages := cloneStages(stages)
		a.post(func() {
			a.running = false
			a.dirtyMain = true
			if err := a.loadDisks(); err != nil {
				// 忽略刷新失败
			}
			a.updateHint()
			f := a.flow
			if f == nil {
				f = &opFlow{kind: kind}
				a.flow = f
			}
			now := time.Now()
			sum := 0.0
			for i := range finalStages {
				st := &finalStages[i]
				if st.status == stageRunning {
					if a.opCanceled || werr != nil {
						st.status = stageFail
					} else {
						st.status = stageDone
						st.frac = 1
					}
				}
				if !st.start.IsZero() && (st.status == stageDone || st.status == stageFail) && st.elapsed == 0 {
					st.elapsed = now.Sub(st.start)
				}
				if st.status == stageDone || st.status == stageFail {
					sum += 1
				} else if st.status == stageRunning {
					sum += st.frac
				}
			}
			a.prog.stages = finalStages
			a.prog.logs = finalLogs
			if len(finalStages) > 0 {
				a.prog.overall = sum / float64(len(finalStages)) * 100
			}
			f.onCancel = nil
			f.okText = "确定"
			f.cancelText = ""
			f.stopConfirm = false
			if a.opCanceled {
				f.phase = flowDone
				f.title = "已停止"
				f.resultMsg = "操作已停止。"
				f.resultErr = false
				return
			}
			if werr != nil {
				msg := fmt.Sprintf("操作失败: %v", werr)
				if len(finalLogs) > 0 {
					tail := finalLogs
					if len(tail) > 8 {
						tail = tail[len(tail)-8:]
					}
					msg += "\n\n最近输出:\n" + strings.Join(tail, "\n")
				}
				f.phase = flowError
				f.title = "操作失败"
				f.resultMsg = msg
				f.resultErr = true
				return
			}
			f.phase = flowDone
			f.resultErr = false
			if kind == "backup" {
				f.title = "备份完成"
				f.resultMsg = fmt.Sprintf("镜像文件: %s\n用时: %s", path, elapsed)
			} else {
				f.title = "恢复完成"
				f.resultMsg = fmt.Sprintf("目标磁盘: %s\n用时: %s\n\n请检查目标盘启动与数据是否正常。", d.Path, elapsed)
			}
		})
	}()
}
