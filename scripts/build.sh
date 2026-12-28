#!/bin/sh
# 构建 dimg（命令行）和/或 dimg-gui（纯 Go X11 图形界面）
# 用法: ./scripts/build.sh [cli|gui|all]
# 可选环境变量: GOOS=linux（默认） GOARCH=amd64（默认，也可设 arm64 / loong64）
# 说明:
#   - 两个程序均为 CGO_ENABLED=0 的静态二进制，无运行时库依赖，可任意交叉编译
#   - dimg-gui 仅依赖 X11 显示服务与系统 CJK 字体（Noto Sans CJK），
#     不需要 OpenGL / Mesa / GTK，详见 README.md
set -e

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
WHAT="${1:-cli}"
export CGO_ENABLED=0
export GOOS="${GOOS:-linux}"
export GOARCH="${GOARCH:-amd64}"

build_cli() {
    echo "==> build dimg ($GOOS/$GOARCH)"
    cd "$ROOT"
    go build -trimpath -ldflags="-s -w" -o "$ROOT/dimg" "$ROOT/dimg.go"
}

build_gui() {
    echo "==> build dimg-gui ($GOOS/$GOARCH)"
    cd "$ROOT/gui"
    go build -trimpath -ldflags="-s -w" -o "$ROOT/dimg-gui" .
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
