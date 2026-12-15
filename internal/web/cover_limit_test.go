package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// countingRepeatReader streams up to total bytes without allocating them up front
// and tracks how many bytes were actually pulled by the caller.
type countingRepeatReader struct {
	prefix []byte
	total  int64
	read   int64
}

func (r *countingRepeatReader) Read(p []byte) (int, error) {
	if r.read >= r.total {
		return 0, io.EOF
	}
	remain := r.total - r.read
	n := len(p)
	if int64(n) > remain {
		n = int(remain)
	}
	for i := 0; i < n; i++ {
		pos := r.read + int64(i)
		if pos < int64(len(r.prefix)) {
			p[i] = r.prefix[pos]
		} else {
			p[i] = 0x41
		}
	}
	r.read += int64(n)
	return n, nil
}

type failingReader struct {
	err error
}

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

type stubCoverSource struct {
	setCalled bool
}

func (s *stubCoverSource) HasVolume(name string) bool { return name == "demo" }
func (s *stubCoverSource) CoverVersion(context.Context, string) (string, error) {
	return "", nil
}
func (s *stubCoverSource) CoverImage(context.Context, string) ([]byte, string, error) {
	return nil, "", nil
}
func (s *stubCoverSource) SetCover(context.Context, string, []byte) error {
	s.setCalled = true
	return nil
}
func (s *stubCoverSource) Title(context.Context, string) (string, error)   { return "demo", nil }
func (s *stubCoverSource) SetTitle(context.Context, string, string) error { return nil }

func TestReadBoundedBodyExactAndOversized(t *testing.T) {
	const limit = 1024

	// Exact limit succeeds.
	exact := bytes.Repeat([]byte{'x'}, limit)
	got, err := readBoundedBody(httptest.NewRecorder(), io.NopCloser(bytes.NewReader(exact)), limit)
	if err != nil {
		t.Fatalf("exact limit returned error: %v", err)
	}
	if len(got) != limit {
		t.Fatalf("len(got) = %d, want %d", len(got), limit)
	}

	// Oversized stream is rejected cleanly and bounded to at most limit+1 bytes read.
	huge := &countingRepeatReader{total: 1 << 30} // 1 GiB virtual stream
	_, err = readBoundedBody(httptest.NewRecorder(), io.NopCloser(huge), limit)
	if !errors.Is(err, errBodyTooLarge) {
		t.Fatalf("oversized err = %v, want errBodyTooLarge", err)
	}
	if huge.read > limit+1 {
		t.Fatalf("read %d bytes from oversized stream, want <= %d", huge.read, limit+1)
	}

	// Underlying read error is preserved (not misclassified as too large).
	boom := errors.New("read failed")
	_, err = readBoundedBody(httptest.NewRecorder(), io.NopCloser(failingReader{err: boom}), limit)
	if !errors.Is(err, boom) {
		t.Fatalf("failing reader err = %v, want %v", err, boom)
	}
}

func TestUploadCoverRejectsOversizedStreamBounded(t *testing.T) {
	src := &stubCoverSource{}
	h := handleVolumeCover(src, false)

	huge := &countingRepeatReader{
		prefix: []byte{0xFF, 0xD8, 0xFF, 0xE0},
		total:  maxCoverUpload + (64 << 20),
	}
	req := httptest.NewRequest(http.MethodPost, "/api/cover?vol=demo", io.NopCloser(huge))
	rec := httptest.NewRecorder()
	h(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/cover oversize status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if src.setCalled {
		t.Fatal("SetCover must not be called for oversized upload")
	}
	if huge.read > maxCoverUpload+1 {
		t.Fatalf("read %d bytes from oversized cover stream, want <= %d", huge.read, maxCoverUpload+1)
	}
}

func TestPosterRejectsOversizedStreamBounded(t *testing.T) {
	h := handleAPIPoster(t.TempDir(), false)

	huge := &countingRepeatReader{
		prefix: []byte{0xFF, 0xD8, 0xFF, 0xE0},
		total:  maxPosterBytes + (64 << 20),
	}
	req := httptest.NewRequest(http.MethodPost, "/api/poster?vol=demo&path=/clip.mp4&v=1", io.NopCloser(huge))
	rec := httptest.NewRecorder()
	h(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/poster oversize status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if huge.read > maxPosterBytes+1 {
		t.Fatalf("read %d bytes from oversized poster stream, want <= %d", huge.read, maxPosterBytes+1)
	}
}
