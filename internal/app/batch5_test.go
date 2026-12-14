package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/tgerr"

	"mytgfs/internal/channel"
	"mytgfs/internal/config"
)

// TestAppChannelsTTLCacheSingleflightAndFresh 验证 App.Channels 的 30s 短 TTL 缓存、
// 并发 singleflight 合并与 ChannelsFresh 强制刷新绕过。
func TestAppChannelsTTLCacheSingleflightAndFresh(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var calls atomic.Int32
	gate := make(chan struct{})

	a := New(config.Config{}, Options{})
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	a.fetchChannels = func(ctx context.Context) ([]channel.Item, error) {
		n := calls.Add(1)
		if n == 1 {
			<-gate
		}
		return []channel.Item{{ID: int64(n), Title: "ch"}}, nil
	}

	// 1. 并发冷启动：singleflight 合并为 1 次回源
	const concurrency = 4
	var wg sync.WaitGroup
	errs := make(chan error, concurrency)
	for range concurrency {
		wg.Go(func() {
			items, err := a.Channels(t.Context())
			if err != nil {
				errs <- err
				return
			}
			if len(items) != 1 || items[0].ID != 1 {
				errs <- context.DeadlineExceeded
			}
		})
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("并发首次拉取应合并为 1 次，实际 %d 次", got)
	}

	// 2. 30s TTL 内再次调用：命中缓存，不回源
	mu.Lock()
	now = now.Add(20 * time.Second)
	mu.Unlock()
	if _, err := a.Channels(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("TTL 内不应回源，实际 %d 次", got)
	}

	// 3. ChannelsFresh 绕过 TTL 缓存强制刷新
	items, err := a.ChannelsFresh(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != 2 {
		t.Fatalf("ChannelsFresh = %+v, %v", items, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("ChannelsFresh 应触发第 2 次回源，实际 %d 次", got)
	}

	// 4. 超过 30s TTL 过期后重新回源
	mu.Lock()
	now = now.Add(31 * time.Second)
	mu.Unlock()
	items, err = a.Channels(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != 3 {
		t.Fatalf("TTL 过期后应回源新数据: %+v, %v", items, err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("TTL 过期后应为第 3 次回源，实际 %d 次", got)
	}
}

// TestAppBotUsernameCacheReuse 验证 App.botUsername 与 CoverProvider.grantBot 优先复用缓存，
// 避免重复起 withBotAPI 或重复调 store.BotUsername。
func TestAppBotUsernameCacheReuse(t *testing.T) {
	var fetchCalls atomic.Int32
	a := New(config.Config{}, Options{})
	a.fetchBotUser = func(context.Context) (string, error) {
		fetchCalls.Add(1)
		return "@cached_bot", nil
	}

	u1, err := a.botUsername(t.Context())
	if err != nil || u1 != "cached_bot" {
		t.Fatalf("botUsername #1 = %q, %v", u1, err)
	}
	u2, err := a.botUsername(t.Context())
	if err != nil || u2 != "cached_bot" {
		t.Fatalf("botUsername #2 = %q, %v", u2, err)
	}
	if got := fetchCalls.Load(); got != 1 {
		t.Fatalf("botUsername 应只触发 1 次底层获取，实际 %d 次", got)
	}

	// CoverProvider 补权时优先使用 App 缓存的 bot 用户名，不调 store.BotUsername
	st := &fakeCoverStore{
		setTitleErrs: []error{tgerr.New(400, "CHAT_ADMIN_REQUIRED"), nil},
		botErr:       context.DeadlineExceeded, // 若误调 store.BotUsername 会报错
	}
	var grantedBot string
	p := &CoverProvider{
		lookup: func(name string) (coverVolume, bool) {
			return coverVolume{store: st, chatID: 42}, name == "demo"
		},
		grant: func(_ context.Context, _ int64, _ int64, bot string) error {
			grantedBot = bot
			return nil
		},
		cachedBot:   a.CachedBotUsername,
		rememberBot: a.RememberBotUsername,
		cache:       make(map[int64]coverEntry),
	}
	if err := p.SetTitle(t.Context(), "demo", "新名称"); err != nil {
		t.Fatalf("SetTitle 应复用缓存的 bot username 完成补权: %v", err)
	}
	if grantedBot != "cached_bot" {
		t.Fatalf("补权 bot = %q，期望 cached_bot", grantedBot)
	}
}

// TestCoverProviderSkipsVerifyLaterWhenAutoSyncOn 验证自动同步开启时，
// 磁盘封面缓存命中跳过冷启动无条件 verifyLater 回源。
func TestCoverProviderSkipsVerifyLaterWhenAutoSyncOn(t *testing.T) {
	cacheDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cacheDir, "cover-42-100.jpg"), []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	var versionCalls atomic.Int32
	st := &atomicVersionStore{
		fakeCoverStore: fakeCoverStore{version: "200", data: []byte("fresh")},
		versionCalls:   &versionCalls,
	}

	p := &CoverProvider{
		lookup: func(name string) (coverVolume, bool) {
			return coverVolume{store: st, chatID: 42}, name == "demo"
		},
		autoSync: func() bool { return true },
		cacheDir: cacheDir,
		cache:    make(map[int64]coverEntry),
	}
	data, ver, err := p.CoverImage(t.Context(), "demo")
	if err != nil || ver != "100" || string(data) != "disk" {
		t.Fatalf("CoverImage = %q, %q, %v", data, ver, err)
	}
	time.Sleep(40 * time.Millisecond)
	if got := versionCalls.Load(); got != 0 {
		t.Fatalf("自动同步开启时磁盘命中不应触发 verifyLater 回源，实际 CoverVersion %d 次", got)
	}
}

type atomicVersionStore struct {
	fakeCoverStore
	versionCalls *atomic.Int32
}

func (s *atomicVersionStore) CoverVersion(context.Context) (string, error) {
	s.versionCalls.Add(1)
	return s.version, s.err
}
