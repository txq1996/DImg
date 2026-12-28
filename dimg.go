// dimg: single-file Linux disk image utility.
// Build: CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dimg dimg.go
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	magic       = "DIMG0001"
	footerMagic = "DIMGEND1"
	chunkSize   = 1024 * 1024
)

// verbose 为 true 时透传 partclone 等子进程的原始输出（含横幅/进度），
// 默认只保留末尾用于报错诊断，避免刷屏。
var verbose = os.Getenv("DIMG_VERBOSE") != ""

// logTail 缓存子进程 stderr 的最后若干字节，供失败时附加到错误信息中。
type logTail struct {
	mu   sync.Mutex
	max  int
	buf  []byte
	echo bool
}

func (t *logTail) Write(p []byte) (int, error) {
	if t.echo {
		_, _ = os.Stderr.Write(p)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.max <= 0 {
		t.max = 4096
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *logTail) summary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := strings.ReplaceAll(string(t.buf), "\r", "\n")
	var keep []string
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "Elapsed:") || strings.HasPrefix(ln, "Total Time:") {
			continue
		}
		keep = append(keep, ln)
	}
	if len(keep) > 6 {
		keep = keep[len(keep)-6:]
	}
	return strings.Join(keep, " | ")
}

func errWithTail(prefix string, err error, tail *logTail) error {
	if s := tail.summary(); s != "" {
		return fmt.Errorf("%s: %v: %s", prefix, err, s)
	}
	return fmt.Errorf("%s: %v", prefix, err)
}

type Partition struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     uint64 `json:"size"`
	Start    uint64 `json:"start"`
	FSType   string `json:"fstype,omitempty"`
	PartType string `json:"parttype,omitempty"`
	PartUUID string `json:"partuuid,omitempty"`
	UUID     string `json:"uuid,omitempty"`
	Label    string `json:"label,omitempty"`
	PartN    int    `json:"partn,omitempty"`
}

type Header struct {
	Format       string      `json:"format"`
	Version      int         `json:"version"`
	SourceDisk   string      `json:"source_disk"`
	DiskBytes    uint64      `json:"disk_bytes"`
	SectorSize   uint64      `json:"sector_size"`
	PartitionMap string      `json:"partition_table"`
	Partitions   []Partition `json:"partitions"`
	Compression  string      `json:"compression"`
	Note         string      `json:"note"`
}

type PayloadInfo struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  uint64 `json:"compressed_bytes"`
}

type Footer struct {
	Complete bool          `json:"complete"`
	Payloads []PayloadInfo `json:"payloads"`
}

type lsblkOutput struct {
	Blockdevices []struct {
		Name     string   `json:"name"`
		Path     string   `json:"path"`
		Type     string   `json:"type"`
		Size     uint64   `json:"size"`
		Start    uint64   `json:"start"`
		Fstype   string   `json:"fstype"`
		Parttype string   `json:"parttype"`
		Partuuid string   `json:"partuuid"`
		UUID     string   `json:"uuid"`
		Label    string   `json:"label"`
		Partn    int      `json:"partn"`
		Pkname   string   `json:"pkname"`
		Mounts   []string `json:"mountpoints"`
		Children []struct {
			Name     string   `json:"name"`
			Path     string   `json:"path"`
			Type     string   `json:"type"`
			Size     uint64   `json:"size"`
			Start    uint64   `json:"start"`
			Fstype   string   `json:"fstype"`
			Parttype string   `json:"parttype"`
			Partuuid string   `json:"partuuid"`
			UUID     string   `json:"uuid"`
			Label    string   `json:"label"`
			Partn    int      `json:"partn"`
			Mounts   []string `json:"mountpoints"`
		} `json:"children"`
	} `json:"blockdevices"`
}

func runOutput(name string, args ...string) ([]byte, error) {
	c := exec.Command(name, args...)
	b, err := c.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(b)))
	}
	return b, nil
}

func requireTools(names ...string) error {
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			return fmt.Errorf("缺少外部工具: %s", n)
		}
	}
	return nil
}

