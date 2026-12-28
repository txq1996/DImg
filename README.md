# dimg — 磁盘镜像备份&恢复工具

轻量级整盘备份 / 恢复工具：`dimg` 为单文件命令行程序，`dimg-gui` 为对应的小型图形界面（Fyne），面向 PE / Live 环境下的整盘克隆场景。

- 整盘镜像格式 **DIMG v1**：磁盘头（前 1MiB）+ 各分区按序追加，zstd 压缩，分段 SHA-256 校验
- 文件系统分区使用 `partclone` 只备份已用块（swap 或缺少 partclone 工具时回退为 raw）
- 备份 / 恢复全程顺序 IO，无临时文件；镜像先写 `.partial` 再原子改名
- 界面：下拉选择磁盘 → 填写/浏览/粘贴镜像路径 → 备份或恢复，带确认、进度、取消与结果提示

## 目录结构

```
.
├── dimg.go              # 命令行程序（单文件，无第三方依赖）
├── go.mod
├── gui/
│   ├── main.go          # Fyne 图形界面
│   ├── go.mod
│   └── go.sum
├── scripts/
│   └── build.sh         # 构建脚本
├── LICENSE              # MIT
└── README.md
```

## 镜像格式（DIMG v1，扩展名 `.dimg`）

文件为纯顺序追加结构，无全局索引：

```
┌──────────────┬─────────────────────┬───────────────────┬───────────────────────┬──────────────┬────────────────┐
│ DIMG0001(8B) │ header JSON (u32+..)│ payload: 磁盘头   │ payload: 各分区 ×N    │ DIMGEND1(8B) │ footer JSON    │
└──────────────┴─────────────────────┴───────────────────┴───────────────────────┴──────────────┴────────────────┘
```

- `header JSON`：`magic` 之后是 4 字节小端长度 + JSON，字段：
  `format`（固定 `"DIMG"`）、`version`（1）、`source_disk`、`disk_bytes`、`sector_size`、
  `partition_table`（`sfdisk --dump` 原文）、`partitions[]`（path/name/size/start/fstype/parttype/partuuid/uuid/label/partn）、`compression`、`note`
- 每个 **payload**：
  - 名称：`u16` 小端长度 + 字符串（`__disk_head__`、`part:<fstype>` 或 `raw:<分区路径>`）
  - 数据块序列：`u32` 小端块长 + 块数据（≤1MiB 的 zstd 压缩流片段），末尾 `u32 = 0` 结束
  - 块只是压缩流的 1MiB 读缓冲切片，不对应 zstd 帧边界
- 首个 payload `__disk_head__`：源盘最前 1MiB 原始字节单独压缩
- 分区 payload：
  - `part:<fstype>`：`partclone.<fs> -c -s <分区> -o -` 输出经 `zstd -T0 -3` 压缩
  - `raw:<path>`：`dd if=<分区> bs=4M | zstd -T0 -3`（swap 或不支持的文件系统）
- `footer JSON`：`complete` 与 `payloads[]`（每段的 `name`、`compressed_bytes`、`sha256`，哈希按**压缩后字节**计算）
- 恢复要求目标盘容量 ≥ 镜像 `disk_bytes`，按分区编号还原分区表与内容；`partclone.restore` 只写已用块，未用区域不会被清零

## 构建

### 命令行（任意 Go 环境）

```sh
./scripts/build.sh cli
# 等价于:
# CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dimg dimg.go
```

### 图形界面（需要 musl 环境 + X11/GL 开发库）

`dimg-gui` 使用 Fyne（cgo + OpenGL）。PE 系统通常是 Alpine/musl，因此需在同为 musl 的环境里编译，并安装开发头文件：

```sh
# Alpine 3.24 示例
apk add go gcc musl-dev pkgconf \
  libx11-dev libxcursor-dev libxrandr-dev libxinerama-dev libxi-dev libxxf86vm-dev \
  mesa-dev wayland-dev wayland-protocols libxkbcommon-dev

./scripts/build.sh gui
```

产物为 `dimg-gui`（约 24MB），与 `dimg` 放在同一目录即可（界面会优先找同目录的 `dimg`，其次查 `PATH`）。

## 命令行用法

```sh
dimg list                                  # 列出块设备
dimg info /dev/sda                         # 查看整盘元数据（lsblk + sfdisk 结果）
dimg backup /dev/sda /mnt/disk/sda.dimg    # 备份整盘（源盘分区需全部未挂载）
dimg verify /mnt/disk/sda.dimg             # 校验镜像结构与各段 SHA-256
dimg restore /mnt/disk/sda.dimg /dev/sdb   # 恢复到目标整盘（需二次输入目标路径确认）
```

