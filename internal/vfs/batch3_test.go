package vfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mytgfs/internal/index"
	"mytgfs/internal/push"
	"mytgfs/internal/queue"
	"mytgfs/internal/telegramstore"
)

// TestUploadNowShutdownPreservesTempThumbAndPending 进程停机取消时保留临时文件、缩略图与 pending_uploads；
// 仅用户主动取消或永久失败时才清理。
type cancelUploadStore struct {
	*fakeStore
	onUpload func()
}

func (c *cancelUploadStore) UploadResumable(ctx context.Context, _ io.ReaderAt, _ int64, _, _, _, _ string, _ ...telegramstore.UploadOption) (*telegramstore.Part, error) {
	if c.onUpload != nil {
		c.onUpload()
	}
	return nil, context.Cause(ctx)
}

func TestUploadNowShutdownPreservesTempThumbAndPending(t *testing.T) {
	fsys, st, done := newTestFS(t)
	defer done()
	cu := &cancelUploadStore{fakeStore: st}
	fsys.store = cu
	dir := t.TempDir()

	// 1. 进程停机取消：p.Temp、p.Thumb 与 pending_uploads 全部保留
	tmp1 := filepath.Join(dir, "up1.tmp")
	thumb1 := filepath.Join(dir, "up1.jpg")
	if err := os.WriteFile(tmp1, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(thumb1, []byte("jpg"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsys.idx.PutPending(t.Context(), index.PendingUpload{
		Path: "/a.bin", Temp: tmp1, Size: 5, Mtime: 1,
	}); err != nil {
		t.Fatal(err)
	}
	shutCtx, shutCancel := context.WithCancel(t.Context())
	cu.onUpload = shutCancel
	p1 := uploadJob{Path: "/a.bin", Temp: tmp1, Thumb: thumb1, Size: 5, Sha: "aa", Base: "a.bin", Body: "body"}
	if err := fsys.uploadNow(shutCtx, p1, nil); err == nil {
		t.Fatal("expected error on shutdown cancel")
	}
	if _, err := os.Stat(tmp1); err != nil {
		t.Fatalf("shutdown cancel must preserve temp file: %v", err)
	}
	if _, err := os.Stat(thumb1); err != nil {
		t.Fatalf("shutdown cancel must preserve thumb file: %v", err)
	}
	rows, err := fsys.idx.ListPending(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("shutdown cancel must preserve pending_uploads, got %+v err=%v", rows, err)
	}

	// 2. 用户主动取消（带 queue.ErrJobCancelled 原因）：清理临时文件、缩略图与 pending_uploads
	userCtx, userCancel := context.WithCancelCause(t.Context())
	cu.onUpload = func() { userCancel(queue.ErrJobCancelled) }
	if err := fsys.uploadNow(userCtx, p1, nil); err == nil {
		t.Fatal("expected error on user cancel")
	}
	if _, e := os.Stat(tmp1); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("user cancel must remove temp file")
	}
	if _, e := os.Stat(thumb1); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("user cancel must remove thumb file")
	}
	rows, err = fsys.idx.ListPending(t.Context())
	if err != nil || len(rows) != 0 {
		t.Fatalf("user cancel must delete pending_uploads, got %+v err=%v", rows, err)
	}

	// 3. 永久失败（文件大小不符）也必须清理 p.Thumb
	tmp2 := filepath.Join(dir, "up2.tmp")
	thumb2 := filepath.Join(dir, "up2.jpg")
	if err := os.WriteFile(tmp2, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(thumb2, []byte("jpg"), 0o600); err != nil {
		t.Fatal(err)
	}
	p2 := uploadJob{Path: "/b.bin", Temp: tmp2, Thumb: thumb2, Size: 999, Sha: "bb", Base: "b.bin", Body: "body"}
	if err := fsys.uploadNow(t.Context(), p2, nil); err == nil {
		t.Fatal("expected permanent error for size mismatch")
	}
	if _, err := os.Stat(thumb2); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("permanent failure must remove thumb file, stat err=%v", err)
	}
}

type sfStore struct {
	*fakeStore
	calls   atomic.Int32
	entered chan struct{}
	gate    chan struct{}
	block   []byte
}

func (s *sfStore) ReadRange(ctx context.Context, p *telegramstore.Part, offset int64, length int, progress func(done int64)) ([]byte, error) {
	s.calls.Add(1)
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.gate
	if progress != nil {
		progress(offset + int64(length))
	}
	out := make([]byte, length)
	copy(out, s.block)
	return out, nil
}

// TestBlockAtSingleflightDedup 并发读同一未命中缓存的块时，只向存储拉取一次。
func TestBlockAtSingleflightDedup(t *testing.T) {
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()

	payload := bytes.Repeat([]byte("A"), 64<<10)
	st := &sfStore{
		fakeStore: newFakeStore(),
		entered:   make(chan struct{}, 1),
		gate:      make(chan struct{}),
		block:     payload,
	}
	fsys := New(t.Context(), idx, st, 64<<10, nil)
	fsys.cache = newBlockCache(4 << 20)

	if err := idx.PutNode(t.Context(), index.Node{
		ID: 70, ParentID: 0, Name: "sf.bin", Path: "/sf.bin",
		DocumentID: 7, AccessHash: 8, Size: int64(len(payload)),
	}); err != nil {
		t.Fatal(err)
	}

	const readers = 8
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	for range readers {
		wg.Go(func() {
			f, err := fsys.OpenFile(t.Context(), "/sf.bin", os.O_RDONLY, 0)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = f.Close() }()
			buf := make([]byte, 1024)
			n, err := f.Read(buf)
			if err != nil || n != 1024 || !bytes.Equal(buf, payload[:1024]) {
				errs <- errors.New("unexpected read result")
			}
		})
	}
	// 等首个请求进入 ReadRange 且其余并发读汇入 singleflight 后再放行
	<-st.entered
	time.Sleep(10 * time.Millisecond)
	close(st.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := st.calls.Load(); got != 1 {
		t.Fatalf("ReadRange calls = %d, want 1", got)
	}
}

// TestConcurrentReadCloseRefCount 并发读句柄 Close 按引用计数清理，未追踪句柄 Close 不触发进度推送。
func TestConcurrentReadCloseRefCount(t *testing.T) {
	fsys, _, rec, cleanup := newTestFSWithEvents(t)
	defer cleanup()
	ctx := t.Context()
	const size = 2 << 20

	if err := fsys.idx.PutNode(ctx, index.Node{
		ID: 80, ParentID: 0, Name: "conc.bin", Path: "/conc.bin", DocumentID: 2, AccessHash: 3, Size: size,
	}); err != nil {
		t.Fatal(err)
	}

	// 未发生追踪的句柄 Close 不得推送 progress
	untracked, err := fsys.OpenFile(ctx, "/conc.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec.Reset()
	_ = untracked.Close()
	if got := rec.Count(push.TopicProgress); got != 0 {
		t.Fatalf("untracked Close pushed progress %d times, want 0", got)
	}

	// 两个并发读句柄：第一个 Close 不清 d.tr，第二个 Close 归零并通知
	f1, err := fsys.OpenFile(ctx, "/conc.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := fsys.OpenFile(ctx, "/conc.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f1.Read(make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	// 换另一块或清一次缓存让 f2 也走一次 readRange 登记引用
	fsys.readCache().DropNode(fsys.cacheScope, 80)
	if _, err := f2.Read(make([]byte, 16)); err != nil {
		t.Fatal(err)
	}

	rec.Reset()
	_ = f1.Close()
	if len(fsys.Transfers()) != 1 {
		t.Fatalf("after f1.Close, transfers = %+v, want 1 remaining", fsys.Transfers())
	}
	if got := rec.Count(push.TopicProgress); got != 0 {
		t.Fatalf("after f1.Close, progress count = %d, want 0", got)
	}

	_ = f2.Close()
	if len(fsys.Transfers()) != 0 {
		t.Fatalf("after f2.Close, transfers = %+v, want 0", fsys.Transfers())
	}
	if got := rec.Count(push.TopicProgress); got != 1 {
		t.Fatalf("after f2.Close, progress count = %d, want 1", got)
	}
}