func diskInfo(disk string) (*Header, error) {
	if !strings.HasPrefix(disk, "/dev/") {
		return nil, fmt.Errorf("磁盘路径必须是 /dev/ 下的设备")
	}
	b, err := runOutput("lsblk", "-J", "-b", "-o", "NAME,PATH,TYPE,SIZE,START,FSTYPE,PARTTYPE,PARTUUID,UUID,LABEL,PARTN,PKNAME,MOUNTPOINTS", disk)
	if err != nil {
		return nil, err
	}
	var data lsblkOutput
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, err
	}
	if len(data.Blockdevices) == 0 {
		return nil, fmt.Errorf("未找到磁盘: %s", disk)
	}
	d := data.Blockdevices[0]
	if d.Type != "disk" {
		return nil, fmt.Errorf("%s 不是整盘设备", disk)
	}
	pt, err := runOutput("sfdisk", "--dump", disk)
	if err != nil {
		return nil, err
	}
	h := &Header{
		Format: "DIMG", Version: 1, SourceDisk: d.Path,
		DiskBytes: d.Size, SectorSize: 512, PartitionMap: string(pt),
		Compression: "zstd", Note: "分区数据按文件系统使用 Partclone；不支持的文件系统使用 Raw。磁盘头部 1MiB 单独保存。",
	}
	sec, e := runOutput("blockdev", "--getss", disk)
	if e == nil {
		if n, e2 := strconv.ParseUint(strings.TrimSpace(string(sec)), 10, 64); e2 == nil && n > 0 {
			h.SectorSize = n
		}
	}
	for _, p := range d.Children {
		if p.Type != "part" {
			continue
		}
		h.Partitions = append(h.Partitions, Partition{
			Path: p.Path, Name: p.Name, Size: p.Size, Start: p.Start, FSType: strings.ToLower(p.Fstype),
			PartType: p.Parttype, PartUUID: p.Partuuid, UUID: p.UUID, Label: p.Label, PartN: p.Partn,
		})
		for _, m := range p.Mounts {
			if m != "" {
				return nil, fmt.Errorf("分区 %s 仍处于挂载状态 (%s)，请先卸载后再备份", p.Path, m)
			}
		}
	}
	return h, nil
}

func checkTargetDisk(disk string) error {
	if !strings.HasPrefix(disk, "/dev/") {
		return fmt.Errorf("目标必须是 /dev/ 下的整盘设备")
	}
	b, err := runOutput("lsblk", "-J", "-b", "-o", "NAME,PATH,TYPE,SIZE,START,FSTYPE,PARTTYPE,PARTUUID,UUID,LABEL,PARTN,PKNAME,MOUNTPOINTS", disk)
	if err != nil {
		return err
	}
	var data lsblkOutput
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	if len(data.Blockdevices) == 0 {
		return fmt.Errorf("未找到磁盘: %s", disk)
	}
	d := data.Blockdevices[0]
	if d.Type != "disk" {
		return fmt.Errorf("%s 不是整盘设备", disk)
	}
	for _, p := range d.Children {
		for _, m := range p.Mounts {
			if m != "" {
				return fmt.Errorf("目标分区 %s 仍处于挂载状态 (%s)，请先卸载后再恢复", p.Path, m)
			}
		}
	}
	return nil
}

