package trayapp

// 自动增量同步的单测：用假差异源 + 假节点源，不连 Telegram。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	return tgsync.Difference{Pts: pts + 1, Final: true}, nil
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
