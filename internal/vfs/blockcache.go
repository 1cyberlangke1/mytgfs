package vfs

// 读块缓存：全进程所有卷共享同一份远端块。
//
// 输入：块键（卷作用域 + 节点消息号 + 起始偏移/块下标）与块数据
// 输出：命中时直接返回字节切片
// 预期：媒体按窗口反复读取时不重复下载同一块；容量按字节封顶 LRU 淘汰，
// 闲置超过上限的块顺手回收；不同卷相同消息号靠 scope 隔离绝不串话

import (
	"container/list"
	"strconv"
	"sync"
	"time"
)

// blockCacheBytes 是全进程共享的读块缓存上限。
// 取 32MiB：够流畅播放与拖动，同时常驻内存可控。
const blockCacheBytes = 32 << 20

// blockCacheMaxIdle 是闲置块的默认存活上限：超过 5 分钟未访问即淘汰。
const blockCacheMaxIdle = 5 * time.Minute

// blockKey 唯一定位一个读块。
//
// scope 是 FileSystem 实例的唯一作用域号：不同卷收到的消息号可能重复，
// 靠 scope 隔离后绝不冲突，也无需等外部 SetVolume 时机；
// id 用节点消息号：覆盖写会产生新消息号，因此同一 id 的内容不会变；
// offset 是块的起始字节偏移，index 是「偏移 / 块大小」，length 是这一块的字节数；
// 即使媒体流与普通下载采用不同块大小，offset + length 也严格区分不同区间。
type blockKey struct {
	scope  uint64
	id     int
	offset int64
	index  int64
	length int
}

// formatBlockSFKey 使用栈缓冲拼接单飞键，消除读热路径上 fmt.Sprintf 的装箱分配。
func formatBlockSFKey(key blockKey) string {
	var buf [128]byte
	b := strconv.AppendUint(buf[:0], key.scope, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(key.id), 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, key.offset, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, key.index, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(key.length), 10)
	return string(b)
}

type blockEntry struct {
	key      blockKey
	buf      []byte
	lastUsed time.Time
}

// blockCache 是按字节数封顶的 LRU。
type blockCache struct {
	mu    sync.Mutex
	max   int
	used  int
	ll    *list.List
	items map[blockKey]*list.Element
	// now 是时钟注入点；nil 时用 time.Now，测试可注入假时钟
	now func() time.Time
	// maxIdle 是闲置时长上限；<=0 时用 blockCacheMaxIdle
	maxIdle time.Duration
}

// sharedCache 是全进程共享的默认读块缓存，所有卷共用这一份。
var sharedCache = newBlockCache(blockCacheBytes)

// sharedBlockCache 返回全进程共享的默认缓存。
//
// 输入：无
// 输出：*blockCache
// 预期：始终是同一实例，总量受 blockCacheBytes 封顶
func sharedBlockCache() *blockCache { return sharedCache }

// EvictIdleBlocks 淘汰全进程共享读块缓存中闲置超过 maxIdle 的块。
//
// 输入：maxIdle 闲置上限；<=0 时使用默认闲置上限（5 分钟）
// 输出：无
// 预期：供桌面/安卓/服务端在空闲或切后台时主动回收堆内存
func EvictIdleBlocks(maxIdle time.Duration) {
	sharedCache.EvictIdle(maxIdle)
}

// ClearBlockCache 清空全进程共享读块缓存，立即释放全部缓存块内存。
//
// 输入：无
// 输出：无
// 预期：供低内存告警、切后台或进程空闲时主动回收 32MiB 读块缓存
func ClearBlockCache() {
	sharedCache.Clear()
}

// newBlockCache 创建缓存。
//
// 输入：max 字节上限，<=0 时用 blockCacheBytes
// 输出：可并发使用的 *blockCache
// 预期：单测直接调用本函数可得到独立可控的缓存，不碰全进程共享份
func newBlockCache(max int) *blockCache {
	if max <= 0 {
		max = blockCacheBytes
	}
	return &blockCache{
		max:     max,
		ll:      list.New(),
		items:   make(map[blockKey]*list.Element),
		now:     time.Now,
		maxIdle: blockCacheMaxIdle,
	}
}

