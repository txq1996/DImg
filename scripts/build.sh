#!/bin/sh
# 构建 dimg（静态 CLI）和/或 dimg-gui（Fyne 图形界面）
# 用法: ./scripts/build.sh [cli|gui|all]
# 说明:
#   - cli: 任意装有 Go 的环境即可（产物为静态二进制，无运行时依赖）
#   - gui: 需要 CGO 和 X11/GL 开发头文件，且系统 libc 需为 musl（Alpine），
#          否则产物在 Alpine 的 PE 环境里无法运行；详见 README.md
set -e

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
WHAT="${1:-cli}"
export CGO_ENABLED=0
export GOOS=linux
export GOARCH=amd64

build_cli() {
    echo "==> build dimg"
    cd "$ROOT"
    go build -trimpath -ldflags="-s -w" -o "$ROOT/dimg" "$ROOT/dimg.go"
}

build_gui() {
    echo "==> build dimg-gui"
    cd "$ROOT/gui"
    CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o "$ROOT/dimg-gui" .
}

case "$WHAT" in
    cli) build_cli ;;
    gui) build_gui ;;
    all) build_cli; build_gui ;;
    *)
        echo "用法: $0 [cli|gui|all]" >&2
        exit 2
        ;;
esac
echo "done."
