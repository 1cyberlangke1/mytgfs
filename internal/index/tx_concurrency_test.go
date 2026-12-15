package index

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// TestConcurrentWriteTransactionsNoBusy reproduces SQLITE_BUSY under WAL +
// SetMaxOpenConns(4) when concurrent read-to-write transactions run on a
// file-backed database without BEGIN IMMEDIATE.
func TestConcurrentWriteTransactionsNoBusy(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "concurrent.db")
	idx, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = idx.Close() }()

	// Seed a directory and a companion queue-like table sharing the same *sql.DB.
	if err := idx.PutNode(ctx, Node{ID: 1, ParentID: 0, Name: "work", IsDir: true}); err != nil {
		t.Fatalf("seed dir: %v", err)
	}
	if _, err := idx.DB().ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS test_queue (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	state TEXT NOT NULL,
	payload TEXT NOT NULL
)`); err != nil {
		t.Fatalf("create test_queue: %v", err)
	}

	const (
		putWorkers   = 3
		moveWorkers  = 2
		queueWorkers = 2
		iters        = 25
	)

	// Pre-seed nodes dedicated to MoveNode workers so they never collide on names.
	for w := range moveWorkers {
		id := 10000 + w
		if err := idx.PutNode(ctx, Node{
			ID:       id,
			ParentID: 1,
			Name:     fmt.Sprintf("mv-%d-init", w),
			Size:     10,
		}); err != nil {
			t.Fatalf("seed move node %d: %v", id, err)
		}
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
	}

	for w := range putWorkers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range iters {
				id := 20000 + worker*1000 + i
				err := idx.PutNode(ctx, Node{
					ID:       id,
					ParentID: 1,
					Name:     fmt.Sprintf("p-%d-%d.bin", worker, i),
					Size:     int64(i + 1),
					Sha256:   fmt.Sprintf("sha-%d-%d", worker, i),
				})
				recordErr(err)
			}
		}(w)
	}

	for w := range moveWorkers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			id := 10000 + worker
			for i := range iters {
				_, _, err := idx.MoveNode(ctx, id, 1, fmt.Sprintf("mv-%d-%d", worker, i))
				recordErr(err)
			}
		}(w)
	}

	for w := range queueWorkers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range iters {
				tx, err := idx.DB().BeginTx(ctx, nil)
				if err != nil {
					recordErr(err)
					continue
				}
				var cnt int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM test_queue`).Scan(&cnt); err != nil {
					_ = tx.Rollback()
					recordErr(err)
					continue
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO test_queue(state, payload) VALUES('queued', ?)`,
					fmt.Sprintf("w%d-%d", worker, i)); err != nil {
					_ = tx.Rollback()
					recordErr(err)
					continue
				}
				if err := tx.Commit(); err != nil {
					_ = tx.Rollback()
					recordErr(err)
				}
			}
		}(w)
	}

	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("encountered %d concurrent write errors (first: %v)", len(errs), errs[0])
	}
}

// TestCommitUploadedNode verifies single-transaction atomic delete + put +
// pending_done cleanup, optional parameters, and full rollback on error.
func TestCommitUploadedNode(t *testing.T) {
	ctx := context.Background()
	idx, err := Open(filepath.Join(t.TempDir(), "commit_upload.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = idx.Close() }()

	if err := idx.PutNode(ctx, Node{ID: 1, ParentID: 0, Name: "uploads", IsDir: true}); err != nil {
		t.Fatalf("seed dir: %v", err)
	}
	if err := idx.PutNode(ctx, Node{ID: 10, ParentID: 1, Name: "old.bin", Size: 50}); err != nil {
		t.Fatalf("seed old node: %v", err)
	}
	if err := idx.PutPendingDone(ctx, PendingDone{
		Path:      "/uploads/new.bin",
		MessageID: 20,
		Size:      100,
		Sha256:    "deadbeef",
	}); err != nil {
		t.Fatalf("PutPendingDone: %v", err)
	}

	// Atomic commit: delete oldID=10, insert ID=20, delete pending_done.
	if err := idx.CommitUploadedNode(ctx, 10, Node{
		ID:         20,
		ParentID:   1,
		Name:       "new.bin",
		DocumentID: 200,
		Size:       100,
		Sha256:     "deadbeef",
	}, "/uploads/new.bin"); err != nil {
		t.Fatalf("CommitUploadedNode: %v", err)
	}

	if _, ok, err := idx.NodeByID(ctx, 10); err != nil || ok {
		t.Fatalf("old node 10 should be deleted, got ok=%v err=%v", ok, err)
	}
	got, ok, err := idx.NodeByPath(ctx, "/uploads/new.bin")
	if err != nil || !ok || got.ID != 20 || got.Size != 100 {
		t.Fatalf("NodeByPath(/uploads/new.bin) = (%+v, %v, %v)", got, ok, err)
	}
	if _, ok, err := idx.GetPendingDone(ctx, "/uploads/new.bin"); err != nil || ok {
		t.Fatalf("pending_done should be deleted, got ok=%v err=%v", ok, err)
	}

	// Rollback atomicity: missing parent must leave oldID=20 and pending_done intact.
	if err := idx.PutPendingDone(ctx, PendingDone{
		Path:      "/missing/fail.bin",
		MessageID: 30,
		Size:      10,
	}); err != nil {
		t.Fatalf("PutPendingDone rollback case: %v", err)
	}
	if err := idx.CommitUploadedNode(ctx, 20, Node{
		ID:       30,
		ParentID: 9999,
		Name:     "fail.bin",
		Size:     10,
	}, "/missing/fail.bin"); err == nil {
		t.Fatal("expected error for missing parent")
	}
	if _, ok, err := idx.NodeByID(ctx, 20); err != nil || !ok {
		t.Fatalf("node 20 should remain after rollback, got ok=%v err=%v", ok, err)
	}
	if _, ok, err := idx.GetPendingDone(ctx, "/missing/fail.bin"); err != nil || !ok {
		t.Fatalf("pending_done should remain after rollback, got ok=%v err=%v", ok, err)
	}
}

// BenchmarkCommitUploadedNodeSeparate measures the 3-commit baseline
// (DeleteNode + PutNode + DeletePendingDone) on a file-backed WAL DB.
func BenchmarkCommitUploadedNodeSeparate(b *testing.B) {
	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "bench_separate.db")
	idx, err := Open(dbPath)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	b.Cleanup(func() { _ = idx.Close() })

	if err := idx.PutNode(ctx, Node{ID: 1, ParentID: 0, Name: "uploads", IsDir: true}); err != nil {
		b.Fatalf("seed dir: %v", err)
	}

	prevID := 10
	if err := idx.PutNode(ctx, Node{ID: prevID, ParentID: 1, Name: "target.bin", Size: 100}); err != nil {
		b.Fatalf("seed prev: %v", err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nextID := prevID + 1
		n := Node{
			ID:         nextID,
			ParentID:   1,
			Name:       "target.bin",
			DocumentID: int64(nextID),
			Size:       1024,
			Sha256:     "abc123",
		}
		if err := idx.DeleteNode(ctx, prevID); err != nil {
			b.Fatalf("DeleteNode: %v", err)
		}
		if err := idx.PutNode(ctx, n); err != nil {
			b.Fatalf("PutNode: %v", err)
		}
		if err := idx.DeletePendingDone(ctx, "/uploads/target.bin"); err != nil {
			b.Fatalf("DeletePendingDone: %v", err)
		}
		prevID = nextID
	}
}

// BenchmarkCommitUploadedNode measures the single-transaction CommitUploadedNode
// on a file-backed WAL DB (1 WAL commit instead of 3).
func BenchmarkCommitUploadedNode(b *testing.B) {
	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "bench_atomic.db")
	idx, err := Open(dbPath)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	b.Cleanup(func() { _ = idx.Close() })

	if err := idx.PutNode(ctx, Node{ID: 1, ParentID: 0, Name: "uploads", IsDir: true}); err != nil {
		b.Fatalf("seed dir: %v", err)
	}

	prevID := 10
	if err := idx.PutNode(ctx, Node{ID: prevID, ParentID: 1, Name: "target.bin", Size: 100}); err != nil {
		b.Fatalf("seed prev: %v", err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nextID := prevID + 1
		n := Node{
			ID:         nextID,
			ParentID:   1,
			Name:       "target.bin",
			DocumentID: int64(nextID),
			Size:       1024,
			Sha256:     "abc123",
		}
		if err := idx.CommitUploadedNode(ctx, prevID, n, "/uploads/target.bin"); err != nil {
			b.Fatalf("CommitUploadedNode: %v", err)
		}
		prevID = nextID
	}
}
