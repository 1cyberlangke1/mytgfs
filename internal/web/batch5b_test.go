package web

// Batch 5b 红->绿 TDD 单测：
//   - /api/settings 读写 backfill_thumb_on_download（默认 true）
//   - /api/thumb 大图（50 MiB / 2 GiB）本地缓存与远端缩略图优先命中，无缓存无远端缩略图返回 415 且 0 次 Open
//   - 下载完成自动补全缺失缩略图（默认开启；关闭时不补全）
//   - 上传 commit 与 adopt 图片无前端缩略图时自动生成 320px JPEG 并预热磁盘缓存，且允许 2 GB 图片上传

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/vfs"
)

// makeTestPNG 生成指定尺寸的合法 PNG 字节。
func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// sizedImageFakeFiles 允许 Info 声明任意大文件尺寸（如 50 MiB / 2 GiB），
// 同时 Open 返回指定字节并统计调用次数。
type sizedImageFakeFiles struct {
	*fakeFiles
	entries   map[string]fm.Entry
	openData  map[string][]byte
	openCalls atomic.Int32
}

func (f *sizedImageFakeFiles) Info(ctx context.Context, p string) (fm.Entry, error) {
	if e, ok := f.entries[p]; ok {
		return e, nil
	}
	return f.fakeFiles.Info(ctx, p)
}