func partcloneName(fs string) string {
	switch fs {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "ntfs", "exfat", "f2fs", "hfsplus", "jfs", "reiserfs", "ufs":
		return "partclone." + fs
	case "vfat", "fat":
		return "partclone.fat"
	default:
		return ""
	}
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > 16*1024*1024 {
		return fmt.Errorf("元数据过大")
	}
	if err := writeU32(w, uint32(len(b))); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func readJSON(r io.Reader, v any) error {
	var n uint32
	if err := readU32(r, &n); err != nil {
		return err
	}
	if n == 0 || n > 16*1024*1024 {
		return fmt.Errorf("无效元数据长度: %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeU32(w io.Writer, n uint32) error {
	var b [4]byte
	b[0] = byte(n)
	b[1] = byte(n >> 8)
	b[2] = byte(n >> 16)
	b[3] = byte(n >> 24)
	_, err := w.Write(b[:])
	return err
}
func readU32(r io.Reader, n *uint32) error {
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return err
	}
	*n = uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
	return nil
}
func writePayload(w io.Writer, name string, source string, raw bool) (PayloadInfo, error) {
	if len(name) > 65535 {
		return PayloadInfo{}, fmt.Errorf("payload 名称过长")
	}
	var out PayloadInfo
	out.Name = name
	var nbuf [2]byte
	nbuf[0], nbuf[1] = byte(len(name)), byte(len(name)>>8)
	if _, err := w.Write(nbuf[:]); err != nil {
		return out, err
	}
	if _, err := io.WriteString(w, name); err != nil {
		return out, err
	}

	var producer *exec.Cmd
	if raw {
		// 注意: 精简 PE 环境的 dd 可能是 BusyBox，不支持 status=progress，只支持 status=none/noxfer。
		producer = exec.Command("dd", "if="+source, "bs=4M", "status=none")
	} else {
		producer = exec.Command(partcloneName(strings.TrimPrefix(name, "part:")), "-c", "-s", source, "-o", "-")
	}
	plog := &logTail{max: 4096, echo: verbose}
	producer.Stderr = plog
	pr, err := producer.StdoutPipe()
	if err != nil {
		return out, err
	}
	zstd := exec.Command("zstd", "-T0", "-3", "-c")
	zstd.Stderr = os.Stderr
	zw, err := zstd.StdinPipe()
	if err != nil {
		return out, err
	}
	zr, err := zstd.StdoutPipe()
	if err != nil {
		return out, err
	}
	if err := producer.Start(); err != nil {
		return out, err
	}
	if err := zstd.Start(); err != nil {
		_ = producer.Process.Kill()
		return out, err
	}

	copyDone := make(chan error, 1)
	go func() {
		_, e := io.Copy(zw, pr)
		_ = zw.Close()
		copyDone <- e
	}()
	hash := sha256.New()
	buf := make([]byte, chunkSize)
	killAll := func() {
		_ = producer.Process.Kill()
		_ = zstd.Process.Kill()
	}
	for {
		n, e := zr.Read(buf)
		if n > 0 {
			if err := writeU32(w, uint32(n)); err != nil {
				killAll()
				return out, err
			}
			if _, err := w.Write(buf[:n]); err != nil {
				killAll()
				return out, err
			}
			_, _ = hash.Write(buf[:n])
			out.Bytes += uint64(n)
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			killAll()
			return out, e
		}
	}
	if err := writeU32(w, 0); err != nil {
		return out, err
	}
	if err := <-copyDone; err != nil {
		return out, err
	}
	if err := producer.Wait(); err != nil {
		return out, errWithTail("数据读取失败 "+source, err, plog)
	}
	if err := zstd.Wait(); err != nil {
		return out, fmt.Errorf("zstd 压缩失败: %w", err)
	}
	out.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return out, nil
}

func readPayloadHeader(r io.Reader) (string, error) {
	var b [2]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", err
	}
	n := int(b[0]) | int(b[1])<<8
	if n == 0 || n > 4096 {
		return "", fmt.Errorf("无效 payload 名称长度")
	}
	x := make([]byte, n)
	_, err := io.ReadFull(r, x)
	return string(x), err
}

func consumePayload(r io.Reader, sink io.Writer) (PayloadInfo, error) {
	var info PayloadInfo
	hash := sha256.New()
	buf := make([]byte, chunkSize)
	for {
		var n uint32
		if err := readU32(r, &n); err != nil {
			return info, err
		}
		if n == 0 {
			break
		}
		if n > chunkSize {
			return info, fmt.Errorf("无效数据块长度: %d", n)
		}
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return info, err
		}
		if _, err := sink.Write(buf[:n]); err != nil {
			return info, err
		}
		_, _ = hash.Write(buf[:n])
		info.Bytes += uint64(n)
	}
	info.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return info, nil
}

