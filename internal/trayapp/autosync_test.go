package trayapp

// 自动增量同步的单测：用假差异源 + 假节点源，不连 Telegram。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mytgfs/internal/config"
	"mytgfs/internal/index"
	tgsync "mytgfs/internal/sync"
	"mytgfs/internal/telegramstore"
)

// fakeDiffer 首轮返回一条节点变更事件，之后返回空差异。
type fakeDiffer struct {
	mu     sync.Mutex
	calls  int
	onCall func()
}

func (f *fakeDiffer) ChannelDifference(_ context.Context, _, _ int) (tgsync.Difference, error) {
	f.mu.Lock()
	f.calls++
	c := f.calls
	cb := f.onCall
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	if c == 1 {
		return tgsync.Difference{Pts: 10, Final: true, Changed: []int{2}}, nil
	}
	return tgsync.Difference{Pts: 10, Final: true}, nil
}

// fakeNodes 是内存里的远端节点源：消息 2 是 /a.txt。
type fakeNodes struct{}

func (fakeNodes) FetchNodes(_ context.Context, ids []int) (map[int]telegramstore.NodeInfo, error) {
	out := map[int]telegramstore.NodeInfo{}
	for _, id := range ids {
		if id == 2 {
			out[id] = telegramstore.NodeInfo{
				MessageID: 2, Name: "a.txt", Parent: 0,
				DocumentID: 7, AccessHash: 8, Size: 3, Sha: "aa",
			}
		}
	}
	return out, nil
}

// newTestIndex 建空的内存索引；卷根是虚拟的，不需要根消息。
func newTestIndex(t *testing.T) *index.Index {
	t.Helper()
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

// TestAutoSyncAppliesAndNotifies 首轮写入索引并回调变更路径。
func TestAutoSyncAppliesAndNotifies(t *testing.T) {
	idx := newTestIndex(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	notified := make(chan struct{}, 1)
	var paths []string
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		AutoSyncWhile(ctx, func(changed, _ []string) {
			if len(changed) > 0 {
				paths = changed
			}
			select {
			case notified <- struct{}{}:
			default:
			}
		}, idx, &fakeDiffer{}, fakeNodes{}, 20*time.Millisecond, nil, nil, nil, nil)
	}()

	select {
	case <-notified:
	case <-time.After(3 * time.Second):
		t.Fatal("三秒内没有收到变更回调")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("取消后 AutoSyncWhile 没有退出")
	}

	n, ok, err := idx.NodeByPath(context.Background(), "/a.txt")
	if err != nil || !ok {
		t.Fatalf("索引里没有 /a.txt: ok=%v err=%v", ok, err)
	}
	if n.ID != 2 || n.Size != 3 {
		t.Fatalf("索引内容不符: %+v", n)
	}
	if len(paths) != 1 || paths[0] != "/a.txt" {
		t.Fatalf("回调路径不符: %v", paths)
	}
}

// coverNodes 在 fakeNodes 基础上记录头像元数据失效次数。
type coverNodes struct {
	fakeNodes
	invalidations atomic.Int64
}

func (c *coverNodes) InvalidateCover() { c.invalidations.Add(1) }

// ptsDiffer 每轮都推进 pts：模拟频道有更新（含换头像）。
type ptsDiffer struct {
	mu    sync.Mutex
	calls int
}

func (f *ptsDiffer) ChannelDifference(_ context.Context, pts, _ int) (tgsync.Difference, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return tgsync.Difference{Pts: pts + 1, Final: true, MetaChanged: true}, nil
}

// TestAutoSyncInvalidatesCoverOnPtsMove pts 推进时失效头像缓存并空列表通知。
//
// 输入：pts 每轮推进的差异源 + 带 InvalidateCover 的节点源
// 输出：InvalidateCover 被调用、onPtsMoved 被调用、notify 收到空变更
// 预期：头像更新走事件失效，不做任何额外轮询
func TestAutoSyncInvalidatesCoverOnPtsMove(t *testing.T) {
	idx := newTestIndex(t)
	ctx := t.Context()
	nodes := &coverNodes{}
	events := make(chan [2]int, 8)
	hooked := make(chan struct{}, 1)
	go AutoSyncWhile(ctx, func(changed, removed []string) {
		events <- [2]int{len(changed), len(removed)}
	}, idx, &ptsDiffer{}, nodes, 20*time.Millisecond, nil, nil, func() {
		select {
		case hooked <- struct{}{}:
		default:
		}
	}, nil)

	deadline := time.After(3 * time.Second)
	sawEmpty, sawHook := false, false
	for !sawEmpty || !sawHook {
		select {
		case e := <-events:
			if e[0] == 0 && e[1] == 0 {
				sawEmpty = true
			}
		case <-hooked:
			sawHook = true
		case <-deadline:
			t.Fatalf("三秒内没等到: empty=%v hook=%v invalidated=%d", sawEmpty, sawHook, nodes.invalidations.Load())
		}
	}
	if nodes.invalidations.Load() == 0 {
		t.Fatal("pts 推进未失效头像元数据缓存")
	}
}

// TestAutoSyncNilNotify 回调可省略。
func TestAutoSyncNilNotify(t *testing.T) {
	idx := newTestIndex(t)
	ctx, cancel := context.WithCancel(context.Background())
	called := make(chan struct{}, 1)
	d := &fakeDiffer{onCall: func() {
		select {
		case called <- struct{}{}:
		default:
		}
	}}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		AutoSyncWhile(ctx, nil, idx, d, fakeNodes{}, 5*time.Millisecond, nil, nil, nil, nil)
	}()
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("AutoSyncWhile 未触发首次同步")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("取消后 AutoSyncWhile 没有退出")
	}
}

