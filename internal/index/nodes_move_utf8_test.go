package index

import (
	"context"
	"testing"
)

// TestMoveNodeUTF8Subtree verifies moving a non-ASCII directory preserves child paths.
func TestMoveNodeUTF8Subtree(t *testing.T) {
	ctx := context.Background()
	idx := newTestIndex(t)
	if err := idx.PutNode(ctx, Node{ID: 1, Name: "照片", IsDir: true}); err != nil {
		t.Fatalf("PutNode /照片: %v", err)
	}
	if err := idx.PutNode(ctx, Node{ID: 2, ParentID: 1, Name: "a.jpg", Path: "/照片/a.jpg"}); err != nil {
		t.Fatalf("PutNode /照片/a.jpg: %v", err)
	}
	if err := idx.PutNode(ctx, Node{ID: 3, ParentID: 1, Name: "子目录", IsDir: true, Path: "/照片/子目录"}); err != nil {
		t.Fatalf("PutNode /照片/子目录: %v", err)
	}
	if err := idx.PutNode(ctx, Node{ID: 4, ParentID: 3, Name: "b.png", Path: "/照片/子目录/b.png"}); err != nil {
		t.Fatalf("PutNode /照片/子目录/b.png: %v", err)
	}

	oldPath, newPath, err := idx.MoveNode(ctx, 1, 0, "相册")
	if err != nil {
		t.Fatalf("MoveNode: %v", err)
	}
	if oldPath != "/照片" || newPath != "/相册" {
		t.Fatalf("MoveNode paths = (%q, %q), want (/照片, /相册)", oldPath, newPath)
	}

	checks := []struct {
		id   int
		want string
	}{
		{1, "/相册"},
		{2, "/相册/a.jpg"},
		{3, "/相册/子目录"},
		{4, "/相册/子目录/b.png"},
	}
	for _, tc := range checks {
		got, ok, err := idx.NodeByID(ctx, tc.id)
		if err != nil || !ok {
			t.Fatalf("NodeByID(%d) = (%+v, %v, %v)", tc.id, got, ok, err)
		}
		if got.Path != tc.want {
			t.Fatalf("Node %d path = %q, want %q", tc.id, got.Path, tc.want)
		}
	}
}
