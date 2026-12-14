package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/queue"
	"mytgfs/internal/vfs"
)

// allListFakeFiles 支持 fm.AllLister 与进度快照的测试后端。
type allListFakeFiles struct {
	*fakeFiles
	allEntries    []fm.AllEntry
	listCalls     atomic.Int32
	listAllCalls  atomic.Int32
	transfers     []vfs.Transfer
	queueItems    []queue.Item
	openCalls     atomic.Int32
	openData      map[string][]byte
	bypassedCount atomic.Int32
}

func (f *allListFakeFiles) List(ctx context.Context, dir string) ([]fm.Entry, error) {
	f.listCalls.Add(1)
	return f.fakeFiles.List(ctx, dir)
}

func (f *allListFakeFiles) ListAll(ctx context.Context) ([]fm.AllEntry, error) {
	f.listAllCalls.Add(1)
	out := make([]fm.AllEntry, len(f.allEntries))
	copy(out, f.allEntries)
	return out, nil
}

func (f *allListFakeFiles) Transfers() []vfs.Transfer {
	return f.transfers
}

func (f *allListFakeFiles) QueueSnapshot() []queue.Item {
	return f.queueItems
}

func (f *allListFakeFiles) Info(ctx context.Context, p string) (fm.Entry, error) {
	if data, ok := f.openData[p]; ok {
		return fm.Entry{Name: filepath.Base(p), Size: int64(len(data)), Mod: time.Unix(1700000000, 0)}, nil
	}
	return f.fakeFiles.Info(ctx, p)
}

type bypassMemFile struct {
	*bytes.Reader
	name     string
	size     int64
	bypassed *atomic.Int32
}

func (b *bypassMemFile) Close() error                       { return nil }
func (b *bypassMemFile) Write([]byte) (int, error)          { return 0, os.ErrPermission }
func (b *bypassMemFile) Readdir(int) ([]fs.FileInfo, error) { return nil, os.ErrInvalid }
func (b *bypassMemFile) Stat() (fs.FileInfo, error) {
	return memFileInfo{name: b.name, size: b.size}, nil
}
func (b *bypassMemFile) BypassCache() { b.bypassed.Add(1) }

type memFileInfo struct {
	name string
	size int64
}

func (m memFileInfo) Name() string       { return m.name }
func (m memFileInfo) Size() int64        { return m.size }
func (m memFileInfo) Mode() fs.FileMode  { return 0o644 }
func (m memFileInfo) ModTime() time.Time { return time.Unix(1700000000, 0) }
func (m memFileInfo) IsDir() bool        { return false }
func (m memFileInfo) Sys() any           { return nil }

func (f *allListFakeFiles) Open(ctx context.Context, p string) (vfs.File, error) {
	f.openCalls.Add(1)
	data, ok := f.openData[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return &bypassMemFile{
		Reader:   bytes.NewReader(data),
		name:     filepath.Base(p),
		size:     int64(len(data)),
		bypassed: &f.bypassedCount,
	}, nil
}

// TestAPIFilesAllListSingleQueryAndETag304 校验 all=1 走 ListAll 单查询并支持强 ETag / 304。
func TestAPIFilesAllListSingleQueryAndETag304(t *testing.T) {
	f := &allListFakeFiles{
		fakeFiles: newFakeFiles(),
		allEntries: []fm.AllEntry{
			{Path: "/docs", Dir: true, Mod: time.Unix(1700000000, 0)},
			{Path: "/docs/a.txt", Dir: false, Size: 123, Mod: time.Unix(1700000001, 0)},
		},
	}
	api := newFilesAPI(
		func(vol string) (fm.Files, bool) {
			if vol == "v1" {
				return f, true
			}
			return nil, false
		},
		func() []string { return []string{"v1"} },
		nil,
		t.TempDir(),
	)
	h := handleAPIFiles(api)

	// 第一次请求：应走 ListAll（不走 List），返回 200 与强 ETag
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("first status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	if f.listAllCalls.Load() != 1 || f.listCalls.Load() != 0 {
		t.Fatalf("listAllCalls=%d listCalls=%d, want 1 and 0", f.listAllCalls.Load(), f.listCalls.Load())
	}
	etag := rec1.Header().Get("ETag")
	if etag == "" || strings.HasPrefix(etag, "W/") || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("expected strong quoted ETag, got %q", etag)
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", cc)
	}

	// 第二次携带 If-None-Match：应返回 304 Not Modified 且空响应体
	req2 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("second status = %d, want 304", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("304 body should be empty, got %d bytes", rec2.Body.Len())
	}

	// 数据变化后，相同 If-None-Match 应返回 200 与新的 ETag
	f.allEntries = append(f.allEntries, fm.AllEntry{
		Path: "/docs/b.txt", Dir: false, Size: 456, Mod: time.Unix(1700000002, 0),
	})
	req3 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req3.Header.Set("If-None-Match", etag)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("third status = %d, want 200", rec3.Code)
	}
	if newTag := rec3.Header().Get("ETag"); newTag == "" || newTag == etag {
		t.Fatalf("expected updated ETag, got %q (old %q)", newTag, etag)
	}
}

