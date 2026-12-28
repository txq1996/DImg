# dimg — 磁盘镜像备份&恢复工具

轻量级整盘备份 / 恢复工具，面向 PE / Live 环境下的整盘克隆场景。

- `dimg`：单文件命令行程序
- `dimg-gui`：纯 Go + X11 图形界面（无 cgo、无 OpenGL/GTK，约 3.9MB）

两者均为 `CGO_ENABLED=0` 静态二进制，可在任意平台交叉编译（amd64 / arm64 / loong64）。

## 目录结构

```
.
├── src/
│   ├── dimg.go          # 命令行程序（无第三方依赖）
│   ├── go.mod
│   └── gui/             # X11 图形界面（xgb + x/image）
│       ├── main.go      # 事件循环、窗口、剪贴板、备份/恢复执行
│       ├── render.go    # 画布、字体、控件与弹窗绘制
│       ├── entries.go   # 文本输入 / 选区 / 光标
│       ├── data.go      # 磁盘 / 镜像 / 文件列表逻辑
│       ├── go.mod
│       └── go.sum
├── scripts/build.sh     # 构建脚本
├── .github/workflows/release.yml
├── LICENSE
└── README.md
```

## 构建

需要 Go 1.26+（`src/gui` 依赖）。

```sh
./scripts/build.sh all                       # 默认 linux/amd64
GOARCH=arm64 ./scripts/build.sh all          # 交叉编译 arm64
GOARCH=loong64 ./scripts/build.sh all        # 交叉编译 loong64
```

产物 `dimg`、`dimg-gui` 输出到仓库根目录。等价手动命令：

```sh
(cd src     && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o ../dimg .)
(cd src/gui && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o ../../dimg-gui .)
```

## 用法

```sh
dimg list                                  # 列出块设备
dimg info /dev/sda                         # 查看整盘元数据（lsblk + sfdisk）
dimg backup /dev/sda /mnt/disk/sda.dimg               # 备份整盘（源盘分区需全部未挂载）
dimg backup /dev/sda /mnt/disk/sda.dimg --elastic 2   # 备份并指定分区 2 为弹性分区
dimg verify /mnt/disk/sda.dimg                        # 校验结构与各段 SHA-256
dimg restore /mnt/disk/sda.dimg /dev/sdb              # 恢复到目标整盘（需二次确认）
dimg restore /mnt/disk/sda.dimg /dev/sdb --expand     # 扩容最后一个分区（无弹性分区时）
dimg restore /mnt/disk/sda.dimg /dev/sdb --no-expand  # 禁用自动扩容（忽略弹性分区标记）
```

- `backup` / `restore` 需要 root；目标镜像已存在时拒绝覆盖；失败自动清理 `.partial`
- 备份过程默认静默，`DIMG_VERBOSE=1` 可透传 partclone 原始输出（GUI 自动开启）
- 仅支持整盘备份/恢复，目标盘容量需 ≥ 镜像容量，不支持缩容

### 弹性分区与扩容

- 备份时用 `--elastic <分区号|分区路径>`（如 `--elastic 2` 或 `--elastic /dev/sda2`）指定一个**弹性分区**，记录在镜像头中
- 弹性分区可以是**任意主分区**（GPT 分区或 MBR 1–4 号主分区），文件系统需支持扩容（见下表）
- 恢复时若镜像带弹性分区，自动把该分区扩展到目标盘末尾剩余空间，无需额外参数；`--no-expand` 可禁用
- 未标记弹性分区的镜像可用 `--expand` 扩容最后一个分区
- 扩容方式：目标盘尾部多出的空间 Δ 全部分配给弹性分区；弹性分区之后的其它分区整体右移 Δ，大小与文件系统不变（数据仍从镜像按新位置写入），仅弹性分区做文件系统扩容
- 限制：仅支持 GPT / 不含扩展分区的 MBR；MBR 分区不得超过 2TiB；后续分区右移后，极少数按固定扇区号寻址的引导或启动配置（老式 bootloader、部分双系统 BCD 等）可能失效
- 支持的文件系统及所需工具：

  | 文件系统 | 方式 | 所需工具 |
  | --- | --- | --- |
  | ext2 / ext3 / ext4 | 离线 `e2fsck` + `resize2fs` | `e2fsck`、`resize2fs` |
  | ntfs | 离线 `ntfsresize` | `ntfsresize` |
  | xfs | 临时挂载后 `xfs_growfs` | `mount`、`umount`、`xfs_growfs` |
  | btrfs | 临时挂载后 `btrfs filesystem resize max` | `mount`、`umount`、`btrfs` |
  | swap | 按原 UUID `mkswap` 重建 | `mkswap` |