- `backup` / `restore` 需要 root
- 目标镜像已存在时拒绝覆盖；失败自动清理 `.partial`
- 备份时 partclone 的输出默认被静默（仅失败时把尾部输出附在错误里）；设置环境变量 `DIMG_VERBOSE=1`（或直接使用 GUI 时自动设置）可透传原始进度输出
- 目标盘容量小于镜像时不支持恢复（暂不支持缩容）

## 图形界面

1. **选择磁盘**：下拉框列出整盘（型号、容量、分区数、挂载状态）；右侧“刷新”
2. **镜像路径**：可直接输入或粘贴路径，或点“浏览...”
   - “浏览...”打开独立窗口（默认 `/`）：顶部一行为 `路径 | 文件名 | 取消 | 确定`，下方为目录/`.dimg` 文件列表；路径框回车跳转，`↑ 上级目录` 返回上级
3. 底部提示当前模式（备份/恢复），点击“备份到镜像”或“从镜像恢复”：
   - 确认弹窗显示源盘/目标盘信息；恢复有清空数据警告并预检容量
   - 执行中显示当前阶段、总进度条、已用时、最近日志，可“取消”
   - 完成后提示结果与用时，同时刷新磁盘列表

## 在 PE 环境部署（LinuxPE / Alpine 等）

1. 将编译好的 `dimg`、`dimg-gui` 放入同一目录（如 `/mnt/disk/` 或镜像内 `/usr/local/bin/`）
2. 若需要图形界面，系统需具备 OpenGL / GLX 运行时（部分精简 PE 会裁掉）：
   - 包：`mesa`、`mesa-gl`、`mesa-egl`、`mesa-gles`、`mesa-dri-gallium`、`llvm22-libs`、`xorg-server`（含 `libglx.so`）
   - 检查文件：`/usr/lib/libGL.so.1`、`/usr/lib/libEGL.so.1`、`/usr/lib/libgallium-*.so`、`/usr/lib/libLLVM.so.*`、`/usr/lib/xorg/modules/extensions/libglx.so`
   - 若这些包在 apk 数据库里是“已安装但文件被裁掉”，运行 `apk fix <包名>` 重新安装并重启 Xorg（`killall Xorg`）后 GLX 才会生效；中文字体来自系统 `Noto Sans CJK`（fontconfig）
3. 写入介质若为 NTFS/exFAT 等，需系统带对应驱动（如 `ntfs-3g`）

## 限制与注意事项

- 仅支持整盘备份/恢复，不支持单分区或缩容恢复；无增量/差异备份
- swap 及缺少 partclone 工具的分区按 raw 备份（会包含空闲区域）
- 恢复后未使用的块不写入也不清零（可能残留旧数据）
- 恢复时仅校验镜像结构、结束标记与段数量，不做逐段哈希比对（完整性校验请用 `dimg verify`）
- 不支持加密、远程传输；镜像需保存在外部磁盘或网络挂载目录

## CI 发布

推送到 `main`（或手动触发 Actions）会自动：

1. 在 Alpine 3.24 各架构 rootfs 中构建 `dimg` 与 `dimg-gui`（arm64 / loongarch64 通过 `qemu-user-static` 运行）
2. 生成三个压缩包：`dimg-linux-amd64.tar.gz`、`dimg-linux-arm64.tar.gz`、`dimg-linux-loongarch64.tar.gz`（包内为 `dimg`、`dimg-gui`、`LICENSE`）以及 `SHA256SUMS`
3. 覆盖唯一的 `latest` Release（旧 Release 与 `latest` tag 会先被删除）

### 发布约定（重要）

> **禁止修改发布结构。** 其他项目依赖本项目的自动化 CI 构建结果，以下内容属于对外契约，任何改动都会导致下游构建失败：
>
> - Release：有且只有一个 `latest` Release / tag
> - 资产文件名：`dimg-linux-amd64.tar.gz`、`dimg-linux-arm64.tar.gz`、`dimg-linux-loongarch64.tar.gz`、`SHA256SUMS`
> - 压缩包格式与包内结构：`.tar.gz`；包根目录平铺 `dimg`、`dimg-gui`、`LICENSE`（不得增删文件、改名或加子目录）
>
> 如确实需要不兼容调整，应新增并行产物或另行沟通，不要直接修改上述结构。
>
> 在保持上述结构与功能的前提下，**需要尽可能减小发布文件体积**：编译使用 `-trimpath -ldflags="-s -w"`，打包使用 `gzip -9`，不向包内添加调试符号、缓存或无关文件。

## 许可

[MIT](LICENSE)
