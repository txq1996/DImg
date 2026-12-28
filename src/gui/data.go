package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	appTitle  = "dimg磁盘工具"
	imgSuffix = ".dimg"
)

type partitionInfo struct {
	Path   string   `json:"path"`
	Name   string   `json:"name"`
	Size   uint64   `json:"size"`
	Start  uint64   `json:"start"`
	FSType string   `json:"fstype"`
	Label  string   `json:"label"`
	PartN  int      `json:"partn"`
	Mounts []string `json:"mountpoints"`
}

type diskInfo struct {
	Name     string          `json:"name"`
	Path     string          `json:"path"`
	Type     string          `json:"type"`
	Size     uint64          `json:"size"`
	Model    string          `json:"model"`
	FSType   string          `json:"fstype"`
	Mounts   []string        `json:"mountpoints"`
	Children []partitionInfo `json:"children"`
}

type lsblkResult struct {
	Blockdevices []diskInfo `json:"blockdevices"`
}

type imagePartition struct {
	Path      string `json:"path"`
	FSType    string `json:"fstype"`
	PartN     int    `json:"partn"`
	Elastic   bool   `json:"elastic"`
	Payload   string `json:"payload"`
	GrowBytes uint64 `json:"grow_bytes"`
	Size      uint64 `json:"size"`
	Start     uint64 `json:"start"`
}

type imageHeader struct {
	Format     string           `json:"format"`
	Version    int              `json:"version"`
	SourceDisk string           `json:"source_disk"`
	DiskBytes  uint64           `json:"disk_bytes"`
	SectorSize uint64           `json:"sector_size"`
	Partitions []imagePartition `json:"partitions"`
}

type fileEntry struct {
	name string
	path string
	dir  bool
	size int64
}

func (d diskInfo) mountedList() []string {
	var ms []string
	for _, m := range d.Mounts {
		if m != "" {
			ms = append(ms, m)
		}
	}
	for _, p := range d.Children {
		for _, m := range p.Mounts {
			if m != "" {
				ms = append(ms, p.Path+" "+m)
			}
		}
	}
	return ms
}

func (d diskInfo) display() string {
	parts := []string{d.Path}
	if m := strings.TrimSpace(d.Model); m != "" {
		parts = append(parts, m)
	}
	parts = append(parts, fmtSize(d.Size), fmt.Sprintf("%d 个分区", len(d.Children)))
	if len(d.mountedList()) > 0 {
		parts = append(parts, "已挂载")
	} else {
		parts = append(parts, "未挂载")
	}
	return strings.Join(parts, " · ")
}

func listDisks() ([]diskInfo, error) {
	out, err := exec.Command("lsblk", "-J", "-b", "-o",
		"NAME,PATH,TYPE,SIZE,FSTYPE,LABEL,MOUNTPOINTS,PARTN,PKNAME,MODEL").Output()
	if err != nil {
		return nil, fmt.Errorf("读取磁盘列表失败: %v", err)
	}
	var res lsblkResult
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("解析磁盘列表失败: %v", err)
	}
	var disks []diskInfo
	for _, d := range res.Blockdevices {
		if d.Type != "disk" || d.Size == 0 {
			continue
		}
		if strings.HasPrefix(d.Name, "loop") || strings.HasPrefix(d.Name, "ram") {
			continue
		}
		disks = append(disks, d)
	}
	return disks, nil
}

func defaultImageName(d diskInfo) string {
	dev := strings.TrimPrefix(d.Path, "/dev/")
	dev = strings.ReplaceAll(dev, "/", "_")
	return fmt.Sprintf("%s_%s%s", dev, time.Now().Format("20060102-150405"), imgSuffix)
}

func readDirEntries(dir string) ([]fileEntry, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var dirs, files []fileEntry
	for _, de := range des {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		if de.IsDir() {
			dirs = append(dirs, fileEntry{name: name, path: full, dir: true})
			continue
		}
		if strings.HasSuffix(strings.ToLower(name), imgSuffix) {
			var sz int64
			if fi, e := de.Info(); e == nil {
				sz = fi.Size()
			}
			files = append(files, fileEntry{name: name, path: full, size: sz})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].name) < strings.ToLower(dirs[j].name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].name) < strings.ToLower(files[j].name) })
	var out []fileEntry
	if dir != "/" {
		out = append(out, fileEntry{name: "..", path: filepath.Dir(dir), dir: true})
	}
	out = append(out, dirs...)
	out = append(out, files...)
	return out, nil
}

func findCLI() (string, error) {
	var cands []string
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "dimg"))
	}
	if p, err := exec.LookPath("dimg"); err == nil {
		cands = append(cands, p)
	}
	cands = append(cands, "/mnt/disk/dimg")
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("未找到 dimg 程序，请把它和本程序放在同一目录")
}

func readImageHeader(path string) (*imageHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("无法打开镜像: %v", err)
	}
	defer f.Close()
	magic := make([]byte, 8)
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != "DIMG0001" {
		return nil, fmt.Errorf("不是有效的 DIMG 镜像文件")
	}
	var lb [4]byte
	if _, err := io.ReadFull(f, lb[:]); err != nil {
		return nil, fmt.Errorf("镜像头损坏")
	}
	n := binary.LittleEndian.Uint32(lb[:])
	if n == 0 || n > 16*1024*1024 {
		return nil, fmt.Errorf("镜像头长度无效")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, fmt.Errorf("镜像头损坏")
	}
	var h imageHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("镜像头解析失败: %v", err)
	}
	if h.Format != "DIMG" || h.Version != 1 {
		return nil, fmt.Errorf("不支持的镜像格式或版本")
	}
	return &h, nil
}

func fmtSize(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), []string{"KB", "MB", "GB", "TB", "PB"}[exp])
}

var pctRe = regexp.MustCompile(`Completed:\s*([0-9]+(?:\.[0-9]+)?)%`)
var rawProgRe = regexp.MustCompile(`^进度[ ]+[^:]+:[ ]*([0-9]+(?:[.][0-9]+)?)%`)
var speedRe = regexp.MustCompile(`IO 读取 ([0-9.]+ [A-Za-z]+)/s 写入 ([0-9.]+ [A-Za-z]+)/s`)

func parseRateToken(s string) float64 {
	s = strings.TrimSpace(s)
	i := strings.IndexByte(s, ' ')
	if i < 0 {
		return 0
	}
	num, err := strconv.ParseFloat(strings.TrimSpace(s[:i]), 64)
	if err != nil {
		return 0
	}
	mult := 1.0
	switch strings.ToLower(strings.TrimSpace(s[i+1:])) {
	case "kib":
		mult = 1024
	case "mib":
		mult = 1024 * 1024
	case "gib":
		mult = 1024 * 1024 * 1024
	case "tib":
		mult = 1024 * 1024 * 1024 * 1024
	case "pib":
		mult = 1024 * 1024 * 1024 * 1024 * 1024
	}
	return num * mult
}
