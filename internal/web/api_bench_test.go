package web

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mytgfs/internal/fm"
)

type discardResponseWriter struct {
	hdr  http.Header
	code int
}

func newDiscardResponseWriter() *discardResponseWriter {
	return &discardResponseWriter{hdr: make(http.Header, 4)}
}

func (w *discardResponseWriter) reset() {
	clear(w.hdr)
	w.code = 0
}

func (w *discardResponseWriter) Header() http.Header         { return w.hdr }
func (w *discardResponseWriter) WriteHeader(code int)        { w.code = code }
func (w *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }

func makeBenchEntries(n int) map[string]any {
	entries := make([]fm.Entry, n)
	base := time.Unix(1700000000, 0).UTC()
	for i := range n {
		entries[i] = fm.Entry{
			Name: fmt.Sprintf("document_%04d.pdf", i),
			Dir:  i%10 == 0,
			Size: int64((i + 1) * 4096),
			Mod:  base.Add(time.Duration(i) * time.Minute),
		}
	}
	return map[string]any{
		"volume":  "v1",
		"dir":     "/docs",
		"entries": entries,
	}
}

func BenchmarkReplyJSON_Small(b *testing.B) {
	payload := map[string]any{
		"ok":     true,
		"volume": "v1",
		"count":  42,
	}
	w := newDiscardResponseWriter()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w.reset()
		replyJSON(w, http.StatusOK, payload)
	}
}

func BenchmarkReplyJSON_Medium(b *testing.B) {
	payload := makeBenchEntries(200)
	w := newDiscardResponseWriter()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w.reset()
		replyJSON(w, http.StatusOK, payload)
	}
}

func BenchmarkReplyJSON_Large(b *testing.B) {
	payload := makeBenchEntries(1500)
	w := newDiscardResponseWriter()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w.reset()
		replyJSON(w, http.StatusOK, payload)
	}
}

func BenchmarkReplyJSON_WithGzip(b *testing.B) {
	payload := makeBenchEntries(200)
	h := withGzipJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replyJSON(w, http.StatusOK, payload)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := newDiscardResponseWriter()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w.reset()
		h.ServeHTTP(w, req)
	}
}

func TestReplyJSONWithGzipMiddleware(t *testing.T) {
	payload := makeBenchEntries(50)
	h := withGzipJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replyJSON(w, http.StatusOK, payload)
	}))

	recPlain := httptest.NewRecorder()
	h.ServeHTTP(recPlain, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1", nil))
	if recPlain.Code != http.StatusOK {
		t.Fatalf("plain status = %d, want 200", recPlain.Code)
	}
	if !strings.HasPrefix(recPlain.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q", recPlain.Header().Get("Content-Type"))
	}

	recGzip := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	h.ServeHTTP(recGzip, req)
	if recGzip.Code != http.StatusOK {
		t.Fatalf("gzip status = %d, want 200", recGzip.Code)
	}
	if got := recGzip.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	gr, err := gzip.NewReader(recGzip.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	got, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("io.ReadAll: %v", err)
	}
	if string(got) != recPlain.Body.String() {
		t.Fatalf("gzip body mismatch: len %d vs %d", len(got), recPlain.Body.Len())
	}
}

func TestJSONBufPoolDropsOversized(t *testing.T) {
	big := bytes.NewBuffer(make([]byte, 0, jsonBufMaxCap+1))
	putJSONBuf(big)
	for range 8 {
		b := getJSONBuf()
		if b.Cap() > jsonBufMaxCap {
			t.Fatalf("got oversized buffer from pool: cap=%d > %d", b.Cap(), jsonBufMaxCap)
		}
		putJSONBuf(b)
	}
}
