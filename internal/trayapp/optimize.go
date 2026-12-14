package trayapp

// 托盘常驻优化的纯逻辑：配置指纹、隐藏窗口推送门控、采样间隔与浏览器参数合并。
// 输入/输出/预期行为见各函数注释；这里不碰 Wails 对象，方便单测。

import (
	"os"
	"strings"
	"sync/atomic"
	"time"

	"mytgfs/internal/vfs"
)

// fileSig 是配置文件的变更指纹：修改时间（纳秒）+ 大小。
//
// 输入：无
// 输出：结构体值，可直接用 == 比较
// 预期：两次 stat 之间文件没被写过则相等；任意一次写入通常至少改变其一
type fileSig struct {
	modTimeNano int64
	size        int64
}

// statFileSig 读取 path 的变更指纹。
//
// 输入：path 文件路径
// 输出：指纹；stat 失败时返回 error
// 预期：不读文件内容，只取元数据，开销远小于重新解析配置
func statFileSig(path string) (fileSig, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileSig{}, err
	}
	return fileSig{modTimeNano: info.ModTime().UnixNano(), size: info.Size()}, nil
}

// shouldSkipTimedReconcile 判断定时期对账能否跳过。
//
// 输入：loaded 上次是否成功加载过配置；statOK 本轮 stat 是否成功；
// prev 上次加载时的指纹；cur 本轮指纹；allMounted 已启用卷是否都已挂载
// 输出：true 表示跳过（不读盘、不推送）
// 预期：只有「加载过 + 指纹未变 + 卷都挂齐」时才跳；任一不满足都要走完整对账；
// 显式触发（建卷/删卷/挂载）不经过这里，始终强制对账
func shouldSkipTimedReconcile(loaded, statOK bool, prev, cur fileSig, allMounted bool) bool {
	return loaded && statOK && prev == cur && allMounted
}

// gateEmit 判断一次推送能否立刻 Emit 给窗口。
//
// 输入：visible 主窗口是否可见；dirty 隐藏期脏标记
// 输出：true 表示可见、可以 Emit；false 表示已隐藏，只记脏标记
// 预期：隐藏时不调用 Event.Emit，避免 WebView2 在后台不断 eval 堆积；
// 窗口重新显示时由 gateOnShow 补推一次
func gateEmit(visible, dirty *atomic.Bool) bool {
	if visible.Load() {
		return true
	}
	dirty.Store(true)
	return false
}

// gateOnShow 在窗口显示时翻转可见状态并消费脏标记。
//
// 输入：visible 主窗口是否可见；dirty 隐藏期脏标记
// 输出：true 表示显示前有积压推送，调用方应补推一次状态
// 预期：先置可见再清脏，补推时 gateEmit 放行；无积压时不推，避免空唤醒
func gateOnShow(visible, dirty *atomic.Bool) bool {
	visible.Store(true)
	return dirty.Swap(false)
}

// 托盘悬浮提示的采样间隔：有活跃传输时密采样，空闲时稀采样。
const (
	tooltipActiveInterval = time.Second
	tooltipIdleInterval   = 10 * time.Second
)

// tooltipInterval 返回悬浮提示下一轮采样间隔。
//
// 输入：active 当前是否有活跃上传或下载
// 输出：活跃 1 秒、空闲 10 秒
// 预期：空闲时大幅减少唤醒与锁竞争，活跃时速度显示保持 1 秒粒度
func tooltipInterval(active bool) time.Duration {
	if active {
		return tooltipActiveInterval
	}
	return tooltipIdleInterval
}

// webview2DiskCacheArg 是 Windows WebView2 磁盘缓存封顶参数（32 MiB）。
const webview2DiskCacheArg = "--disk-cache-size=33554432"

// mergeWindowsBrowserArgs 把缓存封顶参数与额外参数合并。
//
// 输入：extra 额外浏览器参数（可能含空格、空串或重复项）
// 输出：封顶参数在首位的参数列表，其余为去重后的额外参数
// 预期：不破坏现有 e2e 远程调试参数；空串与纯空白丢弃，重复项只保留一次
func mergeWindowsBrowserArgs(extra []string) []string {
	out := []string{webview2DiskCacheArg}
	seen := map[string]bool{webview2DiskCacheArg: true}
	for _, arg := range extra {
		arg = strings.TrimSpace(arg)
		if arg == "" || seen[arg] {
			continue
		}
		seen[arg] = true
		out = append(out, arg)
	}
	return out
}

// idleCachePruner / idleCacheEvictor / cacheClearer 兼容 vfs.FileSystem 的空闲块缓存回收接口。
type idleCachePruner interface {
	PruneIdleCache()
}

type idleCacheEvictor interface {
	EvictIdle()
}

type cacheClearer interface {
	ClearCache()
}

// pruneFSIdleCache 若卷文件系统实现了空闲块缓存回收方法，则触发一次回收。
func pruneFSIdleCache(fsys any) bool {
	if fsys == nil {
		return false
	}
	switch v := fsys.(type) {
	case idleCachePruner:
		v.PruneIdleCache()
		return true
	case idleCacheEvictor:
		v.EvictIdle()
		return true
	case cacheClearer:
		v.ClearCache()
		return true
	default:
		return false
	}
}

// idleBlockMaxAge 是退后台或窗口隐藏时淘汰 VFS 共享读块缓存的闲置阈值。
const idleBlockMaxAge = 2 * time.Minute

// evictVFSIdleBlocks 默认指向 vfs.EvictIdleBlocks，便于单测验证调用参数。
var evictVFSIdleBlocks = vfs.EvictIdleBlocks

// defaultIdlePrune 是空闲/退后台回收钩子的默认实现：淘汰 VFS 共享块缓存中的闲置块。
func defaultIdlePrune() {
	evictVFSIdleBlocks(idleBlockMaxAge)
}