type forbiddenCoverSource struct {
	called atomic.Int32
}

func (c *forbiddenCoverSource) HasVolume(string) bool {
	c.called.Add(1)
	return true
}
func (c *forbiddenCoverSource) CoverVersion(context.Context, string) (string, error) {
	c.called.Add(1)
	return "v", nil
}
func (c *forbiddenCoverSource) CoverImage(context.Context, string) ([]byte, string, error) {
	c.called.Add(1)
	return nil, "", nil
}
func (c *forbiddenCoverSource) SetCover(context.Context, string, []byte) error {
	c.called.Add(1)
	return nil
}
func (c *forbiddenCoverSource) Title(context.Context, string) (string, error) {
	c.called.Add(1)
	return "t", nil
}
func (c *forbiddenCoverSource) SetTitle(context.Context, string, string) error {
	c.called.Add(1)
	return nil
}

// TestAPIProgressLightweightNoReadDirOrMetadata 校验 /api/progress 不扫下载目录、不查卷统计或封面，准确返回内存进度。
func TestAPIProgressLightweightNoReadDirOrMetadata(t *testing.T) {
	f := &allListFakeFiles{
		fakeFiles: newFakeFiles(),
		transfers: []vfs.Transfer{{Path: "/video.mp4", Done: 512, Total: 2048, Kind: "download"}},
		queueItems: []queue.Item{{
			ID: 7, Volume: "v1", Kind: queue.KindUpload, Name: "/up.bin", State: queue.StateRunning, Done: 100, Size: 400,
		}},
	}
	var statsCalled, statusCalled, dirFnCalled atomic.Int32
	cov := &forbiddenCoverSource{}

	api := newFilesAPI(
		func(vol string) (fm.Files, bool) {
			if vol == "v1" {
				return f, true
			}
			return nil, false
		},
		func() []string { return []string{"v1"} },
		func(string) (int64, int64, bool) {
			statsCalled.Add(1)
			return 1, 2, true
		},
		t.TempDir(),
	)
	dl := newDownloadStore(
		func() string {
			// 若触发了扫目录或取目录路径，这里会被计数
			dirFnCalled.Add(1)
			return filepath.Join(t.TempDir(), "should-not-read")
		},
		api.lookup,
		nil,
	)
	defer dl.Close()

	// 直接在内存任务表放一条下载任务，验证无需读盘即可返回
	dl.mu.Lock()
	dl.tasks["dl-1"] = &downloadTask{
		ID: "dl-1", Name: "movie.mkv", Vol: "v1", Path: "/movie.mkv",
		Size: 1000, Done: 250, State: downloadRunning,
	}
	dl.order = append(dl.order, "dl-1")
	dl.mu.Unlock()

	h := handleAPIProgress(api, dl)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/progress", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	if dirFnCalled.Load() != 0 {
		t.Fatalf("dirFn called %d times, want 0 (no ReadDir)", dirFnCalled.Load())
	}
	if statsCalled.Load() != 0 || statusCalled.Load() != 0 || cov.called.Load() != 0 {
		t.Fatalf("metadata callbacks should not be called: stats=%d status=%d cover=%d",
			statsCalled.Load(), statusCalled.Load(), cov.called.Load())
	}

	var body struct {
		Transfers     []vfs.Transfer `json:"transfers"`
		Queue         []queue.Item   `json:"queue"`
		DownloadTasks []downloadTask `json:"downloadTasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Transfers) != 1 || body.Transfers[0].Path != "v1:/video.mp4" || body.Transfers[0].Done != 512 {
		t.Fatalf("unexpected transfers: %+v", body.Transfers)
	}
	if len(body.Queue) != 1 || body.Queue[0].ID != 7 || body.Queue[0].Done != 100 {
		t.Fatalf("unexpected queue: %+v", body.Queue)
	}
	if len(body.DownloadTasks) != 1 || body.DownloadTasks[0].ID != "dl-1" || body.DownloadTasks[0].Done != 250 {
		t.Fatalf("unexpected downloadTasks: %+v", body.DownloadTasks)
	}

	// 验证路由在 newMux 中已挂载且拒绝非 GET
	mux := NewHandler(filepath.Join(t.TempDir(), "config.toml"), Options{
		Files:   api.manager,
		Volumes: api.volumes,
		Stats: func(string) (int64, int64, bool) {
			statsCalled.Add(1)
			return 0, 0, true
		},
		Status: func(context.Context) (any, error) {
			statusCalled.Add(1)
			return nil, nil
		},
		Cover: cov,
	})
	recMux := httptest.NewRecorder()
	mux.ServeHTTP(recMux, httptest.NewRequest(http.MethodGet, "/api/progress", nil))
	if recMux.Code != http.StatusOK {
		t.Fatalf("mux /api/progress status = %d", recMux.Code)
	}
	if statsCalled.Load() != 0 || statusCalled.Load() != 0 || cov.called.Load() != 0 {
		t.Fatalf("mux /api/progress triggered heavy callbacks: stats=%d status=%d cover=%d",
			statsCalled.Load(), statusCalled.Load(), cov.called.Load())
	}
	recPost := httptest.NewRecorder()
	mux.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/api/progress", nil))
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/progress status = %d, want 405", recPost.Code)
	}
}

// TestCopyFdToTempSinglePassSHA256 校验 copyFdToTemp 一遍拷贝并正确算出 SHA-256。
func TestCopyFdToTempSinglePassSHA256(t *testing.T) {
	srcDir := t.TempDir()
	tmpDir := filepath.Join(t.TempDir(), "tmp")
	srcPath := filepath.Join(srcDir, "payload.bin")

	// 大于 256KiB，覆盖多轮缓冲池拷贝
	data := bytes.Repeat([]byte("mytgfs-batch5-sha256-check-"), 20000)
	if err := os.WriteFile(srcPath, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	wantSum := sha256.Sum256(data)
	wantHex := hex.EncodeToString(wantSum[:])

	tmp, n, gotHex, err := copyFdToTemp(tmpDir, srcPath)
	if err != nil {
		t.Fatalf("copyFdToTemp: %v", err)
	}
	defer os.Remove(tmp)

	if n != int64(len(data)) {
		t.Fatalf("size = %d, want %d", n, len(data))
	}
	if gotHex != wantHex {
		t.Fatalf("sha256 = %q, want %q", gotHex, wantHex)
	}
	copied, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatalf("ReadFile(tmp): %v", err)
	}
	if !bytes.Equal(copied, data) {
		t.Fatal("copied file content mismatch")
	}
}

// TestDownloadCallsBypassCache 校验后台下载打开源文件后调用 BypassCache。
func TestDownloadCallsBypassCache(t *testing.T) {
	f := &allListFakeFiles{
		fakeFiles: newFakeFiles(),
		openData:  map[string][]byte{"/big.bin": bytes.Repeat([]byte("A"), 4096)},
	}
	dlDir := t.TempDir()
	dl := newDownloadStore(
		func() string { return dlDir },
		func(vol string) (fm.Files, bool) { return f, vol == "v1" },
		nil,
	)
	defer dl.Close()

	if _, err := dl.Start("v1", "/big.bin"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(dl.Tasks()) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if f.bypassedCount.Load() != 1 {
		t.Fatalf("BypassCache called %d times, want 1", f.bypassedCount.Load())
	}
}

// TestThumbPrefersRemoteThumbAndFallbacksToOriginal 校验图片缩略图优先用 Telegram 缩略图，无可用时无缝回退原图。
func TestThumbPrefersRemoteThumbAndFallbacksToOriginal(t *testing.T) {
	// 生成一张合法 PNG 原图供回退路径解码
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.Set(x, y, color.RGBA{R: 120, G: 180, B: 220, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}

	fakeRemoteJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0xFF, 0xD9}

	f := &allListFakeFiles{
		fakeFiles: newFakeFiles(),
		openData: map[string][]byte{
			"/hit.png":      pngBuf.Bytes(),
			"/fallback.png": pngBuf.Bytes(),
		},
	}
	api := newFilesAPI(
		func(vol string) (fm.Files, bool) { return f, vol == "v1" },
		func() []string { return []string{"v1"} },
		nil,
		t.TempDir(),
	)
	api.remoteThumb = func(ctx context.Context, vol, p string) ([]byte, string, error) {
		if p == "/hit.png" {
			return fakeRemoteJPEG, "1", nil
		}
		return nil, "", errors.New("no remote thumb")
	}
	h := handleFileThumb(api)

	// 命中远端缩略图：直接返回，不调用 m.Open 拉原图
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/hit.png", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("hit status = %d", rec1.Code)
	}
	if !bytes.Equal(rec1.Body.Bytes(), fakeRemoteJPEG) {
		t.Fatalf("expected remote thumb bytes, got %d bytes", rec1.Body.Len())
	}
	if f.openCalls.Load() != 0 {
		t.Fatalf("m.Open called %d times on remoteThumb hit, want 0", f.openCalls.Load())
	}

	// 远端无缩略图：无缝回退到原图解码缩放，输出合法 JPEG
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/fallback.png", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("fallback status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	if f.openCalls.Load() != 1 {
		t.Fatalf("m.Open called %d times on fallback, want 1", f.openCalls.Load())
	}
	if _, _, err := image.Decode(bytes.NewReader(rec2.Body.Bytes())); err != nil {
		t.Fatalf("fallback output is not valid image: %v", err)
	}
	if _, err := io.ReadAll(bytes.NewReader(rec2.Body.Bytes())); err != nil {
		t.Fatalf("read fallback body: %v", err)
	}
}
