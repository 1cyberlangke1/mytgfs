package vfs

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"testing"

	"mytgfs/internal/index"
)

// TestMarkStreamWithBypassCacheUsesFullChunk verifies that a sequential download
// handle marked with both MarkStream() and BypassCache() uses the full configured
// chunk size (8 MiB -> 1 ReadRange call instead of 4), while pure MarkStream()
// (media preview, bypassCache == false) still caps at streamBlockMaxBytes (2 MiB).
func TestMarkStreamWithBypassCacheUsesFullChunk(t *testing.T) {
	const fileSize = 8 << 20
	const defaultChunk = 8 << 20

	content := bytes.Repeat([]byte("z"), fileSize)
	st := &rangedStore{fakeStore: newFakeStore(), content: content}

	idx := openBatch5VFSIndex(t)
	if err := idx.PutNode(t.Context(), index.Node{
		ID: 30, Name: "archive.bin", Path: "/archive.bin", Size: fileSize,
	}); err != nil {
		t.Fatal(err)
	}
	fsys := New(t.Context(), idx, st, defaultChunk, nil)
	fsys.cache = newBlockCache(32 << 20)

	// 1. MarkStream() + BypassCache(): sequential download should issue 1 x 8 MiB ReadRange.
	fDL, err := fsys.OpenFile(t.Context(), "/archive.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fDL.(interface{ MarkStream() }).MarkStream()
	fDL.(interface{ BypassCache() }).BypassCache()
	got, err := io.ReadAll(fDL)
	_ = fDL.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != fileSize {
		t.Fatalf("read len = %d, want %d", len(got), fileSize)
	}
	if len(st.reads) != 1 || st.reads[0].length != defaultChunk {
		t.Fatalf("MarkStream+BypassCache ReadRange calls = %+v, want 1 call of %d bytes", st.reads, defaultChunk)
	}

	// 2. Pure MarkStream() (bypassCache == false): media preview must still cap at 2 MiB.
	fPreview, err := fsys.OpenFile(t.Context(), "/archive.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fPreview.(interface{ MarkStream() }).MarkStream()
	buf := make([]byte, 16)
	if _, err := fPreview.Read(buf); err != nil {
		_ = fPreview.Close()
		t.Fatal(err)
	}
	_ = fPreview.Close()
	if len(st.reads) != 2 || st.reads[1].length != int(streamBlockMaxBytes) {
		t.Fatalf("pure MarkStream ReadRange calls = %+v, want second call of %d bytes", st.reads, streamBlockMaxBytes)
	}
}

func TestFormatBlockSFKeyMatchesSprintf(t *testing.T) {
	cases := []blockKey{
		{scope: 0, id: 0, offset: 0, index: 0, length: 0},
		{scope: 42, id: 123456789, offset: 8 << 20, index: 1, length: 8 << 20},
		{scope: math.MaxUint64, id: math.MaxInt, offset: math.MaxInt64, index: math.MaxInt64, length: math.MaxInt},
		{scope: 1, id: -1, offset: -1024, index: -2, length: -512},
	}
	for _, k := range cases {
		want := fmt.Sprintf("%d:%d:%d:%d:%d", k.scope, k.id, k.offset, k.index, k.length)
		if got := formatBlockSFKey(k); got != want {
			t.Fatalf("formatBlockSFKey(%+v) = %q, want %q", k, got, want)
		}
	}
}

var benchSFKeySink string

func BenchmarkBlockSFKeySprintf(b *testing.B) {
	key := blockKey{
		scope:  42,
		id:     123456789,
		offset: 8 << 20,
		index:  1,
		length: 8 << 20,
	}
	b.ReportAllocs()
	for b.Loop() {
		benchSFKeySink = fmt.Sprintf("%d:%d:%d:%d:%d", key.scope, key.id, key.offset, key.index, key.length)
	}
}

func BenchmarkFormatBlockSFKey(b *testing.B) {
	key := blockKey{
		scope:  42,
		id:     123456789,
		offset: 8 << 20,
		index:  1,
		length: 8 << 20,
	}
	b.ReportAllocs()
	for b.Loop() {
		benchSFKeySink = formatBlockSFKey(key)
	}
}
