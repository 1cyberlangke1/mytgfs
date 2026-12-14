package fm

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"

	"mytgfs/internal/index"
	"mytgfs/internal/vfs"
)

type indexBackedFS struct {
	vfs.FS
	idx       *index.Index
	openCalls int
}

func (f *indexBackedFS) Index() *index.Index { return f.idx }

func (f *indexBackedFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (vfs.File, error) {
	f.openCalls++
	return nil, os.ErrNotExist
}

func (f *indexBackedFS) Stat(ctx context.Context, name string) (fs.FileInfo, error) {
	return nil, os.ErrNotExist
}

type plainFS struct {
	vfs.FS
}

// TestManagerListAllUsesSingleIndexQuery 校验 Manager.ListAll 直走 idx.ListPrefix("/") 不触发 OpenFile。
func TestManagerListAllUsesSingleIndexQuery(t *testing.T) {
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()
	ctx := context.Background()

	nodes := []index.Node{
		{ID: 1, ParentID: 0, Name: "a", IsDir: true, Mtime: 100},
		{ID: 2, ParentID: 1, Name: "b", IsDir: true, Mtime: 200},
		{ID: 3, ParentID: 2, Name: "c.txt", IsDir: false, Size: 55, Mtime: 300},
		{ID: 4, ParentID: 0, Name: "root.bin", IsDir: false, Size: 12, Mtime: 400},
	}
	for _, n := range nodes {
		if err := idx.PutNode(ctx, n); err != nil {
			t.Fatalf("PutNode(%d): %v", n.ID, err)
		}
	}

	bfs := &indexBackedFS{idx: idx}
	m := New(bfs)
	got, err := m.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if bfs.openCalls != 0 {
		t.Fatalf("ListAll called OpenFile %d times, want 0", bfs.openCalls)
	}
	if len(got) != 4 {
		t.Fatalf("len(ListAll) = %d, want 4: %+v", len(got), got)
	}
	if got[0].Path != "/a" || !got[0].Dir || got[2].Path != "/a/b/c.txt" || got[2].Size != 55 {
		t.Fatalf("unexpected ListAll entries: %+v", got)
	}
}

// TestManagerListAllUnsupportedFallback 校验无索引底层时返回 errors.ErrUnsupported。
func TestManagerListAllUnsupportedFallback(t *testing.T) {
	m := New(&plainFS{})
	if _, err := m.ListAll(context.Background()); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("ListAll err = %v, want errors.ErrUnsupported", err)
	}
}
