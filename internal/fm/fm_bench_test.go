package fm

import (
	"bytes"
	"io"
	"testing"
)

// plainReader hides io.WriterTo so io.Copy and io.CopyBuffer both exercise
// the streaming read/write buffer loop.
type plainReader struct {
	r io.Reader
}

func (p plainReader) Read(b []byte) (int, error) {
	return p.r.Read(b)
}

// plainWriter hides io.ReaderFrom so io.Copy and io.CopyBuffer both exercise
// the streaming read/write buffer loop.
type plainWriter struct {
	writes int
}

func (w *plainWriter) Write(p []byte) (int, error) {
	w.writes++
	return len(p), nil
}

const benchCopyPayloadSize = 4 << 20 // 4 MiB

func BenchmarkCopy_32K_IOCopy(b *testing.B) {
	payload := make([]byte, benchCopyPayloadSize)
	for i := range payload {
		payload[i] = byte(i)
	}
	var dst plainWriter
	var src bytes.Reader

	b.SetBytes(benchCopyPayloadSize)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		src.Reset(payload)
		if _, err := io.Copy(&dst, plainReader{r: &src}); err != nil {
			b.Fatalf("io.Copy: %v", err)
		}
	}
}

func BenchmarkCopy_256K_PooledCopyBuffer(b *testing.B) {
	payload := make([]byte, benchCopyPayloadSize)
	for i := range payload {
		payload[i] = byte(i)
	}
	var dst plainWriter
	var src bytes.Reader

	b.SetBytes(benchCopyPayloadSize)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		src.Reset(payload)
		if _, err := copyPooled(&dst, plainReader{r: &src}); err != nil {
			b.Fatalf("copyPooled: %v", err)
		}
	}
}
