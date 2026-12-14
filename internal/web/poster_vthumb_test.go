package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mytgfs/internal/fm"
)

type modFiles struct {
	*fakeFiles
	info map[string]fm.Entry
}

func (m *modFiles) Info(_ context.Context, p string) (fm.Entry, error) {
	if e, ok := m.info[p]; ok {
		return e, nil
	}
	return fm.Entry{}, os.ErrNotExist
}

// TestPosterUploadedWithoutVersionIsServedByVThumb verifies /api/poster aligns its cache key
// with the node's UpdatedAt so /api/vthumb?v=<UpdatedAt> serves the uploaded poster.
func TestPosterUploadedWithoutVersionIsServedByVThumb(t *testing.T) {
	mod := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	ff := &modFiles{
		fakeFiles: newFakeFiles(),
		info: map[string]fm.Entry{
			"/clip.mp4": {Name: "clip.mp4", Size: 1024, Mod: mod},
		},
	}

	remoteCalls := 0
	h := NewHandler(filepath.Join(t.TempDir(), "config.toml"), Options{
		ThumbDir: t.TempDir(),
		Files: func(vol string) (fm.Files, bool) {
			if vol == "demo" {
				return ff, true
			}
			return nil, false
		},
		VideoThumb: func(_ context.Context, _, _ string) ([]byte, string, error) {
			remoteCalls++
			return []byte("\xff\xd8\xff\xe0remote"), "1", nil
		},
	})

	posterBytes := []byte("\xff\xd8\xff\xe0browser-poster")
	postReq := httptest.NewRequest(http.MethodPost, "/api/poster?vol=demo&path=/clip.mp4", bytes.NewReader(posterBytes))
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/poster status = %d, want 200; body=%s", postRec.Code, postRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/clip.mp4&v="+mod.Format(time.RFC3339), nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/vthumb status = %d, want 200", getRec.Code)
	}
	if remoteCalls != 0 {
		t.Fatalf("VideoThumb called %d times, want 0 (should serve cached browser poster)", remoteCalls)
	}
	if !bytes.Equal(getRec.Body.Bytes(), posterBytes) {
		t.Fatalf("GET /api/vthumb body = %q, want %q", getRec.Body.Bytes(), posterBytes)
	}
}

// TestPosterOversizeReturns413 verifies /api/poster returns 413 on payloads exceeding maxPosterBytes.
func TestPosterOversizeReturns413(t *testing.T) {
	ph := handleAPIPoster(t.TempDir(), false)
	oversize := make([]byte, maxPosterBytes+1)
	copy(oversize, []byte{0xFF, 0xD8, 0xFF, 0xE0})

	req := httptest.NewRequest(http.MethodPost, "/api/poster?vol=demo&path=/clip.mp4&v=1", bytes.NewReader(oversize))
	rec := httptest.NewRecorder()
	ph(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/poster oversize status = %d, want 413", rec.Code)
	}
}
