package index

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"testing"
)

func makeBenchNodes(count int) []Node {
	nodes := make([]Node, 0, count)
	const dirs = 20
	for d := 1; d <= dirs && len(nodes) < count; d++ {
		name := fmt.Sprintf("dir_%02d", d)
		nodes = append(nodes, Node{
			ID:       d,
			ParentID: 0,
			Name:     name,
			IsDir:    true,
			Path:     "/" + name,
			Mtime:    1700000000 + int64(d),
		})
	}
	for id := dirs + 1; len(nodes) < count; id++ {
		parent := (id % dirs) + 1
		name := fmt.Sprintf("file_%05d.bin", id)
		nodes = append(nodes, Node{
			ID:            id,
			ParentID:      parent,
			Name:          name,
			IsDir:         false,
			Path:          fmt.Sprintf("/dir_%02d/%s", parent, name),
			DocumentID:    int64(100000 + id),
			AccessHash:    int64(900000 + id),
			FileReference: []byte{1, 2, 3, 4},
			Size:          int64(id * 1024),
			Mtime:         1700000000 + int64(id),
			Sha256:        fmt.Sprintf("%064x", id),
			Thumb:         []byte("t"),
		})
	}
	return nodes
}

func replaceAllNodesSingleRowBaseline(ctx context.Context, idx *Index, nodes []Node) error {
	return idx.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM nodes`); err != nil {
			return err
		}
		if len(nodes) == 0 {
			return nil
		}
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO nodes(id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, n := range nodes {
			isDir := 0
			if n.IsDir {
				isDir = 1
			}
			if _, err := stmt.ExecContext(ctx,
				n.ID, n.ParentID, n.Name, isDir, n.Path, n.DocumentID, n.AccessHash,
				n.FileReference, n.Size, n.Mtime, n.Sha256, n.Thumb); err != nil {
				return err
			}
		}
		return nil
	})
}

func BenchmarkReplaceAllNodes_SingleRowPrepared_2000(b *testing.B) {
	ctx := context.Background()
	idx, err := OpenMemory()
	if err != nil {
		b.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()
	nodes := makeBenchNodes(2000)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := replaceAllNodesSingleRowBaseline(ctx, idx, nodes); err != nil {
			b.Fatalf("single-row replace: %v", err)
		}
	}
}

func BenchmarkReplaceAllNodes_Batched64_2000(b *testing.B) {
	ctx := context.Background()
	idx, err := OpenMemory()
	if err != nil {
		b.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()
	nodes := makeBenchNodes(2000)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := idx.ReplaceAllNodes(ctx, nodes); err != nil {
			b.Fatalf("ReplaceAllNodes: %v", err)
		}
	}
}

func TestReplaceAllNodesBatchEdges(t *testing.T) {
	ctx := context.Background()
	idx := newTestIndex(t)

	for _, count := range []int{0, 1, 63, 64, 65, 128, 130, 2000} {
		nodes := makeBenchNodes(count)
		if err := idx.ReplaceAllNodes(ctx, nodes); err != nil {
			t.Fatalf("ReplaceAllNodes(%d): %v", count, err)
		}
		got, err := idx.ListPrefix(ctx, "/")
		if err != nil {
			t.Fatalf("ListPrefix(%d): %v", count, err)
		}
		if len(got) != count {
			t.Fatalf("count=%d: got %d rows", count, len(got))
		}
		if count > 0 {
			last := nodes[count-1]
			row, ok, err := idx.NodeByID(ctx, last.ID)
			if err != nil || !ok {
				t.Fatalf("count=%d: NodeByID(%d) = (%v, %v)", count, last.ID, ok, err)
			}
			if row.Path != last.Path || row.Size != last.Size || row.Sha256 != last.Sha256 || !bytes.Equal(row.Thumb, last.Thumb) {
				t.Fatalf("count=%d: row mismatch got=%+v want=%+v", count, row, last)
			}
		}
	}
}
