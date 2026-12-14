package queue

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
)

// TestCancelArmCancelRaceDoesNotLoseCancel verifies Cancel does not miss armCancel when both race on a running job.
func TestCancelArmCancelRaceDoesNotLoseCancel(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "queue.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	q, err := Open(db, 1, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(q.Close)

	for i := range 80 {
		id, err := q.Enqueue(context.Background(), Job{Volume: "v", Kind: KindUpload, Name: "a"})
		if err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		if _, err := q.db.Exec(`UPDATE jobs SET state = ? WHERE id = ?`, stateRunning, id); err != nil {
			t.Fatalf("mark running: %v", err)
		}
		jobCtx, cancel := context.WithCancel(context.Background())

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			q.armCancel(id, cancel)
		}()
		var cancelErr error
		go func() {
			defer wg.Done()
			<-start
			cancelErr = q.Cancel(context.Background(), id)
		}()
		close(start)
		wg.Wait()
		q.disarmCancel(id)
		if cancelErr != nil {
			cancel()
			t.Fatalf("iter %d: Cancel err = %v", i, cancelErr)
		}
		if jobCtx.Err() == nil {
			cancel()
			t.Fatalf("iter %d: lost cancellation race between Cancel and armCancel", i)
		}
		cancel()
	}
}