// clock 取当前时刻（注入的假时钟优先）。
func (c *blockCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// idleLimit 返回闲置上限，配置缺失时用默认值。
func (c *blockCache) idleLimit() time.Duration {
	if c.maxIdle > 0 {
		return c.maxIdle
	}
	return blockCacheMaxIdle
}

// evictIdleLocked 从 LRU 尾部向前淘汰闲置块，复杂度 O(淘汰数)。
//
// 输入：now 当前时刻；maxIdle 闲置上限（必须 >0）；调用方须持有 mu
// 输出：无
// 预期：尾部第一个未达到闲置上限的块出现即停，不全表扫描
func (c *blockCache) evictIdleLocked(now time.Time, maxIdle time.Duration) {
	if maxIdle <= 0 {
		return
	}
	for {
		el := c.ll.Back()
		if el == nil {
			return
		}
		e := el.Value.(*blockEntry)
		if now.Sub(e.lastUsed) < maxIdle {
			return
		}
		c.ll.Remove(el)
		delete(c.items, e.key)
		c.used -= len(e.buf)
	}
}

// EvictIdle 淘汰全部达到闲置上限的尾部块。
//
// 输入：maxIdle 闲置上限；<=0 时用缓存配置的上限
// 输出：无
// 预期：供测试注入时钟后显式触发，也可由外部周期清理调用
func (c *blockCache) EvictIdle(maxIdle time.Duration) {
	if maxIdle <= 0 {
		maxIdle = c.idleLimit()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictIdleLocked(c.clock(), maxIdle)
}

// Clear 清空全部缓存块并归零占用统计。
func (c *blockCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	clear(c.items)
	c.used = 0
}

// Get 取一块。
//
// 输入：key
// 输出：块数据与是否命中
// 预期：命中就刷新访问时刻并返回缓存块，顺手淘汰尾部闲置块；
// 块长比请求的短也算命中，读取方会在需要更多字节时自己重新取块
func (c *blockCache) Get(key blockKey) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	el, ok := c.items[key]
	if !ok {
		c.evictIdleLocked(now, c.idleLimit())
		return nil, false
	}
	e := el.Value.(*blockEntry)
	e.lastUsed = now
	c.ll.MoveToFront(el)
	c.evictIdleLocked(now, c.idleLimit())
	return e.buf, true
}

// Put 存一块，并淘汰超限与闲置块。
//
// 输入：key；buf 块数据（调用方之后不应再修改）
// 输出：无
// 预期：占用始终不超过上限；存入时刻记为最近访问，顺手淘汰尾部闲置块
func (c *blockCache) Put(key blockKey, buf []byte) {
	if len(buf) == 0 || len(buf) > c.max {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if el, ok := c.items[key]; ok {
		e := el.Value.(*blockEntry)
		c.used -= len(e.buf)
		e.buf = buf
		e.lastUsed = now
		c.used += len(buf)
		c.ll.MoveToFront(el)
	} else {
		c.items[key] = c.ll.PushFront(&blockEntry{key: key, buf: buf, lastUsed: now})
		c.used += len(buf)
	}
	c.evictIdleLocked(now, c.idleLimit())
	for c.used > c.max {
		el := c.ll.Back()
		if el == nil {
			break
		}
		e := el.Value.(*blockEntry)
		c.ll.Remove(el)
		delete(c.items, e.key)
		c.used -= len(e.buf)
	}
}

// dropWhere 按谓词批量丢弃块（调用方决定粒度）。
func (c *blockCache) dropWhere(match func(blockKey) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, el := range c.items {
		if !match(key) {
			continue
		}
		e := el.Value.(*blockEntry)
		c.ll.Remove(el)
		delete(c.items, key)
		c.used -= len(e.buf)
	}
}

// Drop 丢掉一个节点的全部块（不限作用域，兼容旧调用）。
//
// 输入：id 节点消息号
// 输出：无
// 预期：删除文件后不必等淘汰就把内存还回来
func (c *blockCache) Drop(id int) {
	c.dropWhere(func(k blockKey) bool { return k.id == id })
}

// DropNode 丢掉指定卷内一个节点的全部块。
//
// 输入：scope 卷作用域号；id 节点消息号
// 输出：无
// 预期：只影响本卷的块，不误删其他卷同消息号的块
func (c *blockCache) DropNode(scope uint64, id int) {
	c.dropWhere(func(k blockKey) bool { return k.scope == scope && k.id == id })
}

// DropScope 丢掉指定卷作用域的全部块。
//
// 输入：scope 卷作用域号
// 输出：无
// 预期：卷关闭时立即归还该卷占用的块内存，其他卷不受影响
func (c *blockCache) DropScope(scope uint64) {
	c.dropWhere(func(k blockKey) bool { return k.scope == scope })
}

// Len 返回当前缓存的块数与占用字节数，仅用于测试与诊断。
func (c *blockCache) Len() (blocks int, bytes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items), c.used
}
