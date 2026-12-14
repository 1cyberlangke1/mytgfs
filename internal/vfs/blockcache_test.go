package vfs

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestBlockCacheHit 验证同一块第二次读取命中缓存。
//
// 输入：同一 key 存一次再取一次
// 输出：拿到相同内容，块数/字节数只算一份
// 预期：命中不会增加占用
func TestBlockCacheHit(t *testing.T) {
	c := newBlockCache(1 << 20)
	key := blockKey{id: 7, index: 0, length: 3}
	c.Put(key, []byte("abc"))

	got, ok := c.Get(key)
	if !ok || string(got) != "abc" {
		t.Fatalf("Get = %q, %v; want abc, true", got, ok)
	}
	blocks, bytes := c.Len()
	if blocks != 1 || bytes != 3 {
		t.Fatalf("Len = %d,%d; want 1,3", blocks, bytes)
	}
}

// TestBlockCachePartialBlock 验证短块也算命中。
//
// 输入：存 3 字节（文件尾块）
// 输出：命中且原样返回
// 预期：尾块本来就不满一个块长，读取方按实际字节消费
func TestBlockCachePartialBlock(t *testing.T) {
	c := newBlockCache(1 << 20)
	key := blockKey{id: 1, index: 2, length: 3}
	c.Put(key, []byte("abc"))

	got, ok := c.Get(key)
	if !ok || string(got) != "abc" {
		t.Fatalf("Get = %q, %v; want abc, true", got, ok)
	}
}

// TestBlockCacheEvict 验证超出字节上限时淘汰最旧块。
//
// 输入：上限 2 块，依次存 3 块
// 输出：第一块被淘汰，后两块可读
// 预期：占用始终不超过上限
func TestBlockCacheEvict(t *testing.T) {
	c := newBlockCache(4)
	c.Put(blockKey{id: 1, index: 0, length: 2}, []byte("aa"))
	c.Put(blockKey{id: 1, index: 1, length: 2}, []byte("bb"))
	c.Put(blockKey{id: 1, index: 2, length: 2}, []byte("cc"))

	if _, ok := c.Get(blockKey{id: 1, index: 0, length: 2}); ok {
		t.Fatal("最旧块未被淘汰")
	}
	for _, idx := range []int64{1, 2} {
		if _, ok := c.Get(blockKey{id: 1, index: idx, length: 2}); !ok {
			t.Fatalf("块 %d 应当还在", idx)
		}
	}
	if blocks, bytes := c.Len(); blocks != 2 || bytes != 4 {
		t.Fatalf("Len = %d,%d; want 2,4", blocks, bytes)
	}
}

// TestBlockCacheDrop 验证按节点丢弃块。
//
// 输入：两个节点各一块，丢弃其中一个
// 输出：目标节点的块消失，另一个保留
// 预期：删除文件后不必等淘汰就释放内存
func TestBlockCacheDrop(t *testing.T) {
	c := newBlockCache(1 << 20)
	c.Put(blockKey{id: 1, index: 0, length: 2}, []byte("aa"))
	c.Put(blockKey{id: 2, index: 0, length: 2}, []byte("bb"))

	c.Drop(1)

	if _, ok := c.Get(blockKey{id: 1, index: 0, length: 2}); ok {
		t.Fatal("节点 1 的块未丢弃")
	}
	if _, ok := c.Get(blockKey{id: 2, index: 0, length: 2}); !ok {
		t.Fatal("节点 2 的块被误删")
	}
	if blocks, bytes := c.Len(); blocks != 1 || bytes != 2 {
		t.Fatalf("Len = %d,%d; want 1,2", blocks, bytes)
	}
}

// TestBlockCacheTooLarge 验证超过上限的单块直接不缓存。
//
// 输入：上限 4 字节，存 8 字节
// 输出：不命中且占用为 0
// 预期：避免一个超大块把整个缓存挤空
func TestBlockCacheTooLarge(t *testing.T) {
	c := newBlockCache(4)
	c.Put(blockKey{id: 1, index: 0, length: 8}, []byte("12345678"))

	if blocks, bytes := c.Len(); blocks != 0 || bytes != 0 {
		t.Fatalf("Len = %d,%d; want 0,0", blocks, bytes)
	}
}

