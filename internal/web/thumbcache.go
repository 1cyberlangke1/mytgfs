package web

// 缓存清理：缩略图/封面缓存按卷分目录存放，这里提供删除文件、
// 改名、删卷时的定向清理，以及旧版 flat 布局的启动清扫。

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// DefaultThumbCacheMaxBytes 是缩略图/封面磁盘缓存的总量上限（128 MiB）。
const DefaultThumbCacheMaxBytes int64 = 128 << 20

// pruneTargetRatio 是超上限后清理到的目标水位（上限的 80%）：
// 一次压到边界会在下一次写入时立刻重新触发清理，留 20% 余量可摊薄触发频率。
const pruneTargetRatio = 0.8

// pruneInterval 是写入路径自动清理同一目录的最小间隔，避免每次写缓存都全量扫盘。
const pruneInterval = 10 * time.Minute

// lastPruneTimes 记录每个缓存根目录上次自动清理的时间，受 pruneMu 保护。
var (
	pruneMu        sync.Mutex
	lastPruneTimes = map[string]time.Time{}
)

// pruneEntry 是 PruneCache 收集的一个待淘汰候选文件。
type pruneEntry struct {
	path string
	size int64
	mod  time.Time
}

// PruneCache 把 dir（含全部子目录）压到 maxBytes 以内。
//
// 输入：dir 缓存根目录；maxBytes 总字节上限（<=0 视为不启用，安全返回）
// 输出：removed 实际删掉的文件数；freedBytes 累计释放字节数
// 预期：
//   - 目录不存在或总量未超上限时返回 (0, 0)，不删任何文件
//   - 跳过符号链接与非普通文件，不跟出缓存根目录
//   - 超上限时按 ModTime 从旧到新淘汰（同时间按路径字典序确定性兜底），
//     直到剩余总量 <= maxBytes 的 80%；已不存在/删失败的文件不计入统计
func PruneCache(dir string, maxBytes int64) (removed int, freedBytes int64) {
	if dir == "" || maxBytes <= 0 {
		return 0, 0
	}
	var entries []pruneEntry
	var total int64
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return err
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		entries = append(entries, pruneEntry{path: p, size: info.Size(), mod: info.ModTime()})
		total += info.Size()
		return nil
	})
	if err != nil {
		return 0, 0
	}
	if total <= maxBytes {
		return 0, 0
	}
	target := int64(float64(maxBytes) * pruneTargetRatio)
	// 从旧到新；同 ModTime 时按路径字典序，保证淘汰顺序可复现
	slices.SortFunc(entries, func(a, b pruneEntry) int {
		return cmp.Or(a.mod.Compare(b.mod), cmp.Compare(a.path, b.path))
	})
	for _, e := range entries {
		if total <= target {
			break
		}
		if err := os.Remove(e.path); err != nil {
			continue
		}
		removed++
		freedBytes += e.size
		total -= e.size
	}
	return removed, freedBytes
}

// maybePruneThumbs 在写入新缓存后按目录节流地异步清理。
//
// 输入：dir 缓存根目录（空值回落默认根目录）
// 输出：无
// 预期：同一目录距上次清理满 pruneInterval 才起一次 PruneCache，其余调用直接返回
func maybePruneThumbs(dir string) {
	dir = filepath.Clean(thumbRootDir(dir))
	now := time.Now()
	pruneMu.Lock()
	last, ok := lastPruneTimes[dir]
	if ok && now.Sub(last) < pruneInterval {
		pruneMu.Unlock()
		return
	}
	lastPruneTimes[dir] = now
	pruneMu.Unlock()
	go PruneCache(dir, DefaultThumbCacheMaxBytes)
}

// sweptDirs 记录已经清扫过的缓存根目录，避免同一进程重复起清扫协程。
var (
	sweptMu   sync.Mutex
	sweptDirs = map[string]struct{}{}
)

// sweepThumbsOnce 对同一目录只启动一次后台清扫。
//
// 输入：dir 缓存根目录
// 输出：无
// 预期：NewHandler 被多次调用（测试、重建 handler）也只扫一次
func sweepThumbsOnce(dir string) {
	sweptMu.Lock()
	if _, done := sweptDirs[dir]; done {
		sweptMu.Unlock()
		return
	}
	sweptDirs[dir] = struct{}{}
	sweptMu.Unlock()
	go func() {
		SweepFlatLegacy(dir, 24*time.Hour)
		PruneCache(dir, DefaultThumbCacheMaxBytes)
	}()
}

// SweepFlatLegacy 清理旧版 flat 布局的残留文件。
//
// 旧版本把缓存文件直接放在 thumbs 根目录，新布局按卷分目录；
// 启动时扫一次，删除根目录下超过 maxAge 的普通文件。
// 输入：dir 缓存根目录；maxAge 文件年龄上限
// 输出：清理掉的文件数
// 预期：子目录不动；目录不存在视为无残留
func SweepFlatLegacy(dir string, maxAge time.Duration) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			n++
		}
	}
	return n
}
