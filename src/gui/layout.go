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

	// 简洁标签栏（下划线风格）
	rTabBackup = rect{24, 6, 96, 38}
	rTabRestore = rect{126, 6, 96, 38}
	rTabEdit = rect{228, 6, 112, 38}

	fieldX := 112
	rightPad := 28
	rowH := 38
	y1 := 76
	y2 := y1 + 54
	y3 := y2 + 54
	btnW := 94

	rRefresh = rect{W - rightPad - btnW, y1, btnW, rowH}
	rSelect = rect{fieldX, y1, rRefresh.x - 8 - fieldX, rowH}
	rBrowse = rect{W - rightPad - btnW, y2, btnW, rowH}
	rPath = rect{fieldX, y2, rBrowse.x - 8 - fieldX, rowH}
	rAdvBackup = rect{fieldX, y3 + 3, W - rightPad - fieldX, 28}
	rAdvRestore = rect{fieldX, y3 + 3, W - rightPad - fieldX, 28}
	noticeY = y3 + 46
	rElastic = rect{}
	rExpand = rect{}
	if a.advBackup {
		y4 := y3 + 46
		rElastic = rect{fieldX, y4, W - rightPad - fieldX, rowH}
		if a.tab == 0 {
			noticeY = y4 + 50
		}
	}
	if a.advRestore {
		y4 := y3 + 46
		rExpand = rect{fieldX, y4 + 3, W - rightPad - fieldX, 28}
		if a.tab == 1 {
			noticeY = y4 + 50
		}
	}

	bottomY := H - 22 - 42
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
