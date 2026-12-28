package main

import (
	"encoding/binary"

	"github.com/jezek/xgb/xproto"
)

// buildIcon 生成 64x64 的软件图标（ARGB，蓝色圆角底 + 白色磁盘 + 蓝色箭头）。
func buildIcon() []uint32 {
	const n = 64
	px := make([]uint32, n*n)
	// 圆角蓝色底
	rad := 12
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx, dy := 0, 0
			if x < rad {
				dx = rad - x
			} else if x >= n-rad {
				dx = x - (n - rad - 1)
			}
			if y < rad {
				dy = rad - y
			} else if y >= n-rad {
				dy = y - (n - rad - 1)
			}
			if dx > 0 && dy > 0 && dx*dx+dy*dy > rad*rad {
				continue
			}
			if y < 32 {
				px[y*n+x] = 0xFF3B82F6
			} else {
				px[y*n+x] = 0xFF2563EB
			}
		}
	}
	// 白色磁盘圆柱
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			inBody := x >= 15 && x <= 49 && y >= 22 && y <= 42
			top := (x-32)*(x-32)*36+(y-22)*(y-22)*289 <= 289*36
			bot := (x-32)*(x-32)*36+(y-42)*(y-42)*289 <= 289*36
			if inBody || top || bot {
				px[y*n+x] = 0xFFF2F3F5
			}
		}
	}
	// 中间蓝色向下箭头（表示备份/写入）
	for y := 27; y <= 35; y++ {
		for x := 29; x <= 35; x++ {
			px[y*n+x] = 0xFF2563EB
		}
	}
	for i := 0; i <= 5; i++ {
		for x := 32 - i; x <= 32+i; x++ {
			yy := 36 + i
			if x >= 0 && x < n && yy >= 0 && yy < n {
				px[yy*n+x] = 0xFF2563EB
			}
		}
	}
	return px
}

// setWindowIcon 设置 _NET_WM_ICON / WM_CLASS，使任务栏与标题栏显示图标。
func (a *App) setWindowIcon(win xproto.Window) {
	icon := buildIcon()
	const w, h = 64, 64
	vals := make([]uint32, 2+len(icon))
	vals[0], vals[1] = w, h
	copy(vals[2:], icon)
	buf := make([]byte, len(vals)*4)
	for i, v := range vals {
		binary.LittleEndian.PutUint32(buf[i*4:], v)
	}
	iconAtom := intern(a.conn, "_NET_WM_ICON")
	cardAtom := intern(a.conn, "CARDINAL")
	xproto.ChangeProperty(a.conn, xproto.PropModeReplace, win, iconAtom, cardAtom, 32, uint32(len(vals)), buf)

	cls := []byte("dimg-gui\x00DimgGui\x00")
	xproto.ChangeProperty(a.conn, xproto.PropModeReplace, win, intern(a.conn, "WM_CLASS"),
		intern(a.conn, "STRING"), 8, uint32(len(cls)), cls)
}
