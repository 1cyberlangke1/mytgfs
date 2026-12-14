package web

// /api/vthumb 与 /api/cover 在带版本参数 v= 时的不可变缓存头单测。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeCoverCacheSource struct {
	data    []byte
	version string
}

func (f *fakeCoverCacheSource) HasVolume(name string) bool { return name == "demo" }
func (f *fakeCoverCacheSource) CoverVersion(context.Context, string) (string, error) {
	return f.version, nil
}
func (f *fakeCoverCacheSource) CoverImage(context.Context, string) ([]byte, string, error) {
	return f.data, f.version, nil
}
func (f *fakeCoverCacheSource) SetCover(context.Context, string, []byte) error { return nil }
func (f *fakeCoverCacheSource) Title(context.Context, string) (string, error)  { return "demo", nil }
func (f *fakeCoverCacheSource) SetTitle(context.Context, string, string) error { return nil }

func TestVideoThumbCacheControl(t *testing.T) {
	const wantImmutable = "public, max-age=31536000, immutable"
	const wantDefault = "private, max-age=86400"

	h := handleFileVideoThumb(t.TempDir(), func(_ context.Context, _, _ string) ([]byte, string, error) {
		return []byte{0xFF, 0xD8, 0xFF, 0xD9}, "v1", nil
	})

	t.Run("with_v_immutable", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/a.mp4&v=1700000000", nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != wantImmutable {
			t.Fatalf("Cache-Control = %q, want %q", got, wantImmutable)
		}
	})

	t.Run("without_v_preserves_existing", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/a.mp4", nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != wantDefault {
			t.Fatalf("Cache-Control = %q, want %q", got, wantDefault)
		}
	})
}

func TestCoverCacheControl(t *testing.T) {
	const wantImmutable = "public, max-age=31536000, immutable"
	const wantDefault = "private, max-age=604800"

	h := handleVolumeCover(&fakeCoverCacheSource{
		data:    []byte{0xFF, 0xD8, 0xFF, 0xD9},
		version: "photo-99",
	})

	t.Run("with_v_immutable", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/cover?vol=demo&v=photo-99", nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != wantImmutable {
			t.Fatalf("Cache-Control = %q, want %q", got, wantImmutable)
		}
	})

	t.Run("without_v_preserves_existing", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/cover?vol=demo", nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != wantDefault {
			t.Fatalf("Cache-Control = %q, want %q", got, wantDefault)
		}
	})
}
