package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"mytgfs/internal/fm"
)

func TestFileWindowTailAnd416(t *testing.T) {
	api := newWindowAPI([]byte("0123456789"))
	h := handleAPIFileWindow(api)

	// 尾块截断：offset=7, length=10 -> Content-Length=3, body="789"
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/api/file/window?vol=demo&path=/clip.mp4&offset=7&length=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("tail status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Content-Length") != "3" {
		t.Fatalf("Content-Length = %q, want 3", rec.Header().Get("Content-Length"))
	}
	if rec.Body.String() != "789" {
		t.Fatalf("body = %q, want 789", rec.Body.String())
	}

	// offset >= size -> 416
	for _, off := range []string{"10", "99"} {
		rec = httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/api/file/window?vol=demo&path=/clip.mp4&offset="+off+"&length=4", nil))
		if rec.Code != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("offset=%s status = %d, want 416", off, rec.Code)
		}
	}
}

func TestDownloadUniquePathNonNotExistAndRemoveDot(t *testing.T) {
	// 当下载目录本身是一个普通文件时，os.Stat(filepath.Join(file, name)) 返回 ENOTDIR（非 ErrNotExist），
	// uniquePath 必须立即返回错误而不能死循环。
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dl := newDownloadStore(func() string { return blocker }, nil, nil)
	defer dl.Close()

	if _, err := dl.uniquePath(blocker, "a.bin"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected non-ErrNotExist error, got %v", err)
	}

	if err := dl.Remove("."); !errors.Is(err, errDownloadName) {
		t.Fatalf("Remove('.') err = %v, want errDownloadName", err)
	}
}

func TestCrossOriginProtectionBlocksCrossSitePost(t *testing.T) {
	rt := newMux("", Options{}, false)
	defer rt.Close()
	handler := http.NewCrossOriginProtection().Handler(wrapE2E(rt))

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8720/api/sync", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST status = %d, want 403", rec.Code)
	}

	reqSame := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8720/api/sync", nil)
	reqSame.Header.Set("Sec-Fetch-Site", "same-origin")
	recSame := httptest.NewRecorder()
	handler.ServeHTTP(recSame, reqSame)
	if recSame.Code == http.StatusForbidden {
		t.Fatalf("same-origin POST unexpectedly blocked with 403")
	}
}

func TestAdoptAndBodyFromSrcSecurityAndFDClose(t *testing.T) {
	f := newFakeFiles()
	tmpDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 纯 HTTP 监听模式（allowHostPaths=false）禁止接管 tmpDir 之外的宿主路径
	api := newUploadAPIWithMode(func(string) (fm.Files, bool) { return f, true }, tmpDir, false)
	rec := httptest.NewRecorder()
	body := `{"vol":"v","dir":"/","name":"secret.txt","path":` + `"` + filepath.ToSlash(outsideFile) + `"` + `}`
	if os.PathSeparator == '\\' {
		body = `{"vol":"v","dir":"/","name":"secret.txt","path":` + `"` + outsideFile + `"` + `}`
	}
	api.handleAdopt(rec, httptest.NewRequest(http.MethodPost, "/api/upload/adopt", bytes.NewBufferString(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("HTTP mode adopt outside path status = %d, want 400", rec.Code)
	}
	if got := api.acceptThumb(outsideFile); got != "" {
		t.Fatalf("HTTP mode acceptThumb outside path = %q, want empty", got)
	}

	// bodyFromSrc 返回的 closeFn 必须真正关闭文件描述符
	srcFile := filepath.Join(outsideDir, "cover.jpg")
	if err := os.WriteFile(srcFile, []byte{0xFF, 0xD8, 0xFF, 0xE0}, 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/cover?src="+srcFile, nil)
	closeFn := bodyFromSrc(req)
	buf := make([]byte, 4)
	if _, err := io.ReadFull(req.Body, buf); err != nil {
		t.Fatalf("read bodyFromSrc failed: %v", err)
	}
	closeFn()
	if _, err := req.Body.Read(buf); err == nil {
		t.Fatal("expected read after closeFn to fail")
	}

	// handleAPIPoster 拒绝非 JPEG
	posterDir := t.TempDir()
	ph := handleAPIPoster(posterDir, false)
	prec := httptest.NewRecorder()
	ph(prec, httptest.NewRequest(http.MethodPost, "/api/poster?vol=demo&path=/v.mp4&v=1", bytes.NewReader([]byte("not-jpeg"))))
	if prec.Code != http.StatusBadRequest {
		t.Fatalf("non-JPEG poster status = %d, want 400", prec.Code)
	}
}

func TestInlineResponseSecurityHeaders(t *testing.T) {
	// /api/file?inline=1
	api := newWindowAPI([]byte("<svg onload=alert(1)>"))
	rec := httptest.NewRecorder()
	handleAPIFile(api)(rec, httptest.NewRequest(http.MethodGet, "/api/file?vol=demo&path=/clip.mp4&inline=1", nil))
	if rec.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("api/file inline CSP = %q, want sandbox", rec.Header().Get("Content-Security-Policy"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("api/file nosniff = %q", rec.Header().Get("X-Content-Type-Options"))
	}

	// /api/downloads/file
	dlDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dlDir, "x.html"), []byte("<script>1</script>"), 0o600); err != nil {
		t.Fatal(err)
	}
	dl := newDownloadStore(func() string { return dlDir }, nil, nil)
	defer dl.Close()
	drec := httptest.NewRecorder()
	handleAPIDownloadFile(dl)(drec, httptest.NewRequest(http.MethodGet, "/api/downloads/file?name=x.html", nil))
	if drec.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("downloads/file CSP = %q, want sandbox", drec.Header().Get("Content-Security-Policy"))
	}
	if drec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("downloads/file nosniff = %q", drec.Header().Get("X-Content-Type-Options"))
	}
}

func TestVThumbSingleflightAndDiskCache(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	gate := make(chan struct{})
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}

	h := handleFileVideoThumb(dir, func(ctx context.Context, vol, p string) ([]byte, string, error) {
		calls.Add(1)
		<-gate
		return jpeg, "1", nil
	})

	const n = 4
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := range n {
		wg.Go(func() {
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/a.mp4&v=2026-12-14T09:00:00Z", nil))
			codes[i] = rec.Code
		})
	}
	close(gate)
	wg.Wait()

	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("req %d status = %d, want 200", i, c)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (singleflight)", calls.Load())
	}

	// 再次请求应直接命中磁盘缓存，不再回源
	rec2 := httptest.NewRecorder()
	h(rec2, httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/a.mp4&v=2026-12-14T09:00:00Z", nil))
	if rec2.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("disk cache hit failed: code=%d calls=%d", rec2.Code, calls.Load())
	}
}
