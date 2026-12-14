package web

// 下载目录的本地文件管理与命名安全：路径解析、列表、删除、去重命名与打开。

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"mytgfs/internal/config"
)

// resolveDownloadsDir 把配置值解析成绝对路径。
//
// 输入：configPath 配置文件路径；dir 原始配置（空走缺省）
// 输出：绝对路径
// 预期：相对路径按配置文件所在目录解析，托盘从任意工作目录启动也不会写错位置
func resolveDownloadsDir(configPath, dir string) string {
	dir = cmp.Or(strings.TrimSpace(dir), config.DefaultDir)
	if filepath.IsAbs(dir) {
		return dir
	}
	base, err := filepath.Abs(filepath.Dir(configPath))
	if err != nil {
		return dir
	}
	return filepath.Join(base, dir)
}

// downloadItem 是已下载文件在界面上的展示结构。
type downloadItem struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Mod 是最后写入时间的 RFC3339 文本，前端按本地时区展示。
	Mod string `json:"mod"`
	// Path 是本地绝对路径。安卓没有文件管理器语义，导出到公共下载目录时
	// 需要它把沙盒文件交给 MediaStore，因此随列表一起下发。
	Path string `json:"path"`
}

// sweepTemp 清理下载目录里的 .mytgfs-dl-* 残片。
func (d *downloadStore) sweepTemp(dir string, all bool) {
	active := map[string]bool{}
	if !all {
		d.mu.Lock()
		for _, t := range d.tasks {
			if t.tmp != "" {
				active[filepath.Clean(t.tmp)] = true
			}
		}
		d.mu.Unlock()
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".mytgfs-dl-*"))
	if err != nil {
		return
	}
	for _, m := range matches {
		if !active[filepath.Clean(m)] {
			_ = os.Remove(m)
		}
	}
}

// List 列出下载目录里的文件，最近写入的在前。
//
// 输入：无
// 输出：文件条目；目录不存在时返回空列表
// 预期：跳过子目录与临时文件（以 . 开头）
func (d *downloadStore) List() ([]downloadItem, error) {
	if d == nil || d.dirFn == nil {
		return nil, errDownloadUnavailable
	}
	dir := d.dirFn()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []downloadItem{}, nil
		}
		return nil, err
	}
	out := make([]downloadItem, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, downloadItem{
			Name: e.Name(),
			Size: info.Size(),
			Mod:  info.ModTime().Format(time.RFC3339),
			Path: filepath.Join(dir, e.Name()),
		})
	}
	slicesSortDescByMod(out)
	return out, nil
}

// Remove 删除下载目录里的一个文件。
//
// 输入：name 文件名（不含路径）
// 输出：error；文件名含分隔符或 .. 时拒绝
// 预期：只删本地副本，云端内容不受影响
func (d *downloadStore) Remove(name string) error {
	if d == nil || d.dirFn == nil {
		return errDownloadUnavailable
	}
	if name == "" || name == "." || name != filepath.Base(name) || strings.Contains(name, "..") {
		return errDownloadName
	}
	return os.Remove(filepath.Join(d.dirFn(), name))
}

// Open 用系统文件管理器打开下载目录。
//
// 输入：无
// 输出：error；目录不存在时先创建
// 预期：Windows 资源管理器 / macOS Finder / Linux 文件管理器
func (d *downloadStore) Open() error {
	if d == nil || d.dirFn == nil {
		return errDownloadUnavailable
	}
	if err := os.MkdirAll(d.dirFn(), 0o700); err != nil {
		return err
	}
	return openPath(d.Dir())
}

// uniquePath 返回目录里不冲突的目标路径。
//
// 输入：name 期望文件名
// 输出：完整路径；已存在时在扩展名前插入 " (n)"
// 预期：保留扩展名，重名后缀从 1 递增，不覆盖已有文件
func (d *downloadStore) uniquePath(dir, name string) (string, error) {
	if st, err := os.Stat(dir); err != nil {
		return "", err
	} else if !st.IsDir() {
		return "", errors.New("download dir is not a directory")
	}
	target := filepath.Join(dir, name)
	if _, err := os.Stat(target); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return target, nil
		}
		return "", err
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		cand := filepath.Join(dir, base+" ("+strconv.Itoa(i)+")"+ext)
		if _, err := os.Stat(cand); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return cand, nil
			}
			return "", err
		}
	}
}

// safeDownloadName 把远端文件名收敛成各平台都能落盘的名字。
//
// 输入：name 远端 basename
// 输出：去掉非法字符后的文件名
// 预期：
//   - Windows 的 \ / : * ? " < > | 与控制字符替换成 _
//   - Windows 保留设备名（CON/PRN/AUX/NUL/COM1-9/LPT1-9）加前缀避开
//   - 空名回落到 download
func safeDownloadName(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimRight(b.String(), ". ")
	if out == "" {
		return "download"
	}
	if windowsReserved(out) {
		out = "_" + out
	}
	return out
}

// windowsReserved 判断名字是否是 Windows 保留设备名。
//
// 输入：name 文件名（不含目录）
// 输出：true 表示不能直接落盘
// 预期：比较主名（去掉扩展名）且忽略大小写；con.txt 同样保留
func windowsReserved(name string) bool {
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(strings.TrimSpace(base)) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// Path 把已下载文件名解析成磁盘路径，并确认文件存在。
//
// 输入：name 文件名（不含路径）
// 输出：绝对路径
// 预期：含分隔符/.. 的名字一律拒绝，避免越出下载目录
func (d *downloadStore) Path(name string) (string, error) {
	if d == nil || d.dirFn == nil {
		return "", errDownloadUnavailable
	}
	if name == "" || name == "." || name != filepath.Base(name) || strings.Contains(name, "..") {
		return "", errDownloadName
	}
	p := filepath.Join(d.dirFn(), name)
	info, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errDownloadName
	}
	return p, nil
}

// OpenFile 用系统默认程序打开一个已下载文件。
//
// 输入：name 文件名
// 输出：error；文件不存在或启动失败时返回
// 预期：桌面壳里双击行为一致，不在服务端预览
func (d *downloadStore) OpenFile(name string) error {
	p, err := d.Path(name)
	if err != nil {
		return err
	}
	return openPath(p)
}

// slicesSortDescByMod 按修改时间倒序排列，时间相同按名字升序。
//
// 输入：items 待排序条目
// 输出：原地排序
// 预期：最近下载的排在最前
func slicesSortDescByMod(items []downloadItem) {
	slices.SortFunc(items, func(a, b downloadItem) int {
		if a.Mod != b.Mod {
			return strings.Compare(b.Mod, a.Mod)
		}
		return strings.Compare(a.Name, b.Name)
	})
}
