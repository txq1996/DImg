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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	magic       = "DIMG0001"
	footerMagic = "DIMGEND1"
	chunkSize   = 1024 * 1024
)

// progressReader 在读取数据流时周期性输出百分比进度（用于 raw/dd 备份与恢复）。
type progressReader struct {
	r     io.Reader
	total uint64
	done  uint64
	label string
	last  time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += uint64(n)
		now := time.Now()
		if p.total > 0 && (now.Sub(p.last) >= 200*time.Millisecond || p.done >= p.total) {
			pct := float64(p.done) / float64(p.total) * 100
			if pct > 99.9 && p.done < p.total {
				pct = 99.9
			}
			if pct > 100 {
				pct = 100
			}
			fmt.Fprintf(os.Stderr, "进度 %s: %.1f%%\n", p.label, pct)
			p.last = now
		}
	}
	return n, err
}

var ioReadBytes, ioWriteBytes uint64

type countingReader struct {
	r   io.Reader
	dst *uint64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		atomic.AddUint64(c.dst, uint64(n))
	}
	return n, err
}

type countingWriter struct {
	w   io.Writer
	dst *uint64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		atomic.AddUint64(c.dst, uint64(n))
	}
	return n, err
}

// startIOSpeed 启动读写速度采样器，每 300ms 输出一行 "IO 读取 X/s 写入 Y/s" 到 stderr。
func startIOSpeed() func() {
	atomic.StoreUint64(&ioReadBytes, 0)
	atomic.StoreUint64(&ioWriteBytes, 0)
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(300 * time.Millisecond)
		defer t.Stop()
		lastR, lastW := uint64(0), uint64(0)
		lastT := time.Now()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				r := atomic.LoadUint64(&ioReadBytes)
				w := atomic.LoadUint64(&ioWriteBytes)
				dt := now.Sub(lastT).Seconds()
				if dt <= 0 {
					continue
				}
				rs := uint64(float64(r-lastR) / dt)
				ws := uint64(float64(w-lastW) / dt)
				lastR, lastW, lastT = r, w, now
				fmt.Fprintf(os.Stderr, "IO 读取 %s/s 写入 %s/s\n", humanSize(rs), humanSize(ws))
			}
		}
	}()
	return func() { close(stop) }
}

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
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      uint64 `json:"size"`
	Start     uint64 `json:"start"`
	FSType    string `json:"fstype,omitempty"`
	PartType  string `json:"parttype,omitempty"`
	PartUUID  string `json:"partuuid,omitempty"`
	UUID      string `json:"uuid,omitempty"`
	Label     string `json:"label,omitempty"`
	PartN     int    `json:"partn,omitempty"`
	Elastic   bool   `json:"elastic,omitempty"`    // 弹性分区：恢复时自动扩容到目标盘剩余空间
	Payload   string `json:"payload,omitempty"`    // 备份方式: part(partclone) / raw(dd)
	GrowBytes uint64 `json:"grow_bytes,omitempty"` // 镜像编辑指定的扩容字节数（相对原始分区大小）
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
	HeaderSHA256 string      `json:"header_sha256,omitempty"`
}