- 其余文件系统（vfat/exfat 等）不支持自动扩容，备份标记或恢复时会在写入前直接报错
- 缺少所需工具时同样在写入前报错；扩容失败时已恢复的分区数据不受影响，可手动扩容

## 镜像格式（DIMG v1，`.dimg`）

纯顺序追加结构，无全局索引：

```
DIMG0001(8B) | header JSON | __disk_head__ | 分区 payload ×N | DIMGEND1(8B) | footer JSON
```

- `header JSON`：4 字节小端长度 + JSON，含 `format`、`version`、`source_disk`、`disk_bytes`、`sector_size`、`partition_table`（`sfdisk --dump`）、`partitions[]`、`compression`、`note`
- 每个 payload：`u16` 名称长度 + 名称，随后是若干 `u32` 长度 + 数据块（≤1MiB 的 zstd 压缩流片段），以 `u32 = 0` 结束
  - `__disk_head__`：源盘最前 1MiB 原始字节
  - `part:<fstype>`：`partclone.<fs> -c` 仅备份已用块，经 `zstd -T0 -3` 压缩
  - `raw:<path>`：`dd | zstd` 整分区备份（swap 或不支持的文件系统）
- `footer JSON`：`complete` 与 `payloads[]`（`name`、`compressed_bytes`、`sha256`，按压缩后字节计算）
- 恢复时按分区编号还原分区表与内容；未用区域不写入也不清零；`restore` 仅校验结构，完整性校验用 `verify`

## 图形界面

下拉选择磁盘 → 输入 / 粘贴 / 浏览选择镜像路径 → 备份或恢复，带确认弹窗、进度条、已用时、日志与取消。主界面提供“弹性分区”下拉框（备份时写入镜像，可选任意主分区）以及“恢复时自动扩容到目标盘剩余空间”勾选项（默认开启；取消勾选等价于 `--no-expand`）。浏览窗口支持路径跳转、目录 / `.dimg` 列表、方向键与 Tab 操作。

运行时要求：X11 显示服务、CJK 字体（`Noto Sans CJK`），`dimg` 与 `dimg-gui` 放同一目录（或 `dimg` 在 `PATH` / `/mnt/disk`）。暂不支持中文输入法（IME），中文路径可通过粘贴或浏览选择。

## PE 环境部署

1. 将 `dimg`、`dimg-gui` 放入同一目录（如 `/mnt/disk/`）
2. 仅需 X11 桌面（Xorg / XFCE 等）与 CJK 字体，无需 OpenGL / Mesa / GTK
3. 写入介质为 NTFS/exFAT 时需系统带对应驱动（如 `ntfs-3g`）

## 限制

- 仅整盘备份/恢复；无单分区、增量或缩容恢复
- 扩容仅支持主分区（不支持 MBR 扩展/逻辑分区）；中间分区扩容会右移其后的分区
- swap 及缺少 partclone 的分区按 raw 备份（包含空闲区域）
- 不支持加密与远程传输；恢复后未用块可能残留旧数据
- GUI 仅支持 X11、固定窗口尺寸

## CI 发布

推送 `main` / `master` 或手动触发，使用 Go 工具链直接交叉编译 `amd64`、`arm64`、`loong64`，生成三个压缩包并覆盖唯一的 `latest` Release。

### 发布约定（重要）

> **禁止修改发布结构。** 下游项目依赖以下对外契约，任何改动都会导致其构建失败：
>
> - Release：有且只有一个 `latest` Release / tag
> - 资产：`dimg-linux-amd64.tar.gz`、`dimg-linux-arm64.tar.gz`、`dimg-linux-loongarch64.tar.gz`、`SHA256SUMS`
> - 包内结构：`.tar.gz`，根目录平铺 `dimg`、`dimg-gui`、`LICENSE`（不得增删、改名或加子目录）
>
> 在保持上述结构的前提下应尽量减小体积：编译用 `-trimpath -ldflags="-s -w"`，打包用 `gzip -9`。

## 许可

[MIT](LICENSE)
