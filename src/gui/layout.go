package main

const (
	minWinW = 720
	minWinH = 560
)

// 动态布局坐标（随主窗口大小变化更新）
var (
	edPathY       int
	edInfoY       int
	edColHdrY     int
	edListTopY    int
	edListBottomY int
	edDividerY    int
	edErrorY      int
	edSaveY       int
	noticeY       int
)

func (a *App) layoutMain() {
	W, H := a.winW, a.winH
	if W < minWinW {
		W = minWinW
	}
	if H < minWinH {
		H = minWinH
	}
	a.winW, a.winH = W, H

	// 标签页
	rTabBackup = rect{20, 10, 112, 42}
	rTabRestore = rect{136, 10, 112, 42}
	rTabEdit = rect{252, 10, 176, 42}

	fieldX := 120
	rightPad := 32
	rowH := 38
	y1 := 100
	y2 := y1 + 54
	y3 := y2 + 54
	btnW := 94

	rRefresh = rect{W - rightPad - btnW, y1, btnW, rowH}
	rSelect = rect{fieldX, y1, rRefresh.x - 8 - fieldX, rowH}
	rBrowse = rect{W - rightPad - btnW, y2, btnW, rowH}
	rPath = rect{fieldX, y2, rBrowse.x - 8 - fieldX, rowH}
	rElastic = rect{fieldX, y3, W - rightPad - fieldX, rowH}
	rExpand = rect{fieldX, y3 + 3, W - rightPad - fieldX, 28}
	noticeY = y3 + 54

	bottomY := H - 12 - 20 - 42
	rBackup = rect{W - rightPad - 190, bottomY, 190, 42}
	rRestore = rect{W - rightPad - 190, bottomY, 190, 42}

	// 编辑镜像 Tab
	loadW, browseW := 88, 88
	rEditLoad = rect{W - rightPad - loadW, y1, loadW, rowH}
	rEditBrowse = rect{rEditLoad.x - 8 - browseW, y1, browseW, rowH}
	rEditPath = rect{fieldX, y1, rEditBrowse.x - 8 - fieldX, rowH}

	edPathY = y1
	edInfoY = y1 + rowH + 10
	edColHdrY = edInfoY + 24
	edListTopY = edColHdrY + 22
	dividerY := bottomY - 16
	edDividerY = dividerY
	edErrorY = dividerY - 22
	edListBottomY = edErrorY - 10
	edSaveY = bottomY
}