// TestAutoSyncWhileHonorsSwitch 关闭时不同步，打开后立即同步。
func TestAutoSyncWhileHonorsSwitch(t *testing.T) {
	idx := newTestIndex(t)
	ctx := t.Context()
	var on atomic.Bool
	var checks atomic.Int32
	checked := make(chan struct{}, 1)
	called := make(chan struct{}, 1)
	d := &fakeDiffer{onCall: func() {
		select {
		case called <- struct{}{}:
		default:
		}
	}}
	go AutoSyncWhile(ctx, nil, idx, d, fakeNodes{}, 5*time.Millisecond, nil, func() bool {
		if checks.Add(1) >= 3 {
			select {
			case checked <- struct{}{}:
			default:
			}
		}
		return on.Load()
	}, nil, nil)

	select {
	case <-checked:
	case <-time.After(3 * time.Second):
		t.Fatal("未轮询开关状态")
	}
	d.mu.Lock()
	closed := d.calls
	d.mu.Unlock()
	if closed != 0 {
		t.Fatalf("关闭时不该同步，实际 %d 轮", closed)
	}
	on.Store(true)
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("打开后没有同步")
	}
}

// TestNextSyncIntervalBackoffAndHidden 验证空差量指数退避、隐藏窗口长间隔与服务端 Timeout 下限。
func TestNextSyncIntervalBackoffAndHidden(t *testing.T) {
	base := 15 * time.Second
	maxWait := 180 * time.Second

	cases := []struct {
		name          string
		emptyStreak   int
		hidden        bool
		serverTimeout time.Duration
		want          time.Duration
	}{
		{"有变更保持基础间隔", 0, false, 0, 15 * time.Second},
		{"第1次空差量翻倍", 1, false, 0, 30 * time.Second},
		{"第2次空差量", 2, false, 0, 60 * time.Second},
		{"第3次空差量", 3, false, 0, 120 * time.Second},
		{"第4次封顶180s", 4, false, 0, 180 * time.Second},
		{"窗口隐藏直接长间隔", 0, true, 0, 180 * time.Second},
		{"不低于服务端Timeout", 1, false, 45 * time.Second, 45 * time.Second},
	}
	for _, c := range cases {
		if got := nextSyncInterval(base, maxWait, c.emptyStreak, c.hidden, c.serverTimeout); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// emptyDiffer 始终返回空差量并记录每次调用时间戳。
type emptyDiffer struct {
	mu    sync.Mutex
	times []time.Time
	ch    chan struct{}
}

func (e *emptyDiffer) ChannelDifference(_ context.Context, pts, _ int) (tgsync.Difference, error) {
	e.mu.Lock()
	e.times = append(e.times, time.Now())
	e.mu.Unlock()
	select {
	case e.ch <- struct{}{}:
	default:
	}
	return tgsync.Difference{Pts: pts, Final: true}, nil
}

// TestAutoSyncEmptyBackoffHiddenAndWake 验证空差量退避、隐藏窗口降频与外部唤醒立即复位。
func TestAutoSyncEmptyBackoffHiddenAndWake(t *testing.T) {
	idx := newTestIndex(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var hidden atomic.Bool
	hidden.Store(true)
	wake := make(chan struct{}, 1)
	d := &emptyDiffer{ch: make(chan struct{}, 16)}

	done := make(chan struct{})
	go func() {
		defer close(done)
		AutoSyncWithOptions(ctx, nil, idx, d, fakeNodes{}, 15*time.Millisecond, nil, nil, nil, nil, AutoSyncOptions{
			MaxInterval: 500 * time.Millisecond,
			IsHidden:    hidden.Load,
			Wake:        wake,
		})
	}()

	// 首轮立即执行
	select {
	case <-d.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("未执行首轮同步")
	}

	// 窗口隐藏时使用 500ms 长间隔：120ms 内不应再触发第 2 轮
	select {
	case <-d.ch:
		t.Fatal("隐藏窗口期应降频，不应在 120ms 内重复同步")
	case <-time.After(120 * time.Millisecond):
	}

	// 窗口恢复可见并发送外部唤醒：应立即复位并触发下一轮同步
	hidden.Store(false)
	wakeAt := time.Now()
	wake <- struct{}{}

	select {
	case <-d.ch:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("外部唤醒后未立即触发同步")
	}
	if elapsed := time.Since(wakeAt); elapsed > 150*time.Millisecond {
		t.Fatalf("唤醒响应过慢: %v", elapsed)
	}

	// 连续空差量指数退避：第 2 次(wake 后)到第 3 次约 30ms，第 3 到第 4 次约 60ms
	for i := 0; i < 2; i++ {
		select {
		case <-d.ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("等待第 %d 次退避同步超时", i+3)
		}
	}
	cancel()
	<-done

	d.mu.Lock()
	ts := append([]time.Time(nil), d.times...)
	d.mu.Unlock()
	if len(ts) < 4 {
		t.Fatalf("同步次数不足: %d", len(ts))
	}
	gap1 := ts[2].Sub(ts[1])
	gap2 := ts[3].Sub(ts[2])
	if gap2 <= gap1 {
		t.Fatalf("空差量退避未增长: gap1=%v gap2=%v", gap1, gap2)
	}
}

// TestAutoSyncFileWriteDoesNotInvalidateCover 仅 MetaChanged 或 Truncated(TooLong) 才触发封面缓存失效。
func TestAutoSyncFileWriteDoesNotInvalidateCover(t *testing.T) {
	if shouldInvalidateCover(tgsync.ChannelSyncResult{Pulled: 1, PtsMoved: true}) {
		t.Fatal("普通文件写入不应触发 InvalidateCover")
	}
	if !shouldInvalidateCover(tgsync.ChannelSyncResult{Truncated: true}) {
		t.Fatal("TooLong(Truncated) 应触发 InvalidateCover")
	}
	if !shouldInvalidateCover(tgsync.ChannelSyncResult{MetaChanged: true, Pulled: 1, PtsMoved: true}) {
		t.Fatal("MetaChanged 与 Pulled 同时为真时应触发 InvalidateCover")
	}
	if !shouldInvalidateCover(tgsync.ChannelSyncResult{MetaChanged: true, Deleted: 1, PtsMoved: true}) {
		t.Fatal("MetaChanged 与 Deleted 同时为真时应触发 InvalidateCover")
	}
	if shouldInvalidateCover(tgsync.ChannelSyncResult{PtsMoved: true, Pulled: 0, Deleted: 0, MetaChanged: false, Truncated: false}) {
		t.Fatal("纯非文件 pts 推进且 MetaChanged/Truncated 均为 false 时不应触发 InvalidateCover")
	}
}

// TestSyncEnabledFromMemory 验证 SyncEnabledFrom 直接读取内存配置而非读盘。
func TestSyncEnabledFromMemory(t *testing.T) {
	yes, no := true, false
	cur := config.Config{Mount: config.Mount{AutoSync: &yes}}
	check := SyncEnabledFrom(func() config.Config { return cur })
	if !check() {
		t.Fatal("内存配置开启时应返回 true")
	}
	cur.Mount.AutoSync = &no
	if check() {
		t.Fatal("内存配置关闭后应立即返回 false")
	}
}

type fakeIdlePruner struct{ calls int }

func (f *fakeIdlePruner) PruneIdleCache() { f.calls++ }

// TestPruneFSIdleCacheHook 验证空闲块缓存回收钩子。
func TestPruneFSIdleCacheHook(t *testing.T) {
	p := &fakeIdlePruner{}
	if !pruneFSIdleCache(p) || p.calls != 1 {
		t.Fatalf("PruneIdleCache 未被触发: calls=%d", p.calls)
	}
	if pruneFSIdleCache(struct{}{}) {
		t.Fatal("未实现回收接口的对象应返回 false")
	}
}
