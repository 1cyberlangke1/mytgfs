package index

import (
	"context"
	"sync"
	"testing"
)

func TestIndexRevMonotonicOnMutations(t *testing.T) {
	ctx := context.Background()
	idx, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()

	prev := idx.Rev()
	assertBumped := func(op string) {
		t.Helper()
		cur := idx.Rev()
		if cur <= prev {
			t.Fatalf("%s: rev did not increment (prev=%d cur=%d)", op, prev, cur)
		}
		prev = cur
	}
	assertUnchanged := func(op string) {
		t.Helper()
		if cur := idx.Rev(); cur != prev {
			t.Fatalf("%s: rev unexpectedly changed (prev=%d cur=%d)", op, prev, cur)
		}
	}

	// PutNode (directory + file)
	if err := idx.PutNode(ctx, Node{ID: 1, ParentID: 0, Name: "docs", IsDir: true, Mtime: 100}); err != nil {
		t.Fatalf("PutNode dir: %v", err)
	}
	assertBumped("PutNode dir")

	if err := idx.PutNode(ctx, Node{ID: 2, ParentID: 1, Name: "a.txt", Size: 10, Mtime: 101}); err != nil {
		t.Fatalf("PutNode file: %v", err)
	}
	assertBumped("PutNode file")

	// Read-only queries must not change rev.
	if _, _, err := idx.NodeByID(ctx, 2); err != nil {
		t.Fatalf("NodeByID: %v", err)
	}
	if _, err := idx.ListPrefix(ctx, "/"); err != nil {
		t.Fatalf("ListPrefix: %v", err)
	}
	if _, err := idx.Stats(ctx); err != nil {
		t.Fatalf("Stats: %v", err)
	}
	assertUnchanged("read-only queries")

	// Failed/rolled-back writes must not change rev.
	if err := idx.PutNode(ctx, Node{ID: 3, ParentID: 999, Name: "orphan.txt"}); err == nil {
		t.Fatalf("expected error for missing parent")
	}
	assertUnchanged("failed PutNode")

	if _, _, err := idx.MoveNode(ctx, 999, 0, "nope"); err == nil {
		t.Fatalf("expected error for moving missing node")
	}
	assertUnchanged("failed MoveNode")

	// MoveNode
	if _, _, err := idx.MoveNode(ctx, 2, 1, "b.txt"); err != nil {
		t.Fatalf("MoveNode: %v", err)
	}
	assertBumped("MoveNode")

	// CommitUploadedNode
	if err := idx.PutPendingDone(ctx, PendingDone{Path: "/docs/b.txt", MessageID: 4, Size: 20, Mtime: 102}); err != nil {
		t.Fatalf("PutPendingDone: %v", err)
	}
	if err := idx.CommitUploadedNode(ctx, 2, Node{ID: 4, ParentID: 1, Name: "b.txt", Size: 20, Mtime: 102}, "/docs/b.txt"); err != nil {
		t.Fatalf("CommitUploadedNode: %v", err)
	}
	assertBumped("CommitUploadedNode")

	// DeleteNode (id<=0 is no-op, id>0 bumps)
	if err := idx.DeleteNode(ctx, 0); err != nil {
		t.Fatalf("DeleteNode(0): %v", err)
	}
	assertUnchanged("DeleteNode(0)")

	if err := idx.DeleteNode(ctx, 4); err != nil {
		t.Fatalf("DeleteNode(4): %v", err)
	}
	assertBumped("DeleteNode(4)")

	// DeleteSubtree
	if err := idx.PutNode(ctx, Node{ID: 5, ParentID: 1, Name: "c.txt", Size: 30, Mtime: 103}); err != nil {
		t.Fatalf("PutNode c.txt: %v", err)
	}
	assertBumped("PutNode c.txt")

	if _, err := idx.DeleteSubtree(ctx, 1); err != nil {
		t.Fatalf("DeleteSubtree: %v", err)
	}
	assertBumped("DeleteSubtree")

	// ReplaceAllNodes
	if err := idx.ReplaceAllNodes(ctx, []Node{
		{ID: 10, ParentID: 0, Name: "x.txt", Path: "/x.txt", Size: 1, Mtime: 200},
	}); err != nil {
		t.Fatalf("ReplaceAllNodes: %v", err)
	}
	assertBumped("ReplaceAllNodes")

	// ClearNodes
	if err := idx.ClearNodes(ctx); err != nil {
		t.Fatalf("ClearNodes: %v", err)
	}
	assertBumped("ClearNodes")
}

func TestIndexRevConcurrentReadWrite(t *testing.T) {
	ctx := context.Background()
	idx, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()

	const writers = 4
	const ops = 25
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func(base int) {
			defer wg.Done()
			for j := range ops {
				id := base*1000 + j + 1
				_ = idx.PutNode(ctx, Node{ID: id, ParentID: 0, Name: "f" + string(rune('a'+(id%26))) + string(rune('0'+(j%10))) + string(rune('0'+(base%10))), Size: int64(j), Mtime: int64(j)})
				_ = idx.Rev()
			}
		}(w)
	}
	wg.Wait()
	if got := idx.Rev(); got == 0 {
		t.Fatalf("expected non-zero rev after concurrent writes")
	}
}
