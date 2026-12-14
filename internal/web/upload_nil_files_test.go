package web

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// TestUploadEndpointsWithoutFilesDoNotPanic verifies /api/upload/* returns 503 instead of panicking when opts.Files is nil.
func TestUploadEndpointsWithoutFilesDoNotPanic(t *testing.T) {
	h := NewHandler(filepath.Join(t.TempDir(), "config.toml"), Options{})

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/upload/init"},
		{http.MethodPut, "/api/upload/chunk?id=x&offset=0"},
		{http.MethodPost, "/api/upload/thumb?id=x"},
		{http.MethodPost, "/api/upload/commit?id=x"},
		{http.MethodPost, "/api/upload/adopt"},
		{http.MethodGet, "/api/upload?id=x"},
		{http.MethodDelete, "/api/upload?id=x"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: status = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
}
