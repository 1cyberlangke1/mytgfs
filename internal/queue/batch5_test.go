package queue

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// TestFinishStatePrunesByBoundaryID 校验 finishState 单事务更新终态并按边界 ID 裁剪历史。
func TestFinishStatePrunesByBoundaryID(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "prune.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	q, err := Open(db, 1, func() {})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()

	// 插入 1 条保持 queued 的任务 + 30 条将依次完成的任务
	queuedID, err := q.Enqueue(ctx, Job{Volume: "vol-keep", Kind: KindMkdir, Name: "/keep", Payload: "{}"})
	if err != nil {
		t.Fatalf("Enqueue queued: %v", err)
	}
	const totalFinished = keepFinished + 10
	finishedIDs := make([]int64, 0, totalFinished)
	for i := range totalFinished {
		id, err := q.Enqueue(ctx, Job{Volume: "vol-a", Kind: KindUpload, Name: fmt.Sprintf("/f%02d", i), Payload: "payload"})
		if err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
		finishedIDs = append(finishedIDs, id)
	}

	states := []string{stateDone, stateFailed, stateCancelled}
	for i, id := range finishedIDs {
		q.finishState(id, states[i%len(states)], "")
	}

	var finCount int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM jobs WHERE state IN (?, ?, ?)`,
		stateDone, stateFailed, stateCancelled).Scan(&finCount); err != nil {
		t.Fatalf("count finished: %v", err)
	}
	if finCount != keepFinished {
		t.Fatalf("finished count = %d, want %d", finCount, keepFinished)
	}

	// 验证留下的恰好是最新的 keepFinished 条
	var minID int64
	if err := db.QueryRow(
		`SELECT MIN(id) FROM jobs WHERE state IN (?, ?, ?)`,
		stateDone, stateFailed, stateCancelled).Scan(&minID); err != nil {
		t.Fatalf("min finished id: %v", err)
	}
	wantMin := finishedIDs[len(finishedIDs)-keepFinished]
	if minID != wantMin {
		t.Fatalf("min remaining finished id = %d, want %d", minID, wantMin)
	}

	// queued 任务绝不被历史裁剪误删
	var qState string
	if err := db.QueryRow(`SELECT state FROM jobs WHERE id = ?`, queuedID).Scan(&qState); err != nil {
		t.Fatalf("queued job missing: %v", err)
	}
	if qState != stateQueued {
		t.Fatalf("queued job state = %q, want %q", qState, stateQueued)
	}
}

// TestClaimLightScanThenLookupPK 校验满载卷排队积压时 claim 跳过并正确回表读取可调度任务。
func TestClaimLightScanThenLookupPK(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "claim.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	q, err := Open(db, 1, func() {})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()

	// 先让 vol-busy 占满 uploadLane 条 running 上传任务
	for i := range uploadLane {
		if _, err := db.Exec(`
INSERT INTO jobs(volume, kind, name, payload, state, attempt, err, created_at, updated_at)
VALUES('vol-busy', ?, ?, 'run', ?, 1, '', 1, 1)`,
			KindUpload, fmt.Sprintf("/run-%d", i), stateRunning); err != nil {
			t.Fatalf("seed running %d: %v", i, err)
		}
	}

	// 在 vol-busy 上积压多条带大 payload 的 queued 任务
	bigPayload := strings.Repeat("X", 64<<10)
	for i := range 20 {
		if _, err := q.Enqueue(ctx, Job{Volume: "vol-busy", Kind: KindUpload, Name: fmt.Sprintf("/wait-%d", i), Payload: bigPayload}); err != nil {
			t.Fatalf("Enqueue busy %d: %v", i, err)
		}
	}

	// 在队尾插入另一卷可调度任务
	wantPayload := `{"path":"/ok.bin","size":1234}`
	wantID, err := q.Enqueue(ctx, Job{Volume: "vol-free", Kind: KindUpload, Name: "/ok.bin", Payload: wantPayload})
	if err != nil {
		t.Fatalf("Enqueue free: %v", err)
	}

	job, ok, err := q.claim(ctx)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !ok {
		t.Fatal("claim returned ok=false, want vol-free job")
	}
	if job.ID != wantID || job.Volume != "vol-free" || job.Kind != KindUpload {
		t.Fatalf("claimed unexpected job header: %+v", job)
	}
	if job.Name != "/ok.bin" || job.Payload != wantPayload || job.Attempt != 1 {
		t.Fatalf("claimed job details mismatch: name=%q payload=%q attempt=%d", job.Name, job.Payload, job.Attempt)
	}
}
