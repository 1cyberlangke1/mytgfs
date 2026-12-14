package index

// 查询计划与基准：证明新增索引被真实查询命中、轻量列不带 BLOB、Stats 单次聚合正确。
//
// 输入：内存库种子节点（目录 + 文件，带 sha256/document_id/size 分布）
// 输出：EXPLAIN QUERY PLAN 断言与可复现 Benchmark
// 预期：go test ./internal/index -run 'TestStats|TestQueryPlans|TestLightColumns' -v
// 与 go test ./internal/index -run=NONE -bench . -benchmem 可直接复跑

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// benchSink 防止编译器把基准循环优化掉。
var benchSink int64

// seedBigTree 造一棵子树供计划与基准共用。
//
// 输入：idx；files 子树内文件数
// 输出：子树根目录消息号 1
// 预期：文件 id 从 1000 起，路径 /big/fNNNN.txt，sha 按 i%100 分布、
// 前 10 个文件共用 document_id=77，便于各索引谓词都有命中行
func seedBigTree(t testing.TB, idx *Index, files int) int {
	t.Helper()
	ctx := context.Background()
	if err := idx.PutNode(ctx, Node{ID: 1, Name: "big", IsDir: true}); err != nil {
		t.Fatalf("seed dir: %v", err)
	}
	if err := idx.tx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
INSERT OR REPLACE INTO nodes(id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb)
VALUES(?, 1, ?, 0, ?, ?, 0, NULL, ?, 0, ?, NULL)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := range files {
			name := fmt.Sprintf("f%05d.txt", i)
			var docID int64
			if i < 10 {
				docID = 77
			}
			if _, err := stmt.ExecContext(ctx, 1000+i, name, "/big/"+name, docID, int64(100+i), fmt.Sprintf("sha-%03d", i%100)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed files: %v", err)
	}
	return 1
}

// explainPlan 返回 EXPLAIN QUERY PLAN 的 detail 拼接。
//
// 输入：idx；query 不带 EXPLAIN 前缀的语句；args 参数
// 输出：逐行 detail 以换行拼接
// 预期：查询失败直接 Fatal，避免计划为空时误报断言通过
func explainPlan(t *testing.T, idx *Index, query string, args ...any) string {
	t.Helper()
	rows, err := idx.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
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

// TestStatsAggregation Stats 一次聚合与旧的逐项计数一致。
func TestStatsAggregation(t *testing.T) {
	ctx := context.Background()
	idx := newTestIndex(t)
	_ = idx.PutNode(ctx, Node{ID: 1, Name: "dir", IsDir: true, Size: 999})
	_ = idx.PutNode(ctx, Node{ID: 2, ParentID: 1, Name: "a.bin", Size: 100, Path: "/dir/a.bin"})
	_ = idx.PutNode(ctx, Node{ID: 3, ParentID: 1, Name: "b.bin", Size: 22, Path: "/dir/b.bin"})
	_ = idx.PutNode(ctx, Node{ID: 4, Name: "root.bin", Size: 8})

	st, err := idx.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.Files != 3 || st.Dirs != 1 || st.Nodes != 4 || st.Used != 130 {
		t.Fatalf("Stats=%+v, want Files=3 Dirs=1 Nodes=4 Used=130", st)
	}
	if n, _ := idx.CountFiles(ctx); n != st.Files {
		t.Fatalf("CountFiles=%d, Stats.Files=%d", n, st.Files)
	}
	if n, _ := idx.CountNodes(ctx); n != st.Nodes {
		t.Fatalf("CountNodes=%d, Stats.Nodes=%d", n, st.Nodes)
	}
	if u, _ := idx.Used(ctx); u != st.Used {
		t.Fatalf("Used=%d, Stats.Used=%d", u, st.Used)
	}
}

// TestQueryPlansUseIndexes 每条热查询的执行计划都命中对应新索引。
func TestQueryPlansUseIndexes(t *testing.T) {
	idx := newTestIndex(t)
	dirID := seedBigTree(t, idx, 300)
	lo, hi := pathPrefixRange(subtreePrefix(cleanPath("/big")))

	cases := []struct {
		name    string
		query   string
		args    []any
		wantIdx string
	}{
		{
			name: "Children",
			query: `SELECT ` + nodeColumnsLight + `
FROM nodes WHERE parent_id = ? ORDER BY is_dir DESC, name`,
			args:    []any{dirID},
			wantIdx: "idx_nodes_children",
		},
		{
			name:    "ListPrefix",
			query:   `SELECT ` + nodeColumnsLight + ` FROM nodes WHERE path >= ? AND path < ? ORDER BY path`,
			args:    []any{lo, hi},
			wantIdx: "idx_nodes_path",
		},
		{
			name:    "SearchDir",
			query:   `SELECT path, is_dir, size, mtime FROM nodes WHERE path >= ? AND path < ? AND lower(name) LIKE ? ESCAPE '\' ORDER BY is_dir DESC, path ASC LIMIT ?`,
			args:    []any{lo, hi, "%f000%", 10},
			wantIdx: "idx_nodes_path",
		},
		{
			name: "FindContent",
			query: `SELECT ` + nodeColumns + `
FROM nodes WHERE is_dir = 0 AND size = ? AND sha256 = ?
ORDER BY CASE WHEN path = ? OR (path >= ? AND path < ?) THEN 0 ELSE 1 END, id DESC LIMIT 1`,
			args:    []any{150, "sha-050", "/big", lo, hi},
			wantIdx: "idx_nodes_content",
		},
		{
			name:    "CountRefs",
			query:   `SELECT COUNT(*) FROM nodes WHERE is_dir = 0 AND document_id = ?`,
			args:    []any{77},
			wantIdx: "idx_nodes_doc",
		},
		{
			name:    "Stats",
			query:   `SELECT is_dir, COUNT(*), COALESCE(SUM(size), 0) FROM nodes GROUP BY is_dir`,
			wantIdx: "idx_nodes_stats",
		},
	}
	run := func(tc struct {
		name    string
		query   string
		args    []any
		wantIdx string
	}) {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, idx, tc.query, tc.args...)
			if !strings.Contains(plan, tc.wantIdx) {
				t.Fatalf("plan 未命中 %s:\n%s", tc.wantIdx, plan)
			}
		})
	}
	// 前三条在大表近似全集、无统计信息时验证范围索引被选用
	for _, tc := range cases[:3] {
		run(tc)
	}
	// 同 size 的文件造多行：单独看 size 不选择、(size, sha256) 才稀有，
	// ANALYZE 后规划器才会为 FindContent 选 idx_nodes_content 而非 idx_nodes_stats
	ctx := context.Background()
	if err := idx.tx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
