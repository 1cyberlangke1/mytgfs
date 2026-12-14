package queue

// 队列查询计划与基准：证明新增队列索引被真实查询命中。
//
// 输入：临时 SQLite 库里的种子任务（多卷、多类型、多状态）
// 输出：EXPLAIN QUERY PLAN 断言与可复现 Benchmark
// 预期：go test ./internal/queue -run TestQueueQueryPlansUseIndexes -v
// 与 go test ./internal/queue -run=NONE -bench . -benchmem 可直接复跑

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// queueBenchSink 防止编译器把基准循环优化掉。
var queueBenchSink int64

// openPlanQueue 打开未启动的队列并种入 n 条任务。
//
// 输入：t；n 种子任务数
// 输出：队列与底层库（t.Cleanup 负责关库，队列未 Start 无协程需停）
// 预期：任务分布在 vol-a/vol-b 与 upload/mkdir，状态含 queued/running/done
func openPlanQueue(t testing.TB, n int) (*Queue, *sql.DB) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "queueplan.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	q, err := Open(db, 1, func() {})
	if err != nil {
		t.Fatalf("open queue: %v", err)
	}
	kinds := []string{KindUpload, KindMkdir, KindRemove}
	states := []string{stateQueued, stateRunning, stateDone}
	for i := range n {
		vol := fmt.Sprintf("vol-%d", i%2)
		if _, err := db.Exec(`
INSERT INTO jobs(volume, kind, name, payload, state, attempt, err, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 0, '', 1, 1)`,
			vol, kinds[i%len(kinds)], fmt.Sprintf("n%05d", i), "p", states[i%len(states)]); err != nil {
			t.Fatalf("seed job %d: %v", i, err)
		}
	}
	return q, db
}

// explainQueuePlan 返回 EXPLAIN QUERY PLAN 的 detail 拼接。
//
// 输入：db；query 不带 EXPLAIN 前缀的语句；args 参数
// 输出：逐行 detail 以换行拼接
// 预期：查询失败直接 Fatal，避免计划为空时误报断言通过
func explainQueuePlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain %q: %v", query, err)
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		// EXPLAIN QUERY PLAN 四列：id, parent, notused, detail
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("explain scan: %v", err)
		}
		sb.WriteString(detail)
		sb.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain rows: %v", err)
	}
	t.Logf("plan for %q:\n%s", query, sb.String())
	return sb.String()
}

// TestQueueQueryPlansUseIndexes 每条队列热查询的执行计划都命中对应索引。
func TestQueueQueryPlansUseIndexes(t *testing.T) {
	_, db := openPlanQueue(t, 300)

	cases := []struct {
		name    string
		query   string
		args    []any
		wantIdx string
	}{
		{
			// claim 先按卷组统计在跑任务：(state, volume, kind) 分组零排序
			name:    "ClaimRunningByVolume",
			query:   `SELECT volume, kind, COUNT(*) FROM jobs WHERE state = ? GROUP BY volume, kind`,
			args:    []any{stateRunning},
			wantIdx: "idx_jobs_state_volume_kind",
		},
		{
			// PendingKind 按类型数在跑任务：(kind, state, id) 前缀命中
			name:    "PendingKind",
			query:   `SELECT COUNT(*) FROM jobs WHERE kind = ? AND state IN (?, ?)`,
			args:    []any{KindUpload, stateQueued, stateRunning},
			wantIdx: "idx_jobs_kind_state",
		},
		{
			// ActiveUploads 按类型+状态取在跑上传并按 id 排：同一索引兼顾过滤与排序
			name:    "ActiveUploads",
			query:   `SELECT id, volume, kind, name, state, attempt, err FROM jobs WHERE kind = ? AND state = ? ORDER BY id`,
			args:    []any{KindUpload, stateRunning},
			wantIdx: "idx_jobs_kind_state",
		},
		{
			// enqueueOnce 幂等查重：(volume, kind, name, state, id) 全等前缀命中
			name:    "EnqueueOnceDedup",
			query:   `SELECT id FROM jobs WHERE volume = ? AND kind = ? AND name = ? AND payload = ? AND state IN (?, ?) ORDER BY id LIMIT 1`,
			args:    []any{"vol-0", KindUpload, "n00000", "p", stateQueued, stateRunning},
			wantIdx: "idx_jobs_dedup",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainQueuePlan(t, db, tc.query, tc.args...)
			if !strings.Contains(plan, tc.wantIdx) {
				t.Fatalf("plan 未命中 %s:\n%s", tc.wantIdx, plan)
			}
		})
	}
}

// BenchmarkPendingKind 基准：数指定类型在跑条数（走 idx_jobs_kind_state）。
func BenchmarkPendingKind(b *testing.B) {
	q, _ := openPlanQueue(b, 1000)
	b.ResetTimer()
	for b.Loop() {
		queueBenchSink += int64(q.PendingKind(KindUpload))
	}
}

// BenchmarkClaimCounts 基准：claim 的在跑分组统计（走 idx_jobs_state_volume_kind）。
func BenchmarkClaimCounts(b *testing.B) {
	_, db := openPlanQueue(b, 1000)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		var n int
		rows, err := db.QueryContext(ctx,
			`SELECT volume, kind, COUNT(*) FROM jobs WHERE state = ? GROUP BY volume, kind`, stateRunning)
		if err != nil {
			b.Fatal(err)
		}
		for rows.Next() {
			var vol, kind string
			if err := rows.Scan(&vol, &kind, &n); err != nil {
				rows.Close()
				b.Fatal(err)
			}
			queueBenchSink += int64(n)
		}
		rows.Close()
	}
}