func backup(disk, image string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("备份操作需要 root 权限")
	}
	if err := requireTools("lsblk", "sfdisk", "blockdev", "dd", "zstd"); err != nil {
		return err
	}
	h, err := diskInfo(disk)
	if err != nil {
		return err
	}
	if len(h.Partitions) == 0 {
		return fmt.Errorf("没有发现可备份分区")
	}
	if _, err := os.Stat(image); err == nil {
		return fmt.Errorf("目标文件已存在: %s", image)
	}
	if err := os.MkdirAll(filepath.Dir(image), 0755); err != nil {
		return err
	}
	tmp := image + ".partial"
	if _, err := os.Stat(tmp); err == nil {
		return fmt.Errorf("临时文件已存在（可能是上次失败残留），请先删除: %s", tmp)
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(tmp)
			fmt.Fprintf(os.Stderr, "备份未完成，已清理临时文件: %s\n", tmp)
		}
	}()
	if _, err := io.WriteString(f, magic); err != nil {
		return err
	}
	if err := writeJSON(f, h); err != nil {
		return err
	}
	infos := make([]PayloadInfo, 0, len(h.Partitions)+1)
	fmt.Println("备份磁盘头部 1MiB...")
	head := exec.Command("dd", "if="+disk, "bs=1M", "count=1", "status=none")
	head.Stderr = os.Stderr
	// The disk header is raw-compressed as the first payload.
	infos = append(infos, PayloadInfo{Name: "__disk_head__"})
	if err := writeU16String(f, "__disk_head__"); err != nil {
		return err
	}
	z := exec.Command("zstd", "-T0", "-3", "-c")
	z.Stderr = os.Stderr
	hr, err := head.StdoutPipe()
	if err != nil {
		return err
	}
	zw, err := z.StdinPipe()
	if err != nil {
		return err
	}
	zr, err := z.StdoutPipe()
	if err != nil {
		return err
	}
	if err := head.Start(); err != nil {
		return err
	}
	if err := z.Start(); err != nil {
		_ = head.Process.Kill()
		return err
	}
	done := make(chan error, 1)
	go func() { _, e := io.Copy(zw, hr); _ = zw.Close(); done <- e }()
	hi := PayloadInfo{Name: "__disk_head__"}
	hash := sha256.New()
	buf := make([]byte, chunkSize)
	for {
		n, e := zr.Read(buf)
		if n > 0 {
			if err := writeU32(f, uint32(n)); err != nil {
				return err
			}
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			_, _ = hash.Write(buf[:n])
			hi.Bytes += uint64(n)
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
	}
	if err := writeU32(f, 0); err != nil {
		return err
	}
	if err := <-done; err != nil {
		return err
	}
	if err := head.Wait(); err != nil {
		return err
	}
	if err := z.Wait(); err != nil {
		return err
	}
	hi.SHA256 = hex.EncodeToString(hash.Sum(nil))
	infos[0] = hi

	for _, p := range h.Partitions {
		pc := partcloneName(p.FSType)
		raw := pc == ""
		if raw {
			fmt.Printf("备份 %s (%s, Raw)\n", p.Path, p.FSType)
		} else {
			if _, e := exec.LookPath(pc); e != nil {
				fmt.Printf("备份 %s (%s, Raw: 缺少 %s)\n", p.Path, p.FSType, pc)
				raw = true
			} else {
				fmt.Printf("备份 %s (%s, Partclone)\n", p.Path, p.FSType)
			}
		}
		name := "raw:" + p.Path
		if !raw {
			name = "part:" + p.FSType
		}
		pi, e := writePayload(f, name, p.Path, raw)
		if e != nil {
			return e
		}
		pi.Name = name
		infos = append(infos, pi)
	}
	if _, err := io.WriteString(f, footerMagic); err != nil {
		return err
	}
	if err := writeJSON(f, Footer{Complete: true, Payloads: infos}); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, image); err != nil {
		return err
	}
	ok = true
	fmt.Printf("备份完成: %s\n", image)
	return nil
}

func writeU16String(w io.Writer, s string) error {
	if len(s) > 65535 {
		return fmt.Errorf("字符串过长")
	}
	var b [2]byte
	b[0] = byte(len(s))
	b[1] = byte(len(s) >> 8)
	if _, e := w.Write(b[:]); e != nil {
		return e
	}
	_, e := io.WriteString(w, s)
	return e
}

func readHeader(f *os.File) (*Header, error) {
	m := make([]byte, len(magic))
	if _, err := io.ReadFull(f, m); err != nil {
		return nil, err
	}
	if string(m) != magic {
		return nil, fmt.Errorf("不是有效的 DIMG 镜像")
	}
	var h Header
	if err := readJSON(f, &h); err != nil {
		return nil, err
	}
	if h.Format != "DIMG" || h.Version != 1 {
		return nil, fmt.Errorf("不支持的镜像格式或版本")
	}
	return &h, nil
}

func verify(image string) error {
	f, err := os.Open(image)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := readHeader(f); err != nil {
		return err
	}
	br := bufio.NewReader(f)
	var infos []PayloadInfo
	for {
		peek, e := br.Peek(len(footerMagic))
		if e == nil && string(peek) == footerMagic {
			_, _ = br.Discard(len(footerMagic))
			var ft Footer
			if err := readJSON(br, &ft); err != nil {
				return err
			}
			if !ft.Complete {
				return fmt.Errorf("镜像未完成")
			}
			if len(ft.Payloads) != len(infos) {
				return fmt.Errorf("payload 数量不匹配")
			}
			for i := range infos {
				if infos[i].Name != ft.Payloads[i].Name || infos[i].SHA256 != ft.Payloads[i].SHA256 || infos[i].Bytes != ft.Payloads[i].Bytes {
					return fmt.Errorf("校验失败: %s", infos[i].Name)
				}
			}
			fmt.Printf("镜像校验通过，%d 个数据段\n", len(infos))
			return nil
		}
		name, err := readPayloadHeader(br)
		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return fmt.Errorf("镜像不完整（缺少结束标记）")
			}
			return err
		}
		pi, err := consumePayload(br, io.Discard)
		if err != nil {
			return err
		}
		pi.Name = name
		infos = append(infos, pi)
	}
}

