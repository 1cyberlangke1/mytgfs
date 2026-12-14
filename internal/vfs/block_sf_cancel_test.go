package vfs

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"mytgfs/internal/index"
	"mytgfs/internal/telegramstore"
)

type blockingReadStore struct {
	*fakeStore
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingReadStore) ReadRange(ctx context.Context, _ *telegramstore.Part, _ int64, _ int, _ func(int64)) ([]byte, error) {
	b.once.Do(func() { close(b.started) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.release:
		return []byte("hello-world"), nil
	}
}

// TestBlockAtLeaderCancelDoesNotPoisonWaiter verifies cancelling the leader does not fail coalesced waiters.
func TestBlockAtLeaderCancelDoesNotPoisonWaiter(t *testing.T) {
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	if err := idx.PutNode(context.Background(), index.Node{
		ID: 42, ParentID: 0, Name: "a.bin", Path: "/a.bin", Size: 11, DocumentID: 1,
	}); err != nil {
		t.Fatalf("PutNode: %v", err)
	}

	st := &blockingReadStore{
		fakeStore: newFakeStore(),
		started:   make(chan struct{}),
		release:   make(chan struct{}),
	}
	fsys := New(context.Background(), idx, st, 4096, nil)
	t.Cleanup(fsys.Close)

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()
	fLeader, err := fsys.OpenFile(leaderCtx, "/a.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile leader: %v", err)
	}
	defer fLeader.Close()

	fWaiter, err := fsys.OpenFile(context.Background(), "/a.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile waiter: %v", err)
	}
	defer fWaiter.Close()

	leaderErr := make(chan error, 1)
	go func() {
		_, rerr := io.ReadAll(fLeader)
		leaderErr <- rerr
	}()

	select {
	case <-st.started:
	case <-time.After(2 * time.Second):
		t.Fatal("leader ReadRange did not start")
	}

	waiterRes := make(chan struct {
		data []byte
		err  error
	}, 1)
	go func() {
		b, rerr := io.ReadAll(fWaiter)
		waiterRes <- struct {
			data []byte
			err  error
		}{b, rerr}
	}()

	// Give waiter time to join singleflight.
	time.Sleep(40 * time.Millisecond)

	// Cancel leader; leader should return context.Canceled promptly without poisoning waiter.
	leaderCancel()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return promptly after cancel")
	}

	close(st.release)
	select {
	case got := <-waiterRes:
		if got.err != nil {
			t.Fatalf("waiter failed due to leader cancel: %v", got.err)
		}
		if string(got.data) != "hello-world" {
			t.Fatalf("waiter data = %q, want hello-world", got.data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not complete")
	}
}