func (f *sizedImageFakeFiles) Open(ctx context.Context, p string) (vfs.File, error) {
	f.openCalls.Add(1)
	data, ok := f.openData[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	var dummy atomic.Int32
	return &bypassMemFile{
		Reader:   bytes.NewReader(data),
		name:     filepath.Base(p),
		size:     int64(len(data)),
		bypassed: &dummy,
	}, nil
}

// TestSettingsBackfillThumbOnDownloadRoundTrip 验证 /api/settings 对 backfill_thumb_on_download 的默认值与读写往返。
func TestSettingsBackfillThumbOnDownloadRoundTrip(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[web]\nport = 8720\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := handleAPISettings(cfgPath, Options{})

	// 1. 默认 GET 必须返回 true
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Values                  map[string]string `json:"values"`
		BackfillThumbOnDownload *bool             `json:"backfill_thumb_on_download"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal GET: %v", err)
	}
	if got.BackfillThumbOnDownload == nil || !*got.BackfillThumbOnDownload {
		t.Fatalf("default backfill_thumb_on_download = %v, want true", got.BackfillThumbOnDownload)
	}
	if got.Values["downloads.backfill_thumb_on_download"] != "true" {
		t.Fatalf("values[downloads.backfill_thumb_on_download] = %q, want true", got.Values["downloads.backfill_thumb_on_download"])
	}

	// 2. PUT 关闭
	recPut := httptest.NewRecorder()
	h.ServeHTTP(recPut, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"backfill_thumb_on_download":false}`)))
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT false status = %d, body = %s", recPut.Code, recPut.Body.String())
	}

	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	got.BackfillThumbOnDownload = nil
	if err := json.Unmarshal(rec2.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal GET2: %v", err)
	}
	if got.BackfillThumbOnDownload == nil || *got.BackfillThumbOnDownload {
		t.Fatalf("after PUT false, backfill_thumb_on_download = %v, want false", got.BackfillThumbOnDownload)
	}

	// 3. POST 通过 values 别名重新开启
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{"values":{"backfill_thumb_on_download":true}}`)))
	if recPost.Code != http.StatusOK {
		t.Fatalf("POST true status = %d, body = %s", recPost.Code, recPost.Body.String())
	}

	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	got.BackfillThumbOnDownload = nil
	if err := json.Unmarshal(rec3.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal GET3: %v", err)
	}
	if got.BackfillThumbOnDownload == nil || !*got.BackfillThumbOnDownload {
		t.Fatalf("after POST true, backfill_thumb_on_download = %v, want true", got.BackfillThumbOnDownload)
	}
}

// TestThumbLargeImageCacheAndRemoteHitVs415 验证 50 MiB / 2 GiB 大图：
// 1. 本地缓存命中直接返回 200 image/jpeg（即使 remoteThumb == nil）
// 2. remoteThumb 命中直接返回 200 image/jpeg，0 次 Open
// 3. 无缓存且无 remoteThumb 返回 415，0 次 Open
func TestThumbLargeImageCacheAndRemoteHitVs415(t *testing.T) {
	mod := time.Unix(1700001234, 0)
	e50 := fm.Entry{Name: "cached50m.jpg", Size: 50 << 20, Mod: mod}
	e2G := fm.Entry{Name: "remote2g.png", Size: 2 << 30, Mod: mod}
	eMiss := fm.Entry{Name: "uncached50m.png", Size: 50 << 20, Mod: mod}

	f := &sizedImageFakeFiles{
		fakeFiles: newFakeFiles(),
		entries: map[string]fm.Entry{
			"/cached50m.jpg":   e50,
			"/remote2g.png":    e2G,
			"/uncached50m.png": eMiss,
		},
		openData: map[string][]byte{
			"/cached50m.jpg":   makeTestPNG(t, 16, 16),
			"/remote2g.png":    makeTestPNG(t, 16, 16),
			"/uncached50m.png": makeTestPNG(t, 16, 16),
		},
	}

	// 场景 A：remoteThumb == nil，但本地磁盘缓存已存在（例如上传预热或下载补全写入）
	apiNoRemote := newFilesAPI(
		func(vol string) (fm.Files, bool) { return f, vol == "v1" },
		func() []string { return []string{"v1"} },
		nil,
		t.TempDir(),
	)
	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0xFF, 0xD9}
	apiNoRemote.thumbs.save("v1", "/cached50m.jpg", thumbKey("v1", "/cached50m.jpg", e50), fakeJPEG)

	hNoRemote := handleFileThumb(apiNoRemote)
	recHit := httptest.NewRecorder()
	hNoRemote.ServeHTTP(recHit, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/cached50m.jpg", nil))
	if recHit.Code != http.StatusOK {
		t.Fatalf("cached 50 MiB status = %d, want 200 (body=%s)", recHit.Code, recHit.Body.String())
	}
	if ct := recHit.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if !bytes.Equal(recHit.Body.Bytes(), fakeJPEG) {
		t.Fatalf("cached thumb body mismatch")
	}
	if f.openCalls.Load() != 0 {
		t.Fatalf("m.Open called %d times on cached 50 MiB, want 0", f.openCalls.Load())
	}

	// 场景 B：2 GiB 大图，remoteThumb 命中返回 200，0 次 Open
	apiWithRemote := newFilesAPI(
		func(vol string) (fm.Files, bool) { return f, vol == "v1" },
		func() []string { return []string{"v1"} },
		nil,
		t.TempDir(),
	)
	apiWithRemote.remoteThumb = func(ctx context.Context, vol, p string) ([]byte, string, error) {
		if p == "/remote2g.png" {
			return fakeJPEG, "1", nil
		}
		return nil, "", errors.New("no thumb")
	}
	hWithRemote := handleFileThumb(apiWithRemote)
	recRemote := httptest.NewRecorder()
	hWithRemote.ServeHTTP(recRemote, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/remote2g.png", nil))
	if recRemote.Code != http.StatusOK {
		t.Fatalf("remote 2 GiB status = %d, want 200 (body=%s)", recRemote.Code, recRemote.Body.String())
	}
	if ct := recRemote.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if f.openCalls.Load() != 0 {
		t.Fatalf("m.Open called %d times on remote 2 GiB, want 0", f.openCalls.Load())
	}

	// 场景 C：50 MiB 大图，无缓存且无 remoteThumb -> 415 且 0 次 Open
	recMiss1 := httptest.NewRecorder()
	hNoRemote.ServeHTTP(recMiss1, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/uncached50m.png", nil))
	if recMiss1.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("uncached 50 MiB (no remote) status = %d, want 415", recMiss1.Code)
	}
	recMiss2 := httptest.NewRecorder()
	hWithRemote.ServeHTTP(recMiss2, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/uncached50m.png", nil))
	if recMiss2.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("uncached 50 MiB (remote miss) status = %d, want 415", recMiss2.Code)
	}
	if f.openCalls.Load() != 0 {
		t.Fatalf("m.Open called %d times on uncached 50 MiB, want 0", f.openCalls.Load())
	}
}

// TestDownloadBackfillThumbOnDownloadEnabledAndDisabled 验证下载完成后自动补全缺失缩略图：
//   - 默认开启（true）：下载 50 MiB 无缩略图图片后，/api/thumb 返回 200 image/jpeg 且不再 Open 原图
//   - 关闭（false）：下载后不补全，/api/thumb 仍返回 415
func TestDownloadBackfillThumbOnDownloadEnabledAndDisabled(t *testing.T) {
	pngBytes := makeTestPNG(t, 640, 360)
	mod := time.Unix(1700005678, 0)

	runCase := func(t *testing.T, cfgContent string, wantThumbStatus int) {
		t.Helper()
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.toml")
		if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
			t.Fatal(err)
		}
		dlDir := filepath.Join(tmpDir, "downloads")
		thumbDir := filepath.Join(tmpDir, "thumbs")

		f := &sizedImageFakeFiles{
			fakeFiles: newFakeFiles(),
			entries: map[string]fm.Entry{
				"/big8k.png": {Name: "big8k.png", Size: 50 << 20, Mod: mod},
			},
			openData: map[string][]byte{
				"/big8k.png": pngBytes,
			},
		}

		mux := NewHandler(cfgPath, Options{
			Files:        func(vol string) (fm.Files, bool) { return f, vol == "v1" },
			Volumes:      func() []string { return []string{"v1"} },
			DownloadsDir: dlDir,
			ThumbDir:     thumbDir,
		})

		// 1. 下载前请求 /api/thumb：超过 16 MiB 且无缓存 -> 415
		recPre := httptest.NewRecorder()
		mux.ServeHTTP(recPre, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/big8k.png", nil))
		if recPre.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("pre-download /api/thumb status = %d, want 415", recPre.Code)
		}

		// 2. 触发下载
		recStart := httptest.NewRecorder()
		mux.ServeHTTP(recStart, httptest.NewRequest(http.MethodPost, "/api/downloads", strings.NewReader(`{"vol":"v1","path":"/big8k.png"}`)))
		if recStart.Code != http.StatusAccepted {
			t.Fatalf("POST /api/downloads status = %d, body = %s", recStart.Code, recStart.Body.String())
		}

		// 等待下载任务完成
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			recProg := httptest.NewRecorder()
			mux.ServeHTTP(recProg, httptest.NewRequest(http.MethodGet, "/api/progress", nil))
			var p struct {
				DownloadTasks []downloadTask `json:"downloadTasks"`
			}
			_ = json.Unmarshal(recProg.Body.Bytes(), &p)
			if len(p.DownloadTasks) == 0 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		opensAfterDL := f.openCalls.Load()
		if opensAfterDL != 1 {
			t.Fatalf("expected 1 Open for download, got %d", opensAfterDL)
		}

		// 3. 下载后请求 /api/thumb（缩略图补全在后台异步执行，等待落盘完成）
		var recPost *httptest.ResponseRecorder
		thumbDeadline := time.Now().Add(2 * time.Second)
		for {
			recPost = httptest.NewRecorder()
			mux.ServeHTTP(recPost, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=v1&path=/big8k.png", nil))
			if recPost.Code == wantThumbStatus || wantThumbStatus != http.StatusOK || time.Now().After(thumbDeadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if recPost.Code != wantThumbStatus {
			t.Fatalf("post-download /api/thumb status = %d, want %d (body=%s)", recPost.Code, wantThumbStatus, recPost.Body.String())
		}
		if f.openCalls.Load() != opensAfterDL {
			t.Fatalf("/api/thumb should not re-open remote file: before=%d after=%d", opensAfterDL, f.openCalls.Load())
		}
		if wantThumbStatus == http.StatusOK {
			if ct := recPost.Header().Get("Content-Type"); ct != "image/jpeg" {
				t.Fatalf("Content-Type = %q, want image/jpeg", ct)
			}
			img, err := jpeg.Decode(bytes.NewReader(recPost.Body.Bytes()))
			if err != nil {
				t.Fatalf("backfilled thumb is not valid JPEG: %v", err)
			}
			b := img.Bounds()
			if b.Dx() > thumbMaxSide || b.Dy() > thumbMaxSide {
				t.Fatalf("backfilled thumb too large: %dx%d", b.Dx(), b.Dy())
			}
		}
	}

	t.Run("default_enabled", func(t *testing.T) {
		runCase(t, "[web]\nport = 8720\n", http.StatusOK)
	})
	t.Run("explicit_disabled", func(t *testing.T) {
		runCase(t, "[downloads]\nbackfill_thumb_on_download = false\n", http.StatusUnsupportedMediaType)
	})
}

// TestUploadAndAdoptAutoGeneratesImageThumb 验证分片上传 commit 与 adopt 图片在无前端缩略图时，
// 后端自动生成 <=320px JPEG 缩略图挂载给 AdoptUpload 并预热写入本地 thumbs 缓存；
// 同时确认 2 GB 图片上传不被小上限拦截。
func TestUploadAndAdoptAutoGeneratesImageThumb(t *testing.T) {
	pngBytes := makeTestPNG(t, 640, 400)

	// 1. 验证 init 允许 2 GB 图片（绝不对图片设 16 MiB 上限）
	fBig := newFakeFiles()
	apiBig := newTestUploadAPI(t, fBig)
	recBig := httptest.NewRecorder()
	apiBig.handleInit(recBig, httptest.NewRequest(http.MethodPost, "/api/upload/init",
		strings.NewReader(`{"vol":"demo","dir":"/","name":"huge8k.png","size":2097152000}`)))
	if recBig.Code != http.StatusOK {
		t.Fatalf("init 2GB image status = %d, want 200 (body=%s)", recBig.Code, recBig.Body.String())
	}

	// 2. 分片上传 commit（未调 /api/upload/thumb）
	fCommit := newFakeFiles()
	thumbsCommit := newThumbCache(t.TempDir())
	apiCommit := newTestUploadAPI(t, fCommit)
	apiCommit.thumbs = thumbsCommit

	id := initSession(t, apiCommit, `{"vol":"demo","dir":"/","name":"shot.png","size":`+jsonNumber(len(pngBytes))+`}`)
	if rec := putChunk(t, apiCommit, id, 0, string(pngBytes)); rec.Code != http.StatusOK {
		t.Fatalf("chunk status = %d", rec.Code)
	}
	recCommit := httptest.NewRecorder()
	apiCommit.handleCommit(recCommit, httptest.NewRequest(http.MethodPost, "/api/upload/commit?id="+id, nil))
	if recCommit.Code != http.StatusOK {
		t.Fatalf("commit status = %d, body = %s", recCommit.Code, recCommit.Body.String())
	}
	if fCommit.lastThumb == "" {
		t.Fatal("commit 未自动生成图片缩略图传给 AdoptUpload")
	}
	t.Cleanup(func() { _ = os.Remove(fCommit.lastThumb) })
	thumbData, err := os.ReadFile(fCommit.lastThumb)
	if err != nil {
		t.Fatalf("ReadFile(lastThumb): %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(thumbData))
	if err != nil {
		t.Fatalf("commit auto thumb is not valid JPEG: %v", err)
	}
	if img.Bounds().Dx() > thumbMaxSide || img.Bounds().Dy() > thumbMaxSide {
		t.Fatalf("commit auto thumb size = %dx%d, want <= %d", img.Bounds().Dx(), img.Bounds().Dy(), thumbMaxSide)
	}
	// 验证本地 thumbs 缓存已预热
	eCommit, _ := fCommit.Info(context.Background(), "/shot.png")
	if cached := thumbsCommit.load("demo", "/shot.png", thumbKey("demo", "/shot.png", eCommit)); len(cached) == 0 {
		t.Fatal("commit 后本地 thumbs 缓存未预热")
	}

	// 3. adopt 上传（未传 thumb 参数）
	fAdopt := newFakeFiles()
	thumbsAdopt := newThumbCache(t.TempDir())
	apiAdopt := newTestUploadAPI(t, fAdopt)
	apiAdopt.thumbs = thumbsAdopt

	srcImg := filepath.Join(t.TempDir(), "local8k.png")
	if err := os.WriteFile(srcImg, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	q := "?vol=demo&dir=/&name=local8k.png&path=" + url.QueryEscape(srcImg)
	recAdopt := httptest.NewRecorder()
	apiAdopt.handleAdopt(recAdopt, httptest.NewRequest(http.MethodPost, "/api/upload/adopt"+q, nil))
	if recAdopt.Code != http.StatusOK {
		t.Fatalf("adopt status = %d, body = %s", recAdopt.Code, recAdopt.Body.String())
	}
	if fAdopt.lastThumb == "" {
		t.Fatal("adopt 未自动生成图片缩略图传给 AdoptUpload")
	}
	t.Cleanup(func() { _ = os.Remove(fAdopt.lastThumb) })
	adoptThumb, err := os.ReadFile(fAdopt.lastThumb)
	if err != nil {
		t.Fatalf("ReadFile(adopt lastThumb): %v", err)
	}
	img2, err := jpeg.Decode(bytes.NewReader(adoptThumb))
	if err != nil {
		t.Fatalf("adopt auto thumb is not valid JPEG: %v", err)
	}
	if img2.Bounds().Dx() > thumbMaxSide || img2.Bounds().Dy() > thumbMaxSide {
		t.Fatalf("adopt auto thumb size = %dx%d, want <= %d", img2.Bounds().Dx(), img2.Bounds().Dy(), thumbMaxSide)
	}
	eAdopt, _ := fAdopt.Info(context.Background(), "/local8k.png")
	if cached := thumbsAdopt.load("demo", "/local8k.png", thumbKey("demo", "/local8k.png", eAdopt)); len(cached) == 0 {
		t.Fatal("adopt 后本地 thumbs 缓存未预热")
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