// TestBlockCacheSharedAcrossHandles 验证两个句柄读同一块只访问远端一次。
//
// 输入：同一文件先后开两个只读句柄，各读首字节
// 输出：ReadRange 只被调用一次（长度为块长）
// 预期：每个 /api/file 窗口都会新开句柄，块缓存不能挂在句柄上，
// 否则同一段数据会被反复从 Telegram 下载
func TestBlockCacheSharedAcrossHandles(t *testing.T) {
	fsys, st, cleanup := newTestFS(t)
	defer cleanup()

	putFile(t, fsys, "/shared.bin", strings.Repeat("y", 64))
	// fakeStore 按 readData 原样返回；给它一个满块长度，模拟真实 ReadRange
	st.readData = []byte(strings.Repeat("x", 16))
	fsys.SetChunk(16)

	for i := 0; i < 2; i++ {
		f, err := fsys.OpenFile(t.Context(), "/shared.bin", os.O_RDONLY, 0)
		if err != nil {
			t.Fatalf("第 %d 次打开: %v", i+1, err)
		}
		buf := make([]byte, 1)
		if _, err := f.Read(buf); err != nil {
			_ = f.Close()
			t.Fatalf("第 %d 次读取: %v", i+1, err)
		}
		// fakeStore 每次返回同一份 readData，这里只校验拿到了首字节
		if len(st.readData) == 0 || buf[0] != st.readData[0] {
			_ = f.Close()
			t.Fatalf("第 %d 次读到 %q，期望 %q", i+1, buf[0], st.readData[0])
		}
		if err := f.Close(); err != nil {
			t.Fatalf("第 %d 次关闭: %v", i+1, err)
		}
	}

	if len(st.readLens) != 1 || st.readLens[0] != 16 {
		t.Fatalf("ReadRange 调用 = %v，期望 [16]", st.readLens)
	}

	// 换一块仍要访问远端：缓存只省重复读，不能把整个文件都当已缓存
	f, err := fsys.OpenFile(t.Context(), "/shared.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Seek(20, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if len(st.readLens) != 2 {
		t.Fatalf("ReadRange 调用 = %v，期望换块时再请求一次", st.readLens)
	}
}

// fakeClock 是块缓存测试的可控时钟。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
}

// TestBlockCacheScopeIsolationAndSharedLimit 验证多卷共享上限与 scope 隔离。
//
// 输入：同一缓存上限 4 字节，两卷同消息号同块下标各存一块，再存第三块
// 输出：同号异卷内容互不串话；第三块存入后总量仍为 4 字节 2 块
// 预期：共享一份缓存封顶，scope 让不同卷的相同消息号绝不冲突
func TestBlockCacheScopeIsolationAndSharedLimit(t *testing.T) {
	c := newBlockCache(4)
	c.Put(blockKey{scope: 1, id: 1, index: 0, length: 2}, []byte("aa"))
	c.Put(blockKey{scope: 2, id: 1, index: 0, length: 2}, []byte("bb"))

	if got, ok := c.Get(blockKey{scope: 1, id: 1, index: 0, length: 2}); !ok || string(got) != "aa" {
		t.Fatalf("卷1取块 = %q,%v; want aa,true", got, ok)
	}
	if got, ok := c.Get(blockKey{scope: 2, id: 1, index: 0, length: 2}); !ok || string(got) != "bb" {
		t.Fatalf("卷2取块 = %q,%v; want bb,true", got, ok)
	}

	// 共享上限只有 4 字节：再存一块必然挤掉最旧的一块，总量不超限
	c.Put(blockKey{scope: 1, id: 1, index: 1, length: 2}, []byte("cc"))
	if blocks, bytes := c.Len(); blocks != 2 || bytes != 4 {
		t.Fatalf("Len = %d,%d; want 2,4", blocks, bytes)
	}
}

// TestBlockCacheSharedDefaultInstance 验证多个 FileSystem 共用一份默认缓存且作用域互不相同。
//
// 输入：两个独立 newTestFS 出来的卷
// 输出：缓存指针相同、上限 32MiB、scope 非零且互不相同
// 预期：全进程只常驻一份有界缓存，不再每卷各建一份
func TestBlockCacheSharedDefaultInstance(t *testing.T) {
	a, _, cleanupA := newTestFS(t)
	defer cleanupA()
	b, _, cleanupB := newTestFS(t)
	defer cleanupB()

	if a.cacheScope == 0 || b.cacheScope == 0 || a.cacheScope == b.cacheScope {
		t.Fatalf("scope = %d,%d; want 非零且互不相同", a.cacheScope, b.cacheScope)
	}
	if a.readCache() != b.readCache() {
		t.Fatal("默认缓存不是全进程共享的同一份")
	}
	if a.readCache().max != 32<<20 || blockCacheBytes != 32<<20 {
		t.Fatalf("共享上限 = %d; want %d", a.readCache().max, 32<<20)
	}
}

