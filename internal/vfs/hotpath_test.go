package vfs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"mytgfs/internal/index"
	"mytgfs/internal/telegramstore"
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

// allocReadStore simulates the legacy ReadRange path that allocates a new slice per block.
type allocReadStore struct {
	*fakeStore
	content []byte
}

func (s *allocReadStore) ReadRange(_ context.Context, _ *telegramstore.Part, offset int64, length int, _ func(int64)) ([]byte, error) {
	out := make([]byte, length)
	copy(out, s.content[offset:offset+int64(length)])
	return out, nil
}

// zeroAllocReadStore implements ReadRangeInto for zero-allocation buffer reuse.
type zeroAllocReadStore struct {
	*allocReadStore
	intoCalls atomic.Int64
}

func (s *zeroAllocReadStore) ReadRangeInto(_ context.Context, _ *telegramstore.Part, offset int64, dst []byte, _ func(int64)) (int, error) {
	s.intoCalls.Add(1)
	n := copy(dst, s.content[offset:])
	return n, nil
}

// TestBypassCacheUsesReadRangeInto verifies that BypassCache sequential reads
// use ReadRangeInto with pooled buffer reuse and remain race-free concurrently.
func TestBypassCacheUsesReadRangeInto(t *testing.T) {
	const blockSize = 1 << 20
	const fileSize = 3 * blockSize

	content := make([]byte, fileSize)
	for i := range content {
		content[i] = byte((i*17 + 3) & 0xff)
	}
	st := &zeroAllocReadStore{allocReadStore: &allocReadStore{fakeStore: newFakeStore(), content: content}}
	idx := openBatch5VFSIndex(t)
	if err := idx.PutNode(t.Context(), index.Node{
		ID: 40, Name: "stream.bin", Path: "/stream.bin", Size: fileSize,
	}); err != nil {
		t.Fatal(err)
	}
	fsys := New(t.Context(), idx, st, blockSize, nil)
	fsys.cache = newBlockCache(32 << 20)

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := fsys.OpenFile(t.Context(), "/stream.bin", os.O_RDONLY, 0)
			if err != nil {
				t.Errorf("OpenFile: %v", err)
				return
			}
			defer f.Close()
			f.(interface{ BypassCache() }).BypassCache()
			got, err := io.ReadAll(f)
			if err != nil {
				t.Errorf("ReadAll: %v", err)
				return
			}
			if !bytes.Equal(got, content) {
				t.Errorf("content mismatch: got %d bytes", len(got))
			}
		}()
	}
	wg.Wait()

	if calls := st.intoCalls.Load(); calls != 4*3 {
		t.Fatalf("ReadRangeInto calls = %d, want %d", calls, 4*3)
	}
}

func BenchmarkVFSBypassCacheReadRange(b *testing.B) {
	const blockSize = 8 << 20
	const fileSize = 16 << 20

	content := make([]byte, fileSize)
	st := &allocReadStore{fakeStore: newFakeStore(), content: content}
	idx, err := index.Open(b.TempDir() + "/index.db")
	if err != nil {
		b.Fatal(err)
	}
	defer idx.Close()
	if err := idx.PutNode(b.Context(), index.Node{
		ID: 41, Name: "big.bin", Path: "/big.bin", Size: fileSize,
	}); err != nil {
		b.Fatal(err)
	}
	fsys := New(b.Context(), idx, st, blockSize, nil)
	fsys.cache = newBlockCache(32 << 20)
	scratch := make([]byte, 256<<10)

	b.ReportAllocs()
	b.SetBytes(fileSize)
	for b.Loop() {
		f, err := fsys.OpenFile(b.Context(), "/big.bin", os.O_RDONLY, 0)
		if err != nil {
			b.Fatal(err)
		}
		f.(interface{ BypassCache() }).BypassCache()
		if _, err := io.CopyBuffer(io.Discard, f, scratch); err != nil {
			_ = f.Close()
			b.Fatal(err)
		}
		_ = f.Close()
	}
}

func BenchmarkVFSBypassCacheReadRangeInto(b *testing.B) {
	const blockSize = 8 << 20
	const fileSize = 16 << 20

	content := make([]byte, fileSize)
	st := &zeroAllocReadStore{allocReadStore: &allocReadStore{fakeStore: newFakeStore(), content: content}}
	idx, err := index.Open(b.TempDir() + "/index.db")
	if err != nil {
		b.Fatal(err)
	}
	defer idx.Close()
	if err := idx.PutNode(b.Context(), index.Node{
		ID: 42, Name: "big.bin", Path: "/big.bin", Size: fileSize,
	}); err != nil {
		b.Fatal(err)
	}
	fsys := New(b.Context(), idx, st, blockSize, nil)
	fsys.cache = newBlockCache(32 << 20)
	scratch := make([]byte, 256<<10)

	b.ReportAllocs()
	b.SetBytes(fileSize)
	for b.Loop() {
		f, err := fsys.OpenFile(b.Context(), "/big.bin", os.O_RDONLY, 0)
		if err != nil {
			b.Fatal(err)
		}
		f.(interface{ BypassCache() }).BypassCache()
		if _, err := io.CopyBuffer(io.Discard, f, scratch); err != nil {
			_ = f.Close()
			b.Fatal(err)
		}
		_ = f.Close()
	}
}
