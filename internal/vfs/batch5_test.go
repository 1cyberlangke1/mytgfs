package vfs

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mytgfs/internal/index"
	"mytgfs/internal/telegramstore"
)

func openBatch5VFSIndex(t *testing.T) *index.Index {
	t.Helper()
	idx, err := index.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

type rangedRead struct {
	offset int64
	length int
}

// rangedStore 按真实 offset/length 切片返回字节，并记录每次 ReadRange 参数。
type rangedStore struct {
	*fakeStore
	mu      sync.Mutex
	content []byte
	reads   []rangedRead
}

func (s *rangedStore) ReadRange(_ context.Context, _ *telegramstore.Part, offset int64, length int, _ func(int64)) ([]byte, error) {
	s.mu.Lock()
	s.reads = append(s.reads, rangedRead{offset: offset, length: length})
	s.mu.Unlock()
	if offset >= int64(len(s.content)) {
		return nil, nil
	}
	end := min(offset+int64(length), int64(len(s.content)))
	out := make([]byte, end-offset)
	copy(out, s.content[offset:end])
	return out, nil
}

// TestBypassCacheReusesHitAndDoesNotPolluteCache 验证 BypassCache 读命中缓存直接复用，
// 未命中直接读远端且不回填 sharedCache。
func TestBypassCacheReusesHitAndDoesNotPolluteCache(t *testing.T) {
	const chunk = 4
	content := []byte("0123456789ab") // 3 个 4B 块
	st := &rangedStore{fakeStore: newFakeStore(), content: content}

	idx := openBatch5VFSIndex(t)
	if err := idx.PutNode(t.Context(), index.Node{
		ID: 10, Name: "hot.bin", Path: "/hot.bin", Size: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	fsys := New(t.Context(), idx, st, chunk, nil)
	fsys.cache = newBlockCache(1024)

	// 1. 普通读取预热第 0 块（0..4）进缓存
	f1, err := fsys.OpenFile(t.Context(), "/hot.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, chunk)
	if _, err := io.ReadFull(f1, head); err != nil {
		t.Fatal(err)
	}
	_ = f1.Close()
	if blocks, _ := fsys.cache.Len(); blocks != 1 {
		t.Fatalf("预热后缓存块数 = %d，期望 1", blocks)
	}
	readsBefore := len(st.reads)

	// 2. BypassCache 顺序读取整份文件：第 0 块应命中缓存，第 1/2 块回源但不写入缓存
	f2, err := fsys.OpenFile(t.Context(), "/hot.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	bc, ok := f2.(interface{ BypassCache() })
	if !ok {
		t.Fatal("打开的读句柄未实现 BypassCache()")
	}
	bc.BypassCache()
	got, err := io.ReadAll(f2)
	_ = f2.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("BypassCache 读取内容 = %q，期望 %q", got, content)
	}
	// 第 0 块命中缓存，只应对第 1 块与第 2 块发起 2 次 ReadRange
	if delta := len(st.reads) - readsBefore; delta != 2 {
		t.Fatalf("BypassCache 应命中第 0 块并仅拉取后 2 块，实际新增 ReadRange %d 次 (%+v)", delta, st.reads)
	}
	// 缓存里仍只有原本预热的第 0 块，未被污染
	if blocks, _ := fsys.cache.Len(); blocks != 1 {
		t.Fatalf("BypassCache 未命中块不应污染缓存，当前块数 = %d", blocks)
	}
}

// TestEvictIdleBlocksAndClearBlockCache 验证导出的 EvictIdleBlocks 与 ClearBlockCache 正确回收共享缓存。
func TestEvictIdleBlocksAndClearBlockCache(t *testing.T) {
	ClearBlockCache()
	origNow := sharedCache.now
	t.Cleanup(func() {
		sharedCache.mu.Lock()
		sharedCache.now = origNow
		sharedCache.mu.Unlock()
		ClearBlockCache()
	})

	var mu sync.Mutex
	cur := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	sharedCache.mu.Lock()
	sharedCache.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	sharedCache.mu.Unlock()

	kOld := blockKey{scope: 9001, id: 1, offset: 0, index: 0, length: 4}
	kNew := blockKey{scope: 9001, id: 2, offset: 0, index: 0, length: 4}
	sharedCache.Put(kOld, []byte("aaaa"))

	mu.Lock()
	cur = cur.Add(2 * time.Minute)
	mu.Unlock()
	sharedCache.Put(kNew, []byte("bbbb"))

	// 推进 1 分钟：kOld 闲置 3 分钟 >= 2 分钟应被淘汰，kNew 闲置 1 分钟应保留
	mu.Lock()
	cur = cur.Add(1 * time.Minute)
	mu.Unlock()
	EvictIdleBlocks(2 * time.Minute)

	if _, ok := sharedCache.Get(kOld); ok {
		t.Fatal("EvictIdleBlocks 应淘汰闲置超过 2 分钟的旧块")
	}
	if _, ok := sharedCache.Get(kNew); !ok {
		t.Fatal("EvictIdleBlocks 不应淘汰未达闲置上限的新块")
	}

	ClearBlockCache()
	if blocks, nbytes := sharedCache.Len(); blocks != 0 || nbytes != 0 {
		t.Fatalf("ClearBlockCache 后应归零，实际 blocks=%d bytes=%d", blocks, nbytes)
	}
}

// TestMarkStreamUsesSmallerBlockSize 验证 MarkStream 使用较小单块上限（2 MiB 且不超过默认块大小），
// 而普通顺序下载保持原 8 MiB。
func TestMarkStreamUsesSmallerBlockSize(t *testing.T) {
	const fileSize = 10 << 20 // 10 MiB
	const defaultChunk = 8 << 20
	st := &rangedStore{fakeStore: newFakeStore(), content: make([]byte, fileSize)}

	idx := openBatch5VFSIndex(t)
	if err := idx.PutNode(t.Context(), index.Node{
		ID: 20, Name: "movie.mp4", Path: "/movie.mp4", Size: fileSize,
	}); err != nil {
		t.Fatal(err)
	}
	fsys := New(t.Context(), idx, st, defaultChunk, nil)
	fsys.cache = newBlockCache(32 << 20)

	// 1. MarkStream 读 1 字节：应按 2 MiB 拉取，而非 8 MiB
	fStream, err := fsys.OpenFile(t.Context(), "/movie.mp4", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fStream.(interface{ MarkStream() }).MarkStream()
	buf := make([]byte, 16)
	if _, err := fStream.Read(buf); err != nil {
		t.Fatal(err)
	}
	_ = fStream.Close()
	if len(st.reads) != 1 || st.reads[0].length != int(streamBlockMaxBytes) {
		t.Fatalf("MarkStream 首块读取长度 = %+v，期望 %d", st.reads, streamBlockMaxBytes)
	}

	// 2. 普通顺序下载读 1 字节：保持原 8 MiB
	fNorm, err := fsys.OpenFile(t.Context(), "/movie.mp4", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fNorm.Read(buf); err != nil {
		t.Fatal(err)
	}
	_ = fNorm.Close()
	if len(st.reads) != 2 || st.reads[1].length != defaultChunk {
		t.Fatalf("普通顺序下载首块读取长度 = %+v，期望 %d", st.reads, defaultChunk)
	}

	// 3. 默认块大小小于 2 MiB（如 1 MiB）时，MarkStream 不超过默认块大小
	const smallChunk = 1 << 20
	fsys.chunk.Store(smallChunk)
	fSmall, err := fsys.OpenFile(t.Context(), "/movie.mp4", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fSmall.(interface{ MarkStream() }).MarkStream()
	if _, err := fSmall.Seek(4<<20, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := fSmall.Read(buf); err != nil {
		t.Fatal(err)
	}
	_ = fSmall.Close()
	if len(st.reads) != 3 || st.reads[2].length != smallChunk {
		t.Fatalf("默认块更小时 MarkStream 应不超过默认块大小: got=%+v want=%d", st.reads, smallChunk)
	}
}