// TestBlockCacheIdleEvictionOnPut 验证闲置超时块在下一次 Put 时被淘汰。
//
// 输入：假时钟下存旧块，推进 10 分钟后再存新块
// 输出：旧块消失、新块命中
// 预期：看完视频后旧块不会常驻到进程结束，淘汰只扫 LRU 尾部
func TestBlockCacheIdleEvictionOnPut(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	c := newBlockCache(1 << 20)
	c.now = clk.now
	old := blockKey{scope: 1, id: 1, index: 0, length: 2}
	fresh := blockKey{scope: 1, id: 2, index: 0, length: 2}
	c.Put(old, []byte("aa"))

	clk.advance(10 * time.Minute)
	c.Put(fresh, []byte("bb"))

	if _, ok := c.Get(old); ok {
		t.Fatal("超过 5 分钟未访问的块应被淘汰")
	}
	if _, ok := c.Get(fresh); !ok {
		t.Fatal("刚存入的块不应被闲置淘汰")
	}
}

// TestBlockCacheEvictIdleExplicit 验证显式 EvictIdle 与 Get 刷新存活。
//
// 输入：存两块，推进 4 分钟后 Get 其中一块，再推进 2 分钟调用 EvictIdle(5m)
// 输出：被刷新的块保留，未刷新的被淘汰
// 预期：闲置按最后访问时刻计算，刚读过的块不会被误删
func TestBlockCacheEvictIdleExplicit(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	c := newBlockCache(1 << 20)
	c.now = clk.now
	hot := blockKey{scope: 1, id: 1, index: 0, length: 2}
	cold := blockKey{scope: 1, id: 2, index: 0, length: 2}
	c.Put(cold, []byte("aa"))
	c.Put(hot, []byte("bb"))

	clk.advance(4 * time.Minute)
	if _, ok := c.Get(hot); !ok {
		t.Fatal("4 分钟内的块应命中")
	}
	clk.advance(2 * time.Minute)
	c.EvictIdle(5 * time.Minute)

	if _, ok := c.Get(cold); ok {
		t.Fatal("6 分钟未访问的块应被 EvictIdle 淘汰")
	}
	if _, ok := c.Get(hot); !ok {
		t.Fatal("2 分钟前刚访问的块应保留")
	}
}

// TestBlockCacheDropScope 验证按作用域整卷清理。
//
// 输入：两卷各存块（卷1 两块、卷2 一块），DropScope 卷1
// 输出：卷1 的块全消失，卷2 保留
// 预期：卷关闭时立即归还该卷内存且不误伤其他卷
func TestBlockCacheDropScope(t *testing.T) {
	c := newBlockCache(1 << 20)
	c.Put(blockKey{scope: 1, id: 1, index: 0, length: 2}, []byte("aa"))
	c.Put(blockKey{scope: 1, id: 2, index: 0, length: 2}, []byte("bb"))
	c.Put(blockKey{scope: 2, id: 1, index: 0, length: 2}, []byte("cc"))

	c.DropScope(1)

	if blocks, bytes := c.Len(); blocks != 1 || bytes != 2 {
		t.Fatalf("Len = %d,%d; want 1,2", blocks, bytes)
	}
	if _, ok := c.Get(blockKey{scope: 2, id: 1, index: 0, length: 2}); !ok {
		t.Fatal("其他卷的块被误删")
	}
}

// TestFileSystemCloseDropsCacheScope 验证 FileSystem.Close 归还本卷缓存块。
//
// 输入：卷实例注入独立缓存并预存本卷一块、他卷一块，调用 Close
// 输出：本卷块消失，他卷块保留
// 预期：关卷即释放，不必等容量淘汰或进程退出
func TestFileSystemCloseDropsCacheScope(t *testing.T) {
	fsys, _, cleanup := newTestFS(t)
	defer cleanup()
	fsys.cache = newBlockCache(1 << 20)
	own := blockKey{scope: fsys.cacheScope, id: 9, index: 0, length: 2}
	other := blockKey{scope: fsys.cacheScope + 1000, id: 9, index: 0, length: 2}
	fsys.cache.Put(own, []byte("aa"))
	fsys.cache.Put(other, []byte("bb"))

	fsys.Close()

	if _, ok := fsys.cache.Get(own); ok {
		t.Fatal("Close 后本卷块应被清理")
	}
	if _, ok := fsys.cache.Get(other); !ok {
		t.Fatal("Close 不应清理其他卷的块")
	}
}
