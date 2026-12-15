package queue

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// BenchmarkClaim measures claim throughput on a file-backed WAL queue DB.
func BenchmarkClaim(b *testing.B) {
	dsn := filepath.Join(b.TempDir(), "claim_bench.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		b.Fatalf("open db: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })

	q, err := Open(db, 1, func() {})
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	ctx := context.Background()

	id, err := q.Enqueue(ctx, Job{
		Volume:  "vol-bench",
		Kind:    KindUpload,
		Name:    "/bench.bin",
		Payload: fmt.Sprintf(`{"path":"/bench.bin","size":%d}`, 1024),
	})
	if err != nil {
		b.Fatalf("Enqueue: %v", err)
	}

	b.ResetTimer()
	for b.Loop() {
		job, ok, err := q.claim(ctx)
		if err != nil || !ok || job.ID != id {
			b.Fatalf("claim = (%+v, %v, %v)", job, ok, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE jobs SET state = ? WHERE id = ?`, stateQueued, id); err != nil {
			b.Fatalf("reset state: %v", err)
		}
	}
}