func restore(image, target string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("恢复操作需要 root 权限")
	}
	if !strings.HasPrefix(target, "/dev/") {
		return fmt.Errorf("目标必须是 /dev/ 下的整盘设备")
	}
	if err := requireTools("lsblk", "sfdisk", "blockdev", "wipefs", "dd", "zstd"); err != nil {
		return err
	}
	f, err := os.Open(image)
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := readHeader(f)
	if err != nil {
		return err
	}
	// 校验目标盘：必须是整盘且其分区未挂载（避免覆盖正在使用的磁盘）。
	if err := checkTargetDisk(target); err != nil {
		return err
	}
	sizeOut, err := runOutput("blockdev", "--getsize64", target)
	if err != nil {
		return err
	}
	targetSize, err := strconv.ParseUint(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil {
		return err
	}
	if targetSize < h.DiskBytes {
		return fmt.Errorf("目标盘容量不足: 需要 %d，实际 %d 字节", h.DiskBytes, targetSize)
	}
	fmt.Printf("警告：即将覆盖目标磁盘 %s，容量 %d 字节\n", target, targetSize)
	fmt.Print("输入目标磁盘路径以确认: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != target {
		return fmt.Errorf("确认失败，已取消")
	}

	// Read first payload (disk boot area), decompress it directly to target.
	name, err := readPayloadHeader(f)
	if err != nil {
		return err
	}
	if name != "__disk_head__" {
		return fmt.Errorf("镜像缺少磁盘头部数据")
	}
	if err := restorePayload(f, target, true); err != nil {
		return fmt.Errorf("恢复磁盘头部失败: %w", err)
	}

	// Recreate the partition table after restoring the first MiB so GPT/MBR metadata is valid.
	dump := strings.ReplaceAll(h.PartitionMap, h.SourceDisk, target)
	if _, err := runInput("sfdisk", []string{"--force", target}, []byte(dump)); err != nil {
		return err
	}
	if err := exec.Command("partprobe", target).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "提示: partprobe 未成功: %v\n", err)
	}
	for _, p := range h.Partitions {
		name, err := readPayloadHeader(f)
		if err != nil {
			return err
		}
		expectedPart := "part:" + p.FSType
		expectedRaw := "raw:" + p.Path
		if name != expectedPart && name != expectedRaw {
			return fmt.Errorf("镜像分区顺序不匹配: 期望 %s 或 %s，实际 %s", expectedPart, expectedRaw, name)
		}
		if p.PartN <= 0 {
			return fmt.Errorf("分区 %s 缺少分区编号", p.Path)
		}
		// Resolve target partition path by partition number, preserving nvme/mmc naming.
		tp := target + strconv.Itoa(p.PartN)
		base := filepath.Base(target)
		if len(base) > 0 && base[len(base)-1] >= '0' && base[len(base)-1] <= '9' {
			tp = target + "p" + strconv.Itoa(p.PartN)
		}
		if err := waitDevice(tp, 10*time.Second); err != nil {
			return err
		}
		fmt.Printf("恢复 %s -> %s\n", p.Path, tp)
		if err := restorePayloadToPartition(f, name, tp); err != nil {
			return fmt.Errorf("恢复 %s 失败: %w", tp, err)
		}
	}
	// Footer integrity check
	m := make([]byte, len(footerMagic))
	if _, err := io.ReadFull(f, m); err != nil {
		return err
	}
	if string(m) != footerMagic {
		return fmt.Errorf("镜像缺少完成标记")
	}
	var ft Footer
	if err := readJSON(f, &ft); err != nil {
		return err
	}
	if !ft.Complete || len(ft.Payloads) != len(h.Partitions)+1 {
		return fmt.Errorf("镜像未完成或数据段数量不匹配")
	}
	if err := exec.Command("partprobe", target).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "提示: partprobe 未成功: %v\n", err)
	}
	_ = exec.Command("sync").Run()
	fmt.Println("恢复完成。请检查启动模式、EFI 启动项及目标机器硬件兼容性。")
	return nil
}