INSERT OR REPLACE INTO nodes(id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb)
VALUES(?, ?, ?, 0, ?, 0, 0, NULL, 150, 0, ?, NULL)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := range 800 {
			name := fmt.Sprintf("dup%04d.bin", i)
			if _, err := stmt.ExecContext(ctx, 9000+i, dirID, name, "/big/"+name, fmt.Sprintf("dup-%04d", i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed dups: %v", err)
	}
	if _, err := idx.db.ExecContext(ctx, `ANALYZE nodes`); err != nil {
		t.Fatalf("ANALYZE: %v", err)
	}
	for _, tc := range cases[3:] {
		run(tc)
	}
}

// TestLightColumnsExcludeBlobs 轻量入口不带 BLOB，全量入口仍带。
//
// 输入：同一节点写入 FileReference 与 Thumb
// 输出：NodeByID 全量、Children/Child/ListPrefix 轻量
// 预期：轻量结果标量字段完整、两个 BLOB 为 nil；全量结果 BLOB 原样往返
func TestLightColumnsExcludeBlobs(t *testing.T) {
	ctx := context.Background()
	idx := newTestIndex(t)
	n := Node{
		ID: 7, Name: "a.bin", Size: 10, Sha256: "ab",
		FileReference: []byte("ref"), Thumb: []byte("thumb"),
	}
	if err := idx.PutNode(ctx, n); err != nil {
		t.Fatalf("PutNode: %v", err)
	}

	full, ok, err := idx.NodeByID(ctx, 7)
	if err != nil || !ok || string(full.FileReference) != "ref" || string(full.Thumb) != "thumb" {
		t.Fatalf("NodeByID=(%+v,%v,%v)", full, ok, err)
	}

	assertLight := func(where string, got Node) {
		t.Helper()
		if got.FileReference != nil || got.Thumb != nil {
			t.Fatalf("%s 应为轻量结果，BLOB 未排除: ref=%q thumb=%q", where, got.FileReference, got.Thumb)
		}
		if got.ID != 7 || got.Name != "a.bin" || got.Size != 10 || got.Sha256 != "ab" {
			t.Fatalf("%s 标量字段不完整: %+v", where, got)
		}
	}

	children, err := idx.Children(ctx, 0)
	if err != nil || len(children) != 1 {
		t.Fatalf("Children=(%v,%v)", children, err)
	}
	assertLight("Children", children[0])

	child, ok, err := idx.Child(ctx, 0, "a.bin")
	if err != nil || !ok {
		t.Fatalf("Child=(%+v,%v,%v)", child, ok, err)
	}
	assertLight("Child", child)

	prefix, err := idx.ListPrefix(ctx, "/")
	if err != nil || len(prefix) != 1 {
		t.Fatalf("ListPrefix=(%v,%v)", prefix, err)
	}
	assertLight("ListPrefix", prefix[0])
}

// BenchmarkChildren 基准：列一层 5000 个直接子项（走 idx_nodes_children）。
func BenchmarkChildren(b *testing.B) {
	idx, err := OpenMemory()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = idx.Close() })
	dirID := seedBigTree(b, idx, 5000)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		nodes, err := idx.Children(ctx, dirID)
		if err != nil {
			b.Fatal(err)
		}
		benchSink += int64(len(nodes))
	}
}

