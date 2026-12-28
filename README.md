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
│       ├── editor.go    # “修改镜像元数据” Tab（分区扩容 / 剩余空间）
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
dimg backup /dev/sda /mnt/disk/sda.dimg --elastic 2   # 备份并指定分区 2 为自动扩容分区
dimg verify /mnt/disk/sda.dimg                        # 校验结构与各段 SHA-256
dimg edit /mnt/disk/sda.dimg --grow 2=+20G --grow 3=+5G  # 修改镜像头：分区 2 扩 20G、分区 3 扩 5G
dimg edit /mnt/disk/sda.dimg --elastic 2              # 修改镜像头：更改自动扩容分区
dimg restore /mnt/disk/sda.dimg /dev/sdb              # 恢复到目标整盘（需二次确认）
dimg restore /mnt/disk/sda.dimg /dev/sdb --expand     # 未做任何修改的镜像：扩容最后一个分区
dimg restore /mnt/disk/sda.dimg /dev/sdb --no-expand  # 禁用自动扩容：按镜像原始分区元数据恢复
```

- `backup` / `restore` 需要 root；目标镜像已存在时拒绝覆盖；失败自动清理 `.partial`
- 备份/恢复不抑制外部工具输出：partclone、dd、zstd 等的日志实时打印；raw/dd 分区额外输出 `进度 <设备>: xx%` 百分比进度
- 仅支持整盘备份/恢复，目标盘容量需 ≥ 镜像容量，不支持缩容

### 自动扩容（弹性分区）与扩容

- 备份时用 `--elastic <分区号|分区路径>`（如 `--elastic 2` 或 `--elastic /dev/sda2`）指定一个**自动扩容分区**（即弹性分区），记录在镜像头中
- 自动扩容分区可以是**任意主分区**（GPT 分区或 MBR 1–4 号主分区），文件系统需支持扩容（见下表）
- 恢复时默认启用自动扩容：若镜像带自动扩容分区，自动把该分区扩展到目标盘末尾剩余空间，无需额外参数
- `--no-expand`（GUI 取消勾选“自动扩容”）会**完全按镜像原始分区元数据恢复**，忽略修改后的分区大小与自动扩容分区设置
- 未做任何修改的镜像可用 `--expand` 扩容最后一个分区
- 扩容方式：目标盘尾部多出的空间 Δ 全部分配给自动扩容分区；它之后的其它分区整体右移 Δ，大小与文件系统不变（数据仍从镜像按新位置写入），仅自动扩容分区做文件系统扩容
- 同一分区不能同时设置“自动扩容”和固定扩容大小：勾选自动扩容后，固定扩容大小不可设置（CLI 会报错；设置 `--elastic` 会自动清除该分区的 `--grow`）
- 限制：仅支持 GPT / 不含扩展分区的 MBR；MBR 分区不得超过 2TiB；后续分区右移后，极少数按固定扇区号寻址的引导或启动配置（老式 bootloader、部分双系统 BCD 等）可能失效
- 支持的文件系统及所需工具：

  | 文件系统 | 方式 | 所需工具 |
  | --- | --- | --- |
  | ext2 / ext3 / ext4 | 离线 `e2fsck` + `resize2fs` | `e2fsck`、`resize2fs` |
  | ntfs | 离线 `ntfsresize` | `ntfsresize` |
  | xfs | 临时挂载后 `xfs_growfs` | `mount`、`umount`、`xfs_growfs` |
  | btrfs | 临时挂载后 `btrfs filesystem resize max` | `mount`、`umount`、`btrfs` |
  | swap | 按原 UUID `mkswap` 重建（无需保留原内容；raw/dd 备份的 swap 同样支持扩容/自动扩容） | `mkswap` |

- 其余文件系统（vfat/exfat 等）不支持自动扩容，备份标记或恢复时会在写入前直接报错
- 缺少所需工具时同样在写入前报错；扩容失败时已恢复的分区数据不受影响，可手动扩容

### 修改镜像元数据（`dimg edit`）

镜像头预留 16KiB（JSON 尾部空格填充），后续可原地修改、无需触碰任何 payload 数据；镜像头带 `header_sha256` 校验。原始分区表、分区大小与数据永远保留在镜像头/镜像中：

- `--grow <分区号>=+<大小>`：调整指定分区的目标大小（相对备份时的原始大小），支持同时指定多个（重复参数或逗号分隔，如 `--grow 2=+20G,3=+5G`）；`+0` 取消该分区扩容
- `--elastic <分区号|分区路径|none>`：设置/更改/取消自动扩容分区；设置时自动清除该分区的固定扩容大小
- 限制：只支持**扩大**；仅支持 partclone 备份（`payload=part`）且文件系统可扩容的主分区；dd/raw 备份的分区不支持（**swap 例外**：swap 内容无需保留，按原 UUID 用 `mkswap` 重建即可扩容）；大小必须为 1MiB 整数倍
- 修改后布局规则：某分区扩容 Δ 后，其后所有分区在恢复时整体右移 Δ（分区大小、文件系统不变），仅扩容的分区做文件系统扩容
- 与固定扩容互斥：已设为自动扩容的分区不能再 `--grow` 正数大小（会报错）
- 恢复默认应用镜像头中的修改（固定扩容分区逐个扩容 + 自动扩容分区填满目标盘尾部）；`--no-expand` / 取消勾选“自动扩容”则完全按原始元数据恢复
- 编辑仅适用于新格式镜像（16KiB 预留头）；超出预留空间时会报错提示重新备份

## 镜像格式（DIMG v1，`.dimg`）

纯顺序追加结构，无全局索引：

```
DIMG0001(8B) | header JSON | __disk_head__ | 分区 payload ×N | DIMGEND1(8B) | footer JSON
```

- `header JSON`：4 字节小端长度 + JSON，长度固定预留 16KiB（尾部空格填充，便于原地编辑），含 `format`、`version`、`source_disk`、`disk_bytes`、`sector_size`、`partition_table`（`sfdisk --dump`）、`partitions[]`（含 `payload`/`elastic`/`grow_bytes` 等可选字段）、`compression`、`note`、`header_sha256`（镜像头校验）
- 每个 payload：`u16` 名称长度 + 名称，随后是若干 `u32` 长度 + 数据块（≤1MiB 的 zstd 压缩流片段），以 `u32 = 0` 结束
  - `__disk_head__`：源盘最前 1MiB 原始字节
  - `part:<fstype>`：`partclone.<fs> -c` 仅备份已用块，经 `zstd -T0 -3` 压缩
  - `raw:<path>`：`dd | zstd` 整分区备份（swap 或不支持的文件系统）
- `footer JSON`：`complete` 与 `payloads[]`（`name`、`compressed_bytes`、`sha256`，按压缩后字节计算）
- 恢复时按分区编号还原分区表与内容；未用区域不写入也不清零；`restore` 仅校验结构，完整性校验用 `verify`

## 图形界面

窗口标题为 **dimg磁盘工具**，紧凑下划线风格标签页：**备份 / 恢复 / 修改**；默认窗口居中显示，带自绘图标（显示在任务栏与标题栏），窗口大小改变时布局自适应。右上角有一个圆形信息图标，点击显示 GitHub 仓库地址、构建时间与提交、调用的命令行工具及版本、GPL-3.0 许可信息：

- **备份**：选择源磁盘、填写 / 粘贴 / 浏览选择输出镜像路径；默认只显示“高级选项”复选框，勾选后复选框隐藏、改为显示“自动扩容”下拉框；候选仅列出支持扩容的分区（vfat/exfat 等不显示），按容量从大到小排序并将最大的分区标注“（推荐）”，但默认仍为“不设置”，需要时手动选择
- **恢复**：选择目标磁盘、选择镜像路径；默认只显示“高级选项”，勾选后隐藏并显示“自动扩容”复选框。默认（未开启高级选项）等价于 `--no-expand`，**完全按镜像原始分区元数据恢复**；开启高级选项并勾选自动扩容后应用镜像中修改的分区大小/自动扩容分区（未做任何修改的镜像则扩容最后一个分区）
- **修改**：填写镜像路径并点击“加载”，列表展示分区 / 扩容大小；扩容大小既可直接输入（如 `+20G`，留空或 0 不扩），也可点右侧下拉选择：不扩容、剩余空间、+10G、+5G、+1G、+100M；选择“剩余空间”表示恢复时自动扩展到目标盘剩余空间（对应镜像头中的自动扩容/弹性分区，且与固定扩容大小互斥）；点击“保存”调用 `dimg edit`；原始数据不受影响

备份 / 恢复不使用弹窗：确认信息、进度、结果都在内容区原地显示；表单提示、校验错误与通知统一显示在**底部按钮区左侧**（修改页同样如此）。进度页显示总用时、总进度、**分离显示的实时读取速度与写入速度**、备份时的**实时镜像大小**，以及**每个分区/步骤的进度条、状态与用时**；不显示日志面板（CLI 仍完整输出外部工具日志，并通过 `IO 读取 X/s 写入 Y/s`、`进度` 百分比向界面提供读写速度与进度）。进行中为红色“停止”按钮，点击会弹出警告确认框（继续运行 / 停止），停止后显示“已停止”。浏览窗口支持路径跳转、目录 / `.dimg` 列表、方向键与 Tab 操作。

运行时要求：X11 显示服务、CJK 字体（`Noto Sans CJK`），`dimg` 与 `dimg-gui` 放同一目录（或 `dimg` 在 `PATH` / `/mnt/disk`）。暂不支持中文输入法（IME），中文路径可通过粘贴或浏览选择。

## PE 环境部署

1. 将 `dimg`、`dimg-gui` 放入同一目录（如 `/mnt/disk/`）
2. 仅需 X11 桌面（Xorg / XFCE 等）与 CJK 字体，无需 OpenGL / Mesa / GTK
3. 写入介质为 NTFS/exFAT 时需系统带对应驱动（如 `ntfs-3g`）

## 限制

- 仅整盘备份/恢复；无单分区、增量或缩容恢复
- 扩容/修改镜像分区大小仅支持主分区（不支持 MBR 扩展/逻辑分区）；中间分区扩容会右移其后的分区
- 镜像编辑仅支持扩大分区，且只支持 partclone 备份的可扩容文件系统；dd/raw 分区不支持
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

本项目使用 [GNU General Public License v3.0 (GPL-3.0)](LICENSE) 开源协议。
