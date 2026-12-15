package web

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/push"
)

func makeLargeFilesHandler(t testing.TB, count int) http.Handler {
	t.Helper()
	entries := make([]fm.AllEntry, 0, count)
	base := time.Unix(1700000000, 0).UTC()
	for i := range count {
		dir := fmt.Sprintf("/photos/2026/batch-%02d", i%20)
		entries = append(entries, fm.AllEntry{
			Path: fmt.Sprintf("%s/IMG_%05d.jpg", dir, i),
			Dir:  false,
			Size: int64(1024 * (i%500 + 1)),
			Mod:  base.Add(time.Duration(i) * time.Second),
		})
	}
	f := &allListFakeFiles{
		fakeFiles:  newFakeFiles(),
		allEntries: entries,
	}
	cfgPath := t.TempDir() + "/config.toml"
	return NewHandler(cfgPath, Options{
		Files: func(vol string) (fm.Files, bool) {
			if vol == "v1" {
				return f, true
			}
			return nil, false
		},
		Volumes:  func() []string { return []string{"v1"} },
		ThumbDir: t.TempDir(),
	})
}

func TestGzipJSONFilesAllAndETag304(t *testing.T) {
	h := makeLargeFilesHandler(t, 200)

	// 1. Plain client (no Accept-Encoding) receives uncompressed JSON.
	recPlain := httptest.NewRecorder()
	reqPlain := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	h.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusOK {
		t.Fatalf("plain status = %d, want 200", recPlain.Code)
	}
	if got := recPlain.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("plain Content-Encoding = %q, want empty", got)
	}
	plainBytes := recPlain.Body.Bytes()
	etag := recPlain.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag on plain response")
	}

	// 2. Gzip client receives compressed JSON with >= 80% wire reduction.
	recGzip := httptest.NewRecorder()
	reqGzip := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqGzip.Header.Set("Accept-Encoding", "gzip, deflate")
	h.ServeHTTP(recGzip, reqGzip)
	if recGzip.Code != http.StatusOK {
		t.Fatalf("gzip status = %d, want 200", recGzip.Code)
	}
	if got := recGzip.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("gzip Content-Encoding = %q, want gzip", got)
	}
	if vary := recGzip.Header().Get("Vary"); !strings.Contains(strings.ToLower(vary), "accept-encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", vary)
	}
	if gotTag := recGzip.Header().Get("ETag"); gotTag != etag {
		t.Fatalf("gzip ETag = %q, want %q", gotTag, etag)
	}
	gzWireLen := recGzip.Body.Len()
	reduction := 1.0 - float64(gzWireLen)/float64(len(plainBytes))
	if reduction < 0.80 {
		t.Fatalf("wire reduction = %.2f%% (plain=%d, gzip=%d), want >= 80%%", reduction*100, len(plainBytes), gzWireLen)
	}

	gr, err := gzip.NewReader(recGzip.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	if err := gr.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	if string(decompressed) != string(plainBytes) {
		t.Fatalf("decompressed JSON differs from plain JSON (len %d vs %d)", len(decompressed), len(plainBytes))
	}

	// 3. ETag / 304 Not Modified still works with Accept-Encoding: gzip.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", etag)
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("304 status = %d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("304 body len = %d, want 0", rec304.Body.Len())
	}
	if got := rec304.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("304 Content-Encoding = %q, want empty", got)
	}
	if gotTag := rec304.Header().Get("ETag"); gotTag != etag {
		t.Fatalf("304 ETag = %q, want %q", gotTag, etag)
	}

	// 4. Client with gzip;q=0 must NOT receive gzip.
	recQ0 := httptest.NewRecorder()
	reqQ0 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqQ0.Header.Set("Accept-Encoding", "gzip;q=0")
	h.ServeHTTP(recQ0, reqQ0)
	if got := recQ0.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("q=0 Content-Encoding = %q, want empty", got)
	}
}

type cancelOnFlushRecorder struct {
	*httptest.ResponseRecorder
	onFlush func()
	flushed int
}

func (r *cancelOnFlushRecorder) Flush() {
	r.flushed++
	r.ResponseRecorder.Flush()
	if r.onFlush != nil {
		r.onFlush()
	}
}

func TestGzipSkipsSmallJSONAndSSE(t *testing.T) {
	// Small JSON (< 1 KiB) should not be gzipped.
	h := makeLargeFilesHandler(t, 1)
	recSmall := httptest.NewRecorder()
	reqSmall := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqSmall.Header.Set("Accept-Encoding", "gzip")
	h.ServeHTTP(recSmall, reqSmall)
	if recSmall.Code != http.StatusOK {
		t.Fatalf("small status = %d, want 200", recSmall.Code)
	}
	if recSmall.Body.Len() >= 1024 {
		t.Fatalf("expected small payload < 1024 bytes, got %d", recSmall.Body.Len())
	}
	if got := recSmall.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("small JSON Content-Encoding = %q, want empty", got)
	}
	var parsed map[string]any
	if err := json.Unmarshal(recSmall.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("small JSON unmarshal failed: %v", err)
	}

	// SSE /api/events must remain flushable and uncompressed even with Accept-Encoding: gzip.
	hubCtx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()
	hub := push.NewHub(hubCtx)
	sseHandler := NewHandler(t.TempDir()+"/config.toml", Options{Push: hub})
	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()
	reqSSE := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(reqCtx)
	reqSSE.Header.Set("Accept-Encoding", "gzip")
	recSSE := &cancelOnFlushRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		onFlush:          reqCancel,
	}
	sseHandler.ServeHTTP(recSSE, reqSSE)
	if recSSE.Code != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", recSSE.Code)
	}
	if recSSE.flushed == 0 {
		t.Fatal("expected SSE Flush() to be forwarded")
	}
	if got := recSSE.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE Content-Encoding = %q, want empty", got)
	}
	if !strings.Contains(recSSE.Body.String(), "event: ready") {
		t.Fatalf("SSE body = %q, want event: ready", recSSE.Body.String())
	}
}

func BenchmarkFilesAllGzip(b *testing.B) {
	h := makeLargeFilesHandler(b, 5000)

	b.Run("Before_PlainJSON", func(b *testing.B) {
		var wireBytes int
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
			h.ServeHTTP(rec, req)
			wireBytes = rec.Body.Len()
		}
		b.ReportMetric(float64(wireBytes), "wire_bytes/op")
	})

	b.Run("After_GzipJSON", func(b *testing.B) {
		var wireBytes int
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			h.ServeHTTP(rec, req)
			wireBytes = rec.Body.Len()
		}
		b.ReportMetric(float64(wireBytes), "wire_bytes/op")
	})
}