// BenchmarkListPrefix 基准：按路径范围列整棵子树（走 idx_nodes_path）。
func BenchmarkListPrefix(b *testing.B) {
	idx, err := OpenMemory()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = idx.Close() })
	seedBigTree(b, idx, 5000)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		nodes, err := idx.ListPrefix(ctx, "/big")
		if err != nil {
			b.Fatal(err)
		}
		benchSink += int64(len(nodes))
	}
}

// BenchmarkStats 基准：单次聚合全卷指标（走 idx_nodes_stats 覆盖索引）。
func BenchmarkStats(b *testing.B) {
	idx, err := OpenMemory()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = idx.Close() })
	seedBigTree(b, idx, 5000)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		st, err := idx.Stats(ctx)
		if err != nil {
			b.Fatal(err)
		}
		benchSink += int64(st.Nodes)
	}
}

// BenchmarkFindContent 基准：按 size+sha 找同内容文件（走 idx_nodes_content）。
func BenchmarkFindContent(b *testing.B) {
	idx, err := OpenMemory()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = idx.Close() })
	seedBigTree(b, idx, 5000)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		n, ok, err := idx.FindContent(ctx, "/big", 150, "sha-050")
		if err != nil {
			b.Fatal(err)
		}
		if ok {
			benchSink += int64(n.ID)
		}
	}
}

// BenchmarkSearchDir 基准：目录限定子串搜索（路径范围命中 idx_nodes_path）。
func BenchmarkSearchDir(b *testing.B) {
	idx, err := OpenMemory()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = idx.Close() })
	seedBigTree(b, idx, 5000)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		hits, err := idx.Search(ctx, "/big", "f000", 10)
		if err != nil {
			b.Fatal(err)
		}
		benchSink += int64(len(hits))
	}
}
