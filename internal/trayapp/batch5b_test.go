package trayapp

// Batch 5 跨包接线收口红->绿 TDD 单测：
//   - reconcile 构造 TelegramChannelDiffer 时注入 app.NewChannelCache(tv.idx)
//   - pruneIdleCaches 默认钩子调用 vfs.EvictIdleBlocks(2 * time.Minute)

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mytgfs/internal/index"
)

// TestNewChannelDifferInjectsChannelCache 验证 TelegramChannelDiffer 注入了基于卷索引的 ChannelCache。
func TestNewChannelDifferInjectsChannelCache(t *testing.T) {
	idx, err := index.Open(filepath.Join(t.TempDir(), "vol.db"))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	defer idx.Close()

	differ := newChannelDiffer(nil, -1001234567890, idx)
	if differ.Cache == nil {
		t.Fatal("TelegramChannelDiffer.Cache 不应为 nil")
	}

	ctx := context.Background()
	if err := differ.Cache.SaveAccessHash(ctx, 1234567890, 99887766); err != nil {
		t.Fatalf("SaveAccessHash: %v", err)
	}
	got, ok, err := differ.Cache.LoadAccessHash(ctx, 1234567890)
	if err != nil || !ok || got != 99887766 {
		t.Fatalf("LoadAccessHash = (%d, %v, %v), want (99887766, true, nil)", got, ok, err)
	}
}

// TestPruneIdleCachesCallsVFSEvictIdleBlocks 验证空闲/退后台回收钩子默认触发 vfs.EvictIdleBlocks(2m)。
func TestPruneIdleCachesCallsVFSEvictIdleBlocks(t *testing.T) {
	orig := evictVFSIdleBlocks
	t.Cleanup(func() { evictVFSIdleBlocks = orig })

	var called int
	var gotDur time.Duration
	evictVFSIdleBlocks = func(d time.Duration) {
		called++
		gotDur = d
	}

	rt := &trayRuntime{}
	rt.pruneIdleCaches()
	if called != 1 || gotDur != 2*time.Minute {
		t.Fatalf("evictVFSIdleBlocks called=%d dur=%v, want called=1 dur=2m", called, gotDur)
	}
}