func (h *Header) computeHeaderSHA256() string {
	cp := *h
	cp.HeaderSHA256 = ""
	b, _ := json.Marshal(&cp)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (h *Header) signHeader() {
	h.HeaderSHA256 = h.computeHeaderSHA256()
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

// writeHeaderJSON 写入镜像头：JSON 后以空格填充，预留至少 16KiB 以便后续原地编辑 header。
func writeHeaderJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	capacity := 16 * 1024
	if len(b) > capacity {
		capacity = (len(b) + 4095) / 4096 * 4096
	}
	if capacity > 16*1024*1024 {
		return fmt.Errorf("元数据过大")
	}
	if err := writeU32(w, uint32(capacity)); err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		return err
	}
	pad := make([]byte, capacity-len(b))
	for i := range pad {
		pad[i] = ' '
	}
	_, err = w.Write(pad)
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
func writePayload(w io.Writer, name string, source string, raw bool, expected uint64) (PayloadInfo, error) {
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
	plog := &logTail{max: 4096, echo: true}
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
		var src io.Reader = &countingReader{r: pr, dst: &ioReadBytes}
		if raw && expected > 0 {
			src = &progressReader{r: src, total: expected, label: source}
		}
		_, e := io.Copy(zw, src)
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

func backup(disk, image, elastic string) error {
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
	if elastic != "" {
		idx := -1
		num, nerr := strconv.Atoi(elastic)
		for i := range h.Partitions {
			pt := &h.Partitions[i]
			if (nerr == nil && pt.PartN == num) || pt.Path == elastic {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("找不到弹性分区: %s", elastic)
		}
		if err := validateElasticPartition(h, &h.Partitions[idx]); err != nil {
			return err
		}
		h.Partitions[idx].Elastic = true
		fmt.Printf("弹性分区: %s (%s，恢复时可按目标盘容量自动扩容)\n", h.Partitions[idx].Path, h.Partitions[idx].FSType)
	}
	for i := range h.Partitions {
		p := &h.Partitions[i]
		pc := partcloneName(p.FSType)
		if pc != "" {
			if _, e := exec.LookPath(pc); e == nil {
				p.Payload = "part"
			} else {
				p.Payload = "raw"
			}
		} else {
			p.Payload = "raw"
		}
		if p.Elastic && p.Payload != "part" && p.FSType != "swap" {
			return fmt.Errorf("分区 %s 设为自动扩容需要 partclone 备份，但缺少工具 %s", p.Path, pc)
		}
	}
	h.signHeader()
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
	stopIO := startIOSpeed()
	defer stopIO()
	cw := &countingWriter{w: f, dst: &ioWriteBytes}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(tmp)
			fmt.Fprintf(os.Stderr, "备份未完成，已清理临时文件: %s\n", tmp)
		}
	}()
	if _, err := io.WriteString(cw, magic); err != nil {
		return err
	}
	if err := writeHeaderJSON(cw, h); err != nil {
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
	go func() { _, e := io.Copy(zw, &countingReader{r: hr, dst: &ioReadBytes}); _ = zw.Close(); done <- e }()
	hi := PayloadInfo{Name: "__disk_head__"}
	hash := sha256.New()
	buf := make([]byte, chunkSize)
	for {
		n, e := zr.Read(buf)
		if n > 0 {
			if err := writeU32(cw, uint32(n)); err != nil {
				return err
			}
			if _, err := cw.Write(buf[:n]); err != nil {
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
	if err := writeU32(cw, 0); err != nil {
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
		raw := p.Payload != "part"
		if raw {
			if pc != "" {
				fmt.Printf("备份 %s (%s, Raw: 缺少 %s)\n", p.Path, p.FSType, pc)
			} else {
				fmt.Printf("备份 %s (%s, Raw)\n", p.Path, p.FSType)
			}
		} else {
			fmt.Printf("备份 %s (%s, Partclone)\n", p.Path, p.FSType)
		}
		name := "raw:" + p.Path
		if !raw {
			name = "part:" + p.FSType
		}
		pi, e := writePayload(cw, name, p.Path, raw, p.Size)
		if e != nil {
			return e
		}
		pi.Name = name
		infos = append(infos, pi)
	}
	if _, err := io.WriteString(cw, footerMagic); err != nil {
		return err
	}
	if err := writeJSON(cw, Footer{Complete: true, Payloads: infos}); err != nil {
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
	if h.HeaderSHA256 != "" && h.computeHeaderSHA256() != h.HeaderSHA256 {
		return nil, fmt.Errorf("镜像头校验失败（header_sha256 不匹配，文件可能已损坏或被修改）")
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

func restore(image, target string, expand, noExpand bool) error {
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
	var plan *restorePlan
	if noExpand {
		fmt.Println("已禁用自动扩容：将按镜像原始分区元数据恢复。")
	} else {
		elasticN := 0
		for _, p := range h.Partitions {
			if p.Elastic {
				if elasticN != 0 {
					return fmt.Errorf("镜像中标记了多个自动扩容分区，无法自动扩容")
				}
				elasticN = p.PartN
			}
		}
		wantExpand := elasticN > 0 || expand
		plan, err = planRestoreLayout(h, target, targetSize, wantExpand, elasticN)
		if err != nil {
			return err
		}
	}
	if plan != nil {
		if targetSize < plan.requiredBytes {
			return fmt.Errorf("目标盘容量不足: 分区调整后至少需要 %d，实际 %d 字节", plan.requiredBytes, targetSize)
		}
		if plan.elasticPart != nil {
			if plan.shiftedCount > 0 {
				fmt.Printf("扩容计划：分区 %s 从 %s 扩展到 %s（%s，后续 %d 个分区右移 %s）\n",
					plan.elasticPart.Path, humanSize(plan.elasticOldSize*plan.sectorSize), humanSize(plan.elasticNewSize*plan.sectorSize),
					plan.elasticPart.FSType, plan.shiftedCount, humanSize(plan.elasticDelta*plan.sectorSize))
			} else {
				fmt.Printf("扩容计划：分区 %s 从 %s 扩展到 %s（%s）\n",
					plan.elasticPart.Path, humanSize(plan.elasticOldSize*plan.sectorSize), humanSize(plan.elasticNewSize*plan.sectorSize), plan.elasticPart.FSType)
			}
		}
		for _, g := range plan.grows {
			if plan.elasticPart != nil && g.part.PartN == plan.elasticPart.PartN {
				continue
			}
			fmt.Printf("扩容计划：分区 %s 从 %s 扩展到 %s（%s）\n",
				g.part.Path, humanSize(g.oldSize*plan.sectorSize), humanSize(g.newSize*plan.sectorSize), g.part.FSType)
		}
	}
	fmt.Printf("警告：即将覆盖目标磁盘 %s，容量 %d 字节\n", target, targetSize)
	fmt.Print("输入目标磁盘路径以确认: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != target {
		return fmt.Errorf("确认失败，已取消")
	}

	stopIO := startIOSpeed()
	defer stopIO()
	cr := &countingReader{r: f, dst: &ioReadBytes}
	// Read first payload (disk boot area), decompress it directly to target.
	name, err := readPayloadHeader(cr)
	if err != nil {
		return err
	}
	if name != "__disk_head__" {
		return fmt.Errorf("镜像缺少磁盘头部数据")
	}
	if err := restorePayload(cr, target, true); err != nil {
		return fmt.Errorf("恢复磁盘头部失败: %w", err)
	}

	// Recreate the partition table after restoring the first MiB so GPT/MBR metadata is valid.
	dump := strings.ReplaceAll(h.PartitionMap, h.SourceDisk, target)
	if plan != nil {
		dump = plan.newDump
	}
	if _, err := runInput("sfdisk", []string{"--force", target}, []byte(dump)); err != nil {
		return err
	}
	if err := reloadPartitions(target); err != nil {
		fmt.Fprintf(os.Stderr, "提示: 重新读取分区表未成功: %v\n", err)
	}
	for _, p := range h.Partitions {
		name, err := readPayloadHeader(cr)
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
		tp := partitionNode(target, p.PartN)
		if err := waitDevice(tp, 10*time.Second); err != nil {
			return err
		}
		if plan != nil {
			if fsSize, ok := plan.finalSizes[p.PartN]; ok {
				szOut, e := runOutput("blockdev", "--getsize64", tp)
				if e == nil {
					if sz, e2 := strconv.ParseUint(strings.TrimSpace(string(szOut)), 10, 64); e2 == nil && sz < fsSize*plan.sectorSize {
						return fmt.Errorf("分区表已更新但目标分区大小未生效（%s 当前 %d 字节）", tp, sz)
					}
				}
			}
		}
		fmt.Printf("恢复 %s -> %s\n", p.Path, tp)
		if err := restorePayloadToPartition(cr, name, tp, p.Size); err != nil {
			return fmt.Errorf("恢复 %s 失败: %w", tp, err)
		}
	}
	// Footer integrity check
	m := make([]byte, len(footerMagic))
	if _, err := io.ReadFull(cr, m); err != nil {
		return err
	}
	if string(m) != footerMagic {
		return fmt.Errorf("镜像缺少完成标记")
	}
	var ft Footer
	if err := readJSON(cr, &ft); err != nil {
		return err
	}
	if !ft.Complete || len(ft.Payloads) != len(h.Partitions)+1 {
		return fmt.Errorf("镜像未完成或数据段数量不匹配")
	}
	if err := reloadPartitions(target); err != nil {
		fmt.Fprintf(os.Stderr, "提示: 重新读取分区表未成功: %v\n", err)
	}
	_ = exec.Command("sync").Run()
	if plan != nil && len(plan.grows) > 0 {
		for _, task := range plan.grows {
			tp := partitionNode(target, task.part.PartN)
			fmt.Printf("扩容文件系统 %s (%s)...\n", tp, task.part.FSType)
			if err := growFilesystem(task.action, task.part.UUID, tp); err != nil {
				return fmt.Errorf("分区数据已恢复，但扩容 %s 失败: %w（可手动扩容该分区文件系统）", tp, err)
			}
			fmt.Printf("扩容完成：%s 已扩展到 %s\n", tp, humanSize(task.newSize*plan.sectorSize))
		}
		_ = exec.Command("partprobe", target).Run()
		_ = exec.Command("sync").Run()
	}
	fmt.Println("恢复完成。请检查启动模式、EFI 启动项及目标机器硬件兼容性。")
	return nil
}

func partitionNode(disk string, partN int) string {
	base := filepath.Base(disk)
	if len(base) > 0 && base[len(base)-1] >= '0' && base[len(base)-1] <= '9' {
		return disk + "p" + strconv.Itoa(partN)
	}
	return disk + strconv.Itoa(partN)
}

func reloadPartitions(disk string) error {
	if err := exec.Command("partprobe", disk).Run(); err == nil {
		return nil
	}
	if _, err := runOutput("blockdev", "--rereadpt", disk); err != nil {
		return err
	}
	return nil
}

func humanSize(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %s", float64(n)/float64(div), []string{"KiB", "MiB", "GiB", "TiB", "PiB"}[exp])
}

type dumpPart struct {
	line  string
	start uint64
	size  uint64
	ptype string
}

func parseDumpPart(line string) (dumpPart, bool) {
	idx := strings.Index(line, ":")
	if idx < 0 {
		return dumpPart{}, false
	}
	rest := line[idx+1:]
	hasStart, hasSize := false, false
	var d dumpPart
	d.line = line
	for _, f := range strings.Split(rest, ",") {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(strings.ToLower(k))
		v = strings.TrimSpace(v)
		switch k {
		case "start":
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return dumpPart{}, false
			}
			d.start = n
			hasStart = true
		case "size":
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return dumpPart{}, false
			}
			d.size = n
			hasSize = true
		case "type":
			d.ptype = strings.ToLower(v)
		}
	}
	if !hasStart || !hasSize {
		return dumpPart{}, false
	}
	return d, true
}

func isExtendedType(t string) bool {
	switch t {
	case "5", "05", "f", "0f", "85":
		return true
	}
	return false
}

func parsePartitionMap(h *Header) (string, []dumpPart, map[string]dumpPart, error) {
	label := ""
	unitOK := false
	var parts []dumpPart
	for _, raw := range strings.Split(h.PartitionMap, "\n") {
		line := strings.TrimRight(raw, "\r")
		trim := strings.TrimSpace(line)
		low := strings.ToLower(trim)
		if strings.HasPrefix(low, "label:") {
			label = strings.ToLower(strings.TrimSpace(trim[len("label:"):]))
			continue
		}
		if strings.HasPrefix(low, "unit:") {
			if strings.Contains(low, "sectors") {
				unitOK = true
			}
			continue
		}
		if dp, ok := parseDumpPart(line); ok {
			parts = append(parts, dp)
		}
	}
	if label != "gpt" && label != "dos" {
		return "", nil, nil, fmt.Errorf("不支持的分区表类型: %q（仅支持 GPT / MBR）", label)
	}
	if !unitOK {
		return "", nil, nil, fmt.Errorf("分区表单位不是 sectors")
	}
	byNode := make(map[string]dumpPart, len(parts))
	for _, dp := range parts {
		idx := strings.Index(dp.line, ":")
		node := strings.TrimSpace(dp.line[:idx])
		byNode[node] = dp
	}
	return label, parts, byNode, nil
}

// replaceDumpField 替换 sfdisk 输出行中 key= 后的数值（保留原有空白对齐）。
func replaceDumpField(line, key string, newVal uint64) (string, bool) {
	tok := key + "="
	idx := strings.Index(line, tok)
	if idx < 0 {
		return line, false
	}
	numStart := idx + len(tok)
	for numStart < len(line) && (line[numStart] == ' ' || line[numStart] == '\t') {
		numStart++
	}
	numEnd := numStart
	for numEnd < len(line) && line[numEnd] >= '0' && line[numEnd] <= '9' {
		numEnd++
	}
	if numEnd == numStart {
		return line, false
	}
	return line[:numStart] + strconv.FormatUint(newVal, 10) + line[numEnd:], true
}

func expandFSTools(fs string) (string, []string, bool) {
	switch fs {
	case "ext2", "ext3", "ext4":
		return "ext", []string{"e2fsck", "resize2fs"}, true
	case "ntfs":
		return "ntfs", []string{"ntfsresize"}, true
	case "xfs":
		return "xfs", []string{"xfs_growfs", "mount", "umount"}, true
	case "btrfs":
		return "btrfs", []string{"btrfs", "mount", "umount"}, true
	case "swap":
		return "swap", []string{"mkswap"}, true
	default:
		return "", nil, false
	}
}

// validateElasticPartition 校验弹性分区：必须是主分区且文件系统支持扩容。
func validateElasticPartition(h *Header, p *Partition) error {
	if _, _, ok := expandFSTools(p.FSType); !ok {
		return fmt.Errorf("分区 %s 的文件系统 %s 不支持扩容，不能设为弹性分区（支持 ext2/3/4、ntfs、xfs、btrfs、swap）", p.Path, p.FSType)
	}
	label, parts, _, err := parsePartitionMap(h)
	if err != nil {
		return fmt.Errorf("无法校验分区表: %w", err)
	}
	for _, dp := range parts {
		if isExtendedType(dp.ptype) {
			return fmt.Errorf("包含扩展分区的 MBR 磁盘不支持弹性分区扩容")
		}
	}
	if label == "dos" && (p.PartN < 1 || p.PartN > 4) {
		return fmt.Errorf("弹性分区只能是主分区（MBR 逻辑分区不支持）: %s", p.Path)
	}
	return nil
}

// layoutGeom 为应用 header 中 grow_bytes 之后的分区布局（单位为扇区）。
type layoutGeom struct {
	part        *Partition
	origStart   uint64
	origSize    uint64
	start       uint64
	size        uint64
	growBytes   uint64
	growSectors uint64
}

// computeEditedLayout 基于镜像头中不可变的原始分区表与各分区 GrowBytes 计算当前布局。
// 规则：某分区扩容 Δ 后，其后所有分区整体右移 Δ（分区大小不变），间隙保持不变。
func computeEditedLayout(h *Header, sectorSize uint64) (string, []layoutGeom, error) {
	if len(h.Partitions) == 0 {
		return "", nil, fmt.Errorf("镜像没有分区信息")
	}
	label, parts, byNode, err := parsePartitionMap(h)
	if err != nil {
		return "", nil, err
	}
	for _, dp := range parts {
		if isExtendedType(dp.ptype) {
			return "", nil, fmt.Errorf("不支持调整包含扩展分区的 MBR 磁盘")
		}
	}
	if len(parts) != len(h.Partitions) {
		return "", nil, fmt.Errorf("分区表信息与镜像头不一致（分区表 %d 个，镜像头 %d 个）", len(parts), len(h.Partitions))
	}
	geoms := make([]layoutGeom, 0, len(h.Partitions))
	for i := range h.Partitions {
		p := &h.Partitions[i]
		if p.PartN <= 0 {
			return "", nil, fmt.Errorf("分区 %s 缺少分区编号", p.Path)
		}
		dp, ok := byNode[partitionNode(h.SourceDisk, p.PartN)]
		if !ok {
			return "", nil, fmt.Errorf("分区表中找不到分区 %s", p.Path)
		}
		if p.GrowBytes%sectorSize != 0 {
			return "", nil, fmt.Errorf("分区 %s 的扩容大小必须是扇区大小 %d 的整数倍", p.Path, sectorSize)
		}
		geoms = append(geoms, layoutGeom{
			part: p, origStart: dp.start, origSize: dp.size,
			growBytes: p.GrowBytes, growSectors: p.GrowBytes / sectorSize,
		})
	}
	sort.Slice(geoms, func(i, j int) bool { return geoms[i].origStart < geoms[j].origStart })
	var shift uint64
	for i := range geoms {
		g := &geoms[i]
		g.start = g.origStart + shift
		g.size = g.origSize + g.growSectors
		if label == "dos" {
			const maxSector = uint64(0xFFFFFFFF)
			if g.start > maxSector || g.size > maxSector || g.start+g.size > maxSector {
				return "", nil, fmt.Errorf("MBR 分区表无法容纳扩容后的分区 %s（超过 2TiB 上限）", g.part.Path)
			}
		}
		shift += g.growSectors
	}
	return label, geoms, nil
}

type growTask struct {
	part    Partition
	oldSize uint64 // 原始大小（扇区）
	newSize uint64 // 扩容后大小（扇区）
	action  string
}

// restorePlan 描述恢复时最终使用的分区布局，以及恢复完成后需要扩容的文件系统。
type restorePlan struct {
	sectorSize     uint64
	newDump        string
	grows          []growTask
	finalSizes     map[int]uint64
	requiredBytes  uint64
	elasticPart    *Partition
	elasticOldSize uint64
	elasticNewSize uint64
	elasticDelta   uint64
	shiftedCount   int
}

// planRestoreLayout 结合镜像头中的 grow_bytes 与弹性分区/--expand，计算最终分区表与待扩容分区。
// 无任何扩容需求时返回 nil。
func planRestoreLayout(h *Header, target string, targetSize uint64, wantElastic bool, partSel int) (*restorePlan, error) {
	hasGrow := false
	for i := range h.Partitions {
		if h.Partitions[i].GrowBytes > 0 {
			hasGrow = true
			break
		}
	}
	if !hasGrow && !wantElastic {
		return nil, nil
	}
	sectorSize := h.SectorSize
	if sectorSize == 0 {
		sectorSize = 512
	}
	label, geoms, err := computeEditedLayout(h, sectorSize)
	if err != nil {
		return nil, err
	}
	actions := make(map[int]string)
	checkedTools := make(map[string]bool)
	ensureTools := func(p *Partition) (string, error) {
		action, tools, ok := expandFSTools(p.FSType)
		if !ok {
			return "", fmt.Errorf("分区 %s 的文件系统 %s 不支持自动扩容（支持 ext2/3/4、ntfs、xfs、btrfs、swap）", p.Path, p.FSType)
		}
		if !checkedTools[p.FSType] {
			if err := requireTools(tools...); err != nil {
				return "", fmt.Errorf("扩容分区 %s 需要外部工具: %w", p.Path, err)
			}
			checkedTools[p.FSType] = true
		}
		return action, nil
	}
	for i := range geoms {
		if geoms[i].growSectors > 0 {
			act, err := ensureTools(geoms[i].part)
			if err != nil {
				return nil, err
			}
			actions[geoms[i].part.PartN] = act
		}
	}
	var elasticPart *Partition
	var elasticOldSize, elasticNewSize, elasticDelta uint64
	shiftedCount := 0
	if wantElastic {
		var sel *layoutGeom
		if partSel > 0 {
			for i := range geoms {
				if geoms[i].part.PartN == partSel {
					sel = &geoms[i]
					break
				}
			}
			if sel == nil {
				return nil, fmt.Errorf("镜像中找不到指定扩容分区（分区号 %d）", partSel)
			}
			if label == "dos" && (sel.part.PartN < 1 || sel.part.PartN > 4) {
				return nil, fmt.Errorf("只能扩容主分区（MBR 逻辑分区不支持）: %s", sel.part.Path)
			}
		} else {
			for i := range geoms {
				if sel == nil || geoms[i].start > sel.start {
					sel = &geoms[i]
				}
			}
		}
		selAction, err := ensureTools(sel.part)
		if err != nil {
			return nil, err
		}
		actions[sel.part.PartN] = selAction
		var lastEnd uint64
		for _, g := range geoms {
			if e := g.start + g.size; e > lastEnd {
				lastEnd = e
			}
		}
		targetSectors := targetSize / sectorSize
		var tail uint64
		if label == "gpt" {
			tail = 33
		}
		var usableEnd uint64
		if targetSectors > tail {
			usableEnd = targetSectors - tail
		}
		delta := uint64(0)
		if usableEnd > lastEnd {
			delta = (usableEnd - lastEnd) / 2048 * 2048
			if label == "dos" {
				const maxSector = uint64(0xFFFFFFFF)
				if lastEnd >= maxSector {
					delta = 0
				} else if lastEnd+delta > maxSector {
					delta = (maxSector - lastEnd) / 2048 * 2048
				}
			}
		}
		if delta > 0 {
			elasticPart = sel.part
			elasticOldSize = sel.size
			elasticDelta = delta
			sel.size += delta
			for i := range geoms {
				if geoms[i].part.PartN != sel.part.PartN && geoms[i].start > sel.start {
					geoms[i].start += delta
					shiftedCount++
				}
			}
			elasticNewSize = sel.size
		} else {
			fmt.Println("目标盘没有多余空间，跳过弹性分区扩容。")
		}
	}
	finalSizes := make(map[int]uint64, len(geoms))
	byNode := make(map[string]*layoutGeom, len(geoms))
	var lastEnd uint64
	for i := range geoms {
		g := &geoms[i]
		finalSizes[g.part.PartN] = g.size
		byNode[partitionNode(h.SourceDisk, g.part.PartN)] = g
		if e := g.start + g.size; e > lastEnd {
			lastEnd = e
		}
	}
	var out []string
	for _, raw := range strings.Split(h.PartitionMap, "\n") {
		line := strings.TrimRight(raw, "\r")
		if dp, ok := parseDumpPart(line); ok {
			idx := strings.Index(line, ":")
			node := strings.TrimSpace(line[:idx])
			if g, ok := byNode[node]; ok {
				if nr, ok := replaceDumpField(raw, "start", g.start); ok {
					raw = nr
				}
				if nr, ok := replaceDumpField(raw, "size", g.size); ok {
					raw = nr
				}
			}
			_ = dp
		}
		out = append(out, raw)
	}
	newDump := strings.ReplaceAll(strings.Join(out, "\n"), h.SourceDisk, target)
	var tail uint64
	if label == "gpt" {
		tail = 33
	}
	requiredBytes := (lastEnd + tail) * sectorSize
	if requiredBytes < h.DiskBytes {
		requiredBytes = h.DiskBytes
	}
	var grows []growTask
	for i := range geoms {
		g := &geoms[i]
		if g.size > g.origSize {
			act := actions[g.part.PartN]
			if act == "" {
				act, err = ensureTools(g.part)
				if err != nil {
					return nil, err
				}
			}
			grows = append(grows, growTask{part: *g.part, oldSize: g.origSize, newSize: g.size, action: act})
		}
	}
	return &restorePlan{
		sectorSize: sectorSize, newDump: newDump, grows: grows, finalSizes: finalSizes,
		requiredBytes: requiredBytes, elasticPart: elasticPart,
		elasticOldSize: elasticOldSize, elasticNewSize: elasticNewSize,
		elasticDelta: elasticDelta, shiftedCount: shiftedCount,
	}, nil
}

func growFilesystem(action, uuid, dev string) error {
	switch action {
	case "ext":
		if err := runAllowExit("e2fsck", []int{0, 1}, "-f", "-y", dev); err != nil {
			return err
		}
		_, err := runOutput("resize2fs", dev)
		return err
	case "ntfs":
		_, err := runOutput("ntfsresize", "-f", dev)
		return err
	case "xfs":
		return withTempMount("xfs", dev, func(dir string) error {
			_, err := runOutput("xfs_growfs", dir)
			return err
		})
	case "btrfs":
		return withTempMount("btrfs", dev, func(dir string) error {
			_, err := runOutput("btrfs", "filesystem", "resize", "max", dir)
			return err
		})
	case "swap":
		args := []string{}
		if uuid != "" {
			args = append(args, "-U", uuid)
		}
		args = append(args, dev)
		_, err := runOutput("mkswap", args...)
		return err
	default:
		return fmt.Errorf("不支持的文件系统类型: %s", action)
	}
}

func findPartition(h *Header, sel string) (*Partition, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return nil, fmt.Errorf("未指定分区")
	}
	num, nerr := strconv.Atoi(sel)
	for i := range h.Partitions {
		p := &h.Partitions[i]
		if (nerr == nil && p.PartN == num) || p.Path == sel {
			return p, nil
		}
	}
	return nil, fmt.Errorf("找不到分区: %s", sel)
}

// parseByteSize 解析字节大小，如 "+20G"、"512M"、"1024"。
func parseByteSize(s string) (uint64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.TrimPrefix(t, "+")
	t = strings.TrimSpace(t)
	if t == "" {
		return 0, fmt.Errorf("大小为空")
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("无效的大小: %s", s)
	}
	num, err := strconv.ParseUint(t[:i], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("无效的大小: %s", s)
	}
	suffix := strings.TrimSpace(t[i:])
	var mult uint64
	switch suffix {
	case "", "B":
		mult = 1
	case "K", "KB", "KIB":
		mult = 1 << 10
	case "M", "MB", "MIB":
		mult = 1 << 20
	case "G", "GB", "GIB":
		mult = 1 << 30
	case "T", "TB", "TIB":
		mult = 1 << 40
	default:
		return 0, fmt.Errorf("无效的大小单位: %s", s)
	}
	if num > (^uint64(0))/mult {
		return 0, fmt.Errorf("大小超出范围: %s", s)
	}
	return num * mult, nil
}

// editImage 原地修改镜像头（弹性分区、分区扩容字节数），不触碰任何 payload 数据。
func editImage(image string, elasticChanged bool, elasticArg string, growSpecs []string) error {
	f, err := os.OpenFile(image, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	m := make([]byte, len(magic))
	if _, err := io.ReadFull(f, m); err != nil || string(m) != magic {
		return fmt.Errorf("不是有效的 DIMG 镜像")
	}
	var hdrLen uint32
	if err := readU32(f, &hdrLen); err != nil {
		return err
	}
	if hdrLen == 0 || hdrLen > 16*1024*1024 {
		return fmt.Errorf("无效镜像头长度: %d", hdrLen)
	}
	raw := make([]byte, hdrLen)
	if _, err := io.ReadFull(f, raw); err != nil {
		return fmt.Errorf("镜像头损坏")
	}
	var h Header
	if err := json.Unmarshal(raw, &h); err != nil {
		return fmt.Errorf("镜像头解析失败: %v", err)
	}
	if h.Format != "DIMG" || h.Version != 1 {
		return fmt.Errorf("不支持的镜像格式或版本")
	}
	if h.HeaderSHA256 != "" && h.computeHeaderSHA256() != h.HeaderSHA256 {
		return fmt.Errorf("镜像头校验失败，拒绝修改")
	}
	oldCap := int(hdrLen)

	if elasticChanged {
		if strings.EqualFold(strings.TrimSpace(elasticArg), "none") {
			for i := range h.Partitions {
				h.Partitions[i].Elastic = false
			}
		} else {
			p, err := findPartition(&h, elasticArg)
			if err != nil {
				return err
			}
			if err := validateElasticPartition(&h, p); err != nil {
				return err
			}
			// swap 无需保留内容，即使以 raw/dd 备份也可通过 mkswap 重建并设为自动扩容
			if p.Payload != "part" && p.FSType != "swap" {
				if p.Payload == "raw" {
					return fmt.Errorf("分区 %s 是 dd/raw 方式备份的，不支持设为自动扩容分区", p.Path)
				}
				return fmt.Errorf("镜像未记录分区 %s 的备份方式，请重新备份后再编辑", p.Path)
			}
			for i := range h.Partitions {
				h.Partitions[i].Elastic = h.Partitions[i].PartN == p.PartN
				if h.Partitions[i].PartN == p.PartN {
					h.Partitions[i].GrowBytes = 0
				}
			}
		}
	}
	for _, spec := range growSpecs {
		selPart, amtStr, ok := strings.Cut(spec, "=")
		if !ok {
			return fmt.Errorf("无效的扩容参数: %s（应为 <分区号>=+<大小>，如 2=+20G）", spec)
		}
		p, err := findPartition(&h, selPart)
		if err != nil {
			return err
		}
		// swap 无需保留内容，即使以 raw/dd 备份也可通过 mkswap 重建并扩容
		if p.Payload != "part" && p.FSType != "swap" {
			if p.Payload == "raw" {
				return fmt.Errorf("分区 %s 是 dd/raw 方式备份的，不支持调整大小", p.Path)
			}
			return fmt.Errorf("镜像未记录分区 %s 的备份方式，请重新备份后再编辑", p.Path)
		}
		if _, _, ok := expandFSTools(p.FSType); !ok {
			return fmt.Errorf("分区 %s 的文件系统 %s 不支持自动扩容（支持 ext2/3/4、ntfs、xfs、btrfs、swap）", p.Path, p.FSType)
		}
		amt, err := parseByteSize(amtStr)
		if err != nil {
			return err
		}
		if amt == 0 {
			p.GrowBytes = 0
			continue
		}
		if p.Elastic {
			return fmt.Errorf("分区 %s 已设为自动扩容分区，不能再设置固定扩容大小", p.Path)
		}
		if amt%(1024*1024) != 0 {
			return fmt.Errorf("分区 %s 的扩容大小必须为 1MiB 的整数倍: %s", p.Path, amtStr)
		}
		if h.SectorSize > 0 && amt%h.SectorSize != 0 {
			return fmt.Errorf("分区 %s 的扩容大小必须是扇区大小 %d 的整数倍: %s", p.Path, h.SectorSize, amtStr)
		}
		p.GrowBytes = amt
	}
	sectorSize := h.SectorSize
	if sectorSize == 0 {
		sectorSize = 512
	}
	if _, geoms, err := computeEditedLayout(&h, sectorSize); err != nil {
		return err
	} else {
		_ = geoms
	}
	h.signHeader()
	b, err := json.Marshal(&h)
	if err != nil {
		return err
	}
	if len(b) > oldCap {
		return fmt.Errorf("镜像头超出预留空间（需要 %d 字节，预留 %d 字节），无法原地修改", len(b), oldCap)
	}
	buf := make([]byte, 4+oldCap)
	buf[0] = byte(oldCap)
	buf[1] = byte(oldCap >> 8)
	buf[2] = byte(oldCap >> 16)
	buf[3] = byte(oldCap >> 24)
	copy(buf[4:], b)
	for i := 4 + len(b); i < len(buf); i++ {
		buf[i] = ' '
	}
	if _, err := f.WriteAt(buf, int64(len(magic))); err != nil {
		return fmt.Errorf("写入镜像头失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	fmt.Printf("镜像头已更新: %s\n", image)
	for _, p := range h.Partitions {
		if p.GrowBytes > 0 {
			fmt.Printf("  分区 %s: 扩容 +%s（原始数据保持不变）\n", p.Path, humanSize(p.GrowBytes))
		}
		if p.Elastic {
			fmt.Printf("  弹性分区: %s\n", p.Path)
		}
	}
	return nil
}

func runAllowExit(name string, okCodes []int, args ...string) error {
	c := exec.Command(name, args...)
	b, err := c.CombinedOutput()
	if err == nil {
		return nil
	}
	if ee, ok := err.(*exec.ExitError); ok {
		for _, code := range okCodes {
			if ee.ExitCode() == code {
				return nil
			}
		}
	}
	return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(b)))
}

func withTempMount(fsType, dev string, fn func(dir string) error) error {
	dir, err := os.MkdirTemp("", "dimg-mnt-")
	if err != nil {
		return err
	}
	if _, err := runOutput("mount", "-t", fsType, dev, dir); err != nil {
		_ = os.Remove(dir)
		return err
	}
	ferr := fn(dir)
	_, uerr := runOutput("umount", dir)
	_ = os.Remove(dir)
	if ferr != nil {
		return ferr
	}
	return uerr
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

func restorePayloadToPartition(r io.Reader, name, target string, expected uint64) error {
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
	clog := &logTail{max: 4096, echo: true}
	consumer.Stderr = clog
	if err := consumer.Start(); err != nil {
		return err
	}
	if err := z.Start(); err != nil {
		_ = consumer.Process.Kill()
		return err
	}
	copyDone := make(chan error, 1)
	go func() {
		var src io.Reader = &countingReader{r: zOut, dst: &ioWriteBytes}
		if strings.HasPrefix(name, "raw:") && expected > 0 {
			src = &progressReader{r: src, total: expected, label: target}
		}
		_, e := io.Copy(cIn, src)
		_ = cIn.Close()
		copyDone <- e
	}()
	_, err = consumePayload(r, zIn)
	_ = zIn.Close()
	if err != nil {
		_ = z.Process.Kill()
		_ = consumer.Process.Kill()
		return err
	}
	if err := <-copyDone; err != nil {
		_ = z.Process.Kill()
		_ = consumer.Process.Kill()
		return err
	}
	if err := z.Wait(); err != nil {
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
		elastic := ""
		var pos []string
		args := os.Args[2:]
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "--elastic" {
				if i+1 >= len(args) {
					usage()
					os.Exit(2)
				}
				elastic = args[i+1]
				i++
			} else if strings.HasPrefix(a, "--elastic=") {
				elastic = strings.TrimPrefix(a, "--elastic=")
			} else {
				pos = append(pos, a)
			}
		}
		if len(pos) != 2 {
			usage()
			os.Exit(2)
		}
		err = backup(pos[0], pos[1], elastic)
	case "restore":
		expand, noExpand := false, false
		var pos []string
		for _, a := range os.Args[2:] {
			switch a {
			case "--expand", "-e":
				expand = true
			case "--no-expand":
				noExpand = true
			default:
				pos = append(pos, a)
			}
		}
		if len(pos) != 2 {
			usage()
			os.Exit(2)
		}
		err = restore(pos[0], pos[1], expand, noExpand)
	case "edit":
		args := os.Args[2:]
		elasticChanged := false
		elasticArg := ""
		var growSpecs []string
		var pos []string
		for i := 0; i < len(args); i++ {
			a := args[i]
			switch {
			case a == "--elastic":
				if i+1 >= len(args) {
					usage()
					os.Exit(2)
				}
				elasticChanged = true
				elasticArg = args[i+1]
				i++
			case strings.HasPrefix(a, "--elastic="):
				elasticChanged = true
				elasticArg = strings.TrimPrefix(a, "--elastic=")
			case a == "--grow" || a == "-grow":
				if i+1 >= len(args) {
					usage()
					os.Exit(2)
				}
				for _, g := range strings.Split(args[i+1], ",") {
					g = strings.TrimSpace(g)
					if g != "" {
						growSpecs = append(growSpecs, g)
					}
				}
				i++
			case strings.HasPrefix(a, "--grow="):
				growSpecs = append(growSpecs, strings.TrimPrefix(a, "--grow="))
			default:
				pos = append(pos, a)
			}
		}
		if len(pos) != 1 || (!elasticChanged && len(growSpecs) == 0) {
			usage()
			os.Exit(2)
		}
		err = editImage(pos[0], elasticChanged, elasticArg, growSpecs)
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
  dimg backup <源整盘> <输出.dimg> [--elastic <分区号|分区路径>]
  dimg restore <输入.dimg> <目标整盘> [--expand] [--no-expand]
  dimg edit <镜像.dimg> [--elastic <分区号|分区路径|none>] [--grow <分区号>=+<大小> ...]
  dimg verify <输入.dimg>

注意:
  backup/restore 需要 root 权限。restore 会清空并覆盖目标磁盘。
  备份源盘分区必须未挂载。目标镜像应写入外部磁盘或网络挂载目录。
  目标盘容量不能小于镜像。
  --elastic 指定自动扩容分区（即弹性分区，任意主分区，文件系统需为
  ext2/3/4、ntfs、xfs、btrfs、swap），恢复时自动扩容到目标盘剩余空间。
  --expand 用于未做任何修改的镜像：扩容最后一个分区。
  --no-expand 禁用自动扩容：恢复使用镜像原始分区元数据，忽略已修改的分区大小
  与自动扩容分区设置。
  edit 只修改镜像头（预留 16KiB，可重复编辑），不改动原始分区数据；--grow 支持
  同时指定多个分区（可重复或逗号分隔），如 --grow 2=+20G --grow 3=+5G，
  +0 表示取消该分区扩容；仅支持 partclone 备份且可扩容的主分区（仅扩大），
  swap 例外；设为自动扩容的分区不能再设置固定扩容大小。
  暂不支持缩容恢复；包含扩展分区的 MBR 磁盘不支持扩容/调整。`)
}