func runInput(name string, args []string, input []byte) ([]byte, error) {
	c := exec.Command(name, args...)
	c.Stdin = strings.NewReader(string(input))
	b, err := c.CombinedOutput()
	if err != nil {
		return b, fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(string(b)))
	}
	return b, nil
}

func waitDevice(path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待分区设备节点超时: %s", path)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func restorePayload(r io.Reader, target string, head bool) error {
	z := exec.Command("zstd", "-d", "-c")
	z.Stderr = os.Stderr
	zIn, err := z.StdinPipe()
	if err != nil {
		return err
	}
	zOut, err := z.StdoutPipe()
	if err != nil {
		return err
	}
	dd := exec.Command("dd", "of="+target, "bs=1M", "conv=notrunc", "status=none")
	dd.Stdin = zOut
	dd.Stderr = os.Stderr
	if err := dd.Start(); err != nil {
		return err
	}
	if err := z.Start(); err != nil {
		_ = dd.Process.Kill()
		return err
	}
	_, err = consumePayload(r, zIn)
	_ = zIn.Close()
	if err != nil {
		_ = z.Process.Kill()
		_ = dd.Process.Kill()
		return err
	}
	if err := z.Wait(); err != nil {
		_ = dd.Process.Kill()
		return err
	}
	return dd.Wait()
}

func restorePayloadToPartition(r io.Reader, name, target string) error {
	z := exec.Command("zstd", "-d", "-c")
	z.Stderr = os.Stderr
	zIn, err := z.StdinPipe()
	if err != nil {
		return err
	}
	zOut, err := z.StdoutPipe()
	if err != nil {
		return err
	}
	var consumer *exec.Cmd
	if strings.HasPrefix(name, "part:") {
		// 目标分区设备节点已存在，partclone.restore 必须用 -O 覆盖写（-o 会报 already exists）。
		consumer = exec.Command("partclone.restore", "-s", "-", "-O", target)
	} else {
		consumer = exec.Command("dd", "of="+target, "bs=4M", "status=none")
	}
	cIn, err := consumer.StdinPipe()
	if err != nil {
		return err
	}
	clog := &logTail{max: 4096, echo: verbose}
	consumer.Stderr = clog
	if err := consumer.Start(); err != nil {
		return err
	}
	if err := z.Start(); err != nil {
		_ = consumer.Process.Kill()
		return err
	}
	copyDone := make(chan error, 1)
	go func() { _, e := io.Copy(cIn, zOut); _ = cIn.Close(); copyDone <- e }()
	_, err = consumePayload(r, zIn)
	_ = zIn.Close()
	if err != nil {
		_ = z.Process.Kill()
		_ = consumer.Process.Kill()
		return err
	}
	if err := z.Wait(); err != nil {
		_ = consumer.Process.Kill()
		return err
	}
	if err := <-copyDone; err != nil {
		_ = consumer.Process.Kill()
		return err
	}
	if err := consumer.Wait(); err != nil {
		return errWithTail("恢复写入失败 "+target, err, clog)
	}
	return nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "list":
		err = requireTools("lsblk")
		if err == nil {
			var b []byte
			b, err = runOutput("lsblk", "-o", "NAME,PATH,SIZE,TYPE,FSTYPE,LABEL,MOUNTPOINTS")
			if err == nil {
				fmt.Print(string(b))
			}
		}
	case "info":
		if len(os.Args) != 3 {
			usage()
			os.Exit(2)
		}
		var h *Header
		h, err = diskInfo(os.Args[2])
		if err == nil {
			b, _ := json.MarshalIndent(h, "", "  ")
			fmt.Println(string(b))
		}
	case "backup":
		if len(os.Args) != 4 {
			usage()
			os.Exit(2)
		}
		err = backup(os.Args[2], os.Args[3])
	case "restore":
		if len(os.Args) != 4 {
			usage()
			os.Exit(2)
		}
		err = restore(os.Args[2], os.Args[3])
	case "verify":
		if len(os.Args) != 3 {
			usage()
			os.Exit(2)
		}
		err = verify(os.Args[2])
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Println(`磁盘镜像备份&恢复工具 (dimg) v0.2
用法:
  dimg list
  dimg info <整盘设备>
  dimg backup <源整盘> <输出.dimg>
  dimg restore <输入.dimg> <目标整盘>
  dimg verify <输入.dimg>

注意:
  backup/restore 需要 root 权限。restore 会清空并覆盖目标磁盘。
  备份源盘分区必须未挂载。目标镜像应写入外部磁盘或网络挂载目录。
  当前版本要求目标盘容量不小于源盘，暂不支持缩容恢复。`)
}
