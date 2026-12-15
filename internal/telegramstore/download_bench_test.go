package telegramstore

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/gotd/td/tg"
)

// TestReadRangeIntoAlignsAndReusesBuffer verifies that ReadRangeInto writes
// exact aligned slices into a caller-provided buffer and supports safe reuse.
func TestReadRangeIntoAlignsAndReusesBuffer(t *testing.T) {
	api := newFakeAPI()
	s := newTestStore(api)
	api.fileData = make([]byte, 5000)
	for i := range api.fileData {
		api.fileData[i] = byte(i % 251)
	}
	p := &Part{DocumentID: 1, AccessHash: 2, FileReference: []byte{9}, Size: int64(len(api.fileData))}

	dst := make([]byte, 1200)
	n, err := s.ReadRangeInto(context.Background(), p, 1500, dst, nil)
	if err != nil {
		t.Fatalf("first ReadRangeInto: %v", err)
	}
	if n != 1200 || !bytes.Equal(dst, api.fileData[1500:2700]) {
		t.Fatalf("first ReadRangeInto mismatch: n=%d", n)
	}

	// Reuse the exact same backing slice for a second range read.
	n, err = s.ReadRangeInto(context.Background(), p, 300, dst[:900], nil)
	if err != nil {
		t.Fatalf("second ReadRangeInto: %v", err)
	}
	if n != 900 || !bytes.Equal(dst[:900], api.fileData[300:1200]) {
		t.Fatalf("second ReadRangeInto mismatch: n=%d", n)
	}

	// Zero-length read is a no-op.
	if n, err := s.ReadRangeInto(context.Background(), p, 0, dst[:0], nil); err != nil || n != 0 {
		t.Fatalf("zero ReadRangeInto = (%d, %v), want (0, nil)", n, err)
	}

	// Out-of-bounds rejected before RPC.
	before := len(api.getFile)
	if _, err := s.ReadRangeInto(context.Background(), p, 4500, dst, nil); !errors.Is(err, ErrBadRange) {
		t.Fatalf("out of bounds err = %v, want ErrBadRange", err)
	}
	if len(api.getFile) != before {
		t.Fatal("out of bounds should not issue getFile")
	}
}

// TestReadRangeIntoConcurrentRaceFree verifies concurrent ReadRangeInto calls
// into distinct caller buffers pass under -race.
func TestReadRangeIntoConcurrentRaceFree(t *testing.T) {
	const size = 3 << 20
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*31 + 7) & 0xff)
	}
	s := newTestStore(&benchReadAPI{data: data})
	p := &Part{DocumentID: 1, AccessHash: 2, FileReference: []byte{1}, Size: size}

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			for round := range 3 {
				off := int64((id+round)%3) * (1 << 20)
				n, err := s.ReadRangeInto(context.Background(), p, off, buf, nil)
				if err != nil {
					t.Errorf("ReadRangeInto(off=%d): %v", off, err)
					return
				}
				if n != len(buf) || !bytes.Equal(buf, data[off:off+int64(len(buf))]) {
					t.Errorf("ReadRangeInto(off=%d) data mismatch", off)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

// benchReadAPI is a minimal allocation-free API stub for ReadRange benchmarks.
type benchReadAPI struct {
	fakeAPI
	data []byte
}

func (b *benchReadAPI) UploadGetFile(_ context.Context, req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	start := int(req.Offset)
	if start >= len(b.data) {
		return &tg.UploadFile{Bytes: nil}, nil
	}
	end := min(start+req.Limit, len(b.data))
	return &tg.UploadFile{Bytes: b.data[start:end]}, nil
}

func BenchmarkReadRange_8MiB(b *testing.B) {
	const blockSize = 8 << 20
	data := make([]byte, blockSize)
	s := newTestStore(&benchReadAPI{data: data})
	p := &Part{DocumentID: 1, AccessHash: 2, FileReference: []byte{1}, Size: blockSize}
	ctx := context.Background()

	b.ReportAllocs()
	b.SetBytes(blockSize)
	for b.Loop() {
		buf, err := s.ReadRange(ctx, p, 0, blockSize, nil)
		if err != nil || len(buf) != blockSize {
			b.Fatalf("ReadRange: len=%d err=%v", len(buf), err)
		}
	}
}

func BenchmarkReadRangeInto_8MiB(b *testing.B) {
	const blockSize = 8 << 20
	data := make([]byte, blockSize)
	s := newTestStore(&benchReadAPI{data: data})
	p := &Part{DocumentID: 1, AccessHash: 2, FileReference: []byte{1}, Size: blockSize}
	ctx := context.Background()
	dst := make([]byte, blockSize)

	b.ReportAllocs()
	b.SetBytes(blockSize)
	for b.Loop() {
		n, err := s.ReadRangeInto(ctx, p, 0, dst, nil)
		if err != nil || n != blockSize {
			b.Fatalf("ReadRangeInto: n=%d err=%v", n, err)
		}
	}
}
