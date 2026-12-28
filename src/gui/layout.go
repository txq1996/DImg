package main

const (
	minWinW = 600
	minWinH = 400
)

const actionBtnW = 170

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

	// 紧凑标签栏（下划线风格）
	rTabBackup = rect{24, 2, 86, 34}
	rTabRestore = rect{116, 2, 86, 34}
	rTabEdit = rect{208, 2, 92, 34}

	fieldX := 104
	rightPad := 20
	rowH := 34
	y1 := 54
	y2 := y1 + 42
	y3 := y2 + 42
	btnW := 84

	rRefresh = rect{W - rightPad - btnW, y1, btnW, rowH}
	rSelect = rect{fieldX, y1, rRefresh.x - 6 - fieldX, rowH}
	rBrowse = rect{W - rightPad - btnW, y2, btnW, rowH}
	rPath = rect{fieldX, y2, rBrowse.x - 6 - fieldX, rowH}
	rAdvBackup = rect{}
	rAdvRestore = rect{}
	noticeY = y3 + 38
	rElastic = rect{}
	rExpand = rect{}
	if !a.advBackup {
		rAdvBackup = rect{fieldX, y3 + 2, W - rightPad - fieldX, 26}
	} else {
		// 勾选高级选项后隐藏复选框本身，直接展示自动扩容设置
		rElastic = rect{fieldX, y3, W - rightPad - fieldX, rowH}
		if a.tab == 0 {
			noticeY = y3 + 42
		}
	}
	if !a.advRestore {
		rAdvRestore = rect{fieldX, y3 + 2, W - rightPad - fieldX, 26}
	} else {
		rExpand = rect{fieldX, y3 + 2, W - rightPad - fieldX, 26}
		if a.tab == 1 {
			noticeY = y3 + 42
		}
	}

	bottomY := H - 16 - 38
	rBackup = rect{W - rightPad - actionBtnW, bottomY, actionBtnW, 38}
	rRestore = rect{W - rightPad - actionBtnW, bottomY, actionBtnW, 38}

	// 修改镜像 Tab
	loadW, browseW := 74, 74
	rEditLoad = rect{W - rightPad - loadW, y1, loadW, rowH}
	rEditBrowse = rect{rEditLoad.x - 6 - browseW, y1, browseW, rowH}
	rEditPath = rect{fieldX, y1, rEditBrowse.x - 6 - fieldX, rowH}

	edPathY = y1
	edInfoY = y1 + rowH + 6
	edColHdrY = edInfoY + 19
	edListTopY = edColHdrY + 20
	dividerY := bottomY - 12
	edDividerY = dividerY
	edErrorY = dividerY - 19
	edListBottomY = dividerY - 8
	edSaveY = bottomY
}
