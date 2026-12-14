package index

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestPutNodeAtomicOverwriteSubtree 校验 PutNode 同名覆盖在单事务内原子清理旧子树。
func TestPutNodeAtomicOverwriteSubtree(t *testing.T) {
	idx, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()
	ctx := context.Background()

	// 先建一个含多级子节点的目录 /target
	seed := []Node{
		{ID: 10, ParentID: 0, Name: "target", IsDir: true},
		{ID: 11, ParentID: 10, Name: "sub", IsDir: true},
		{ID: 12, ParentID: 11, Name: "leaf.txt", IsDir: false, Size: 42},
		{ID: 20, ParentID: 0, Name: "keep.txt", IsDir: false, Size: 7},
	}
	for _, n := range seed {
		if err := idx.PutNode(ctx, n); err != nil {
			t.Fatalf("seed PutNode(%d): %v", n.ID, err)
		}
	}

	// 用新 ID 的文件覆盖同名目录 /target
	if err := idx.PutNode(ctx, Node{
		ID:       30,
		ParentID: 0,
		Name:     "target",
		IsDir:    false,
		Size:     99,
		Sha256:   "deadbeef",
	}); err != nil {
		t.Fatalf("overwrite PutNode: %v", err)
	}

	// 旧目录与子孙全部被清除，无孤儿节点
	for _, oldID := range []int{10, 11, 12} {
		if _, ok, err := idx.NodeByID(ctx, oldID); err != nil || ok {
			t.Fatalf("old node %d should be deleted, got ok=%v err=%v", oldID, ok, err)
		}
	}
	got, ok, err := idx.NodeByPath(ctx, "/target")
	if err != nil || !ok {
		t.Fatalf("NodeByPath(/target) = (%+v, %v, %v)", got, ok, err)
	}
	if got.ID != 30 || got.IsDir || got.Size != 99 {
		t.Fatalf("unexpected overwritten node: %+v", got)
	}
	// 无关节点保持完好
	if _, ok, err := idx.NodeByID(ctx, 20); err != nil || !ok {
		t.Fatalf("unrelated node 20 missing: ok=%v err=%v", ok, err)
	}
}

// TestDerivePathAndIsDescendantLightQueries 校验轻量标量查询在父节点带大 BLOB 时行为一致。
func TestDerivePathAndIsDescendantLightQueries(t *testing.T) {
	idx, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()
	ctx := context.Background()

	bigBlob := bytes.Repeat([]byte{0xAB}, 64<<10)
	if err := idx.PutNode(ctx, Node{
		ID: 1, ParentID: 0, Name: "rootdir", IsDir: true,
		FileReference: bigBlob, Thumb: bigBlob,
	}); err != nil {
		t.Fatalf("PutNode 1: %v", err)
	}
	if err := idx.PutNode(ctx, Node{
		ID: 2, ParentID: 1, Name: "child", IsDir: true,
		FileReference: bigBlob, Thumb: bigBlob,
	}); err != nil {
		t.Fatalf("PutNode 2: %v", err)
	}
	if err := idx.PutNode(ctx, Node{
		ID: 3, ParentID: 2, Name: "doc.bin", IsDir: false, Size: 123,
	}); err != nil {
		t.Fatalf("PutNode 3: %v", err)
	}

	got, ok, err := idx.NodeByID(ctx, 3)
	if err != nil || !ok || got.Path != "/rootdir/child/doc.bin" {
		t.Fatalf("derived path = %q (ok=%v err=%v)", got.Path, ok, err)
	}
	if _, err := idx.derivePath(ctx, 9999, "orphan.txt"); err == nil {
		t.Fatal("expected error for missing parent")
	}

	desc, err := idx.IsDescendant(ctx, 1, 3)
	if err != nil || !desc {
		t.Fatalf("IsDescendant(1, 3) = (%v, %v), want (true, nil)", desc, err)
	}
	desc, err = idx.IsDescendant(ctx, 3, 1)
	if err != nil || desc {
		t.Fatalf("IsDescendant(3, 1) = (%v, %v), want (false, nil)", desc, err)
	}
	desc, err = idx.IsDescendant(ctx, 1, 9999)
	if err != nil || desc {
		t.Fatalf("IsDescendant(1, 9999) = (%v, %v), want (false, nil)", desc, err)
	}
}

// TestDSNIncludesTempStoreMemory 校验 SQLite DSN 包含 _pragma=temp_store(MEMORY)。
func TestDSNIncludesTempStoreMemory(t *testing.T) {
	p := filepath.Join(t.TempDir(), "idx.db")
	dsn := dsnFor(p)
	if !strings.Contains(dsn, "_pragma=temp_store(MEMORY)") {
		t.Fatalf("dsn missing temp_store(MEMORY): %q", dsn)
	}
	idx, err := Open(p)
	if err != nil {
		t.Fatalf("Open(%q): %v", p, err)
	}
	defer idx.Close()
	var tempStore int
	if err := idx.DB().QueryRow(`PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatalf("PRAGMA temp_store: %v", err)
	}
	if tempStore != 2 {
		t.Fatalf("PRAGMA temp_store = %d, want 2 (MEMORY)", tempStore)
	}
}
