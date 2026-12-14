package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"mytgfs/internal/fm"
)

// TestUploadTargetRejectsDotDotInDir verifies uploadTarget rejects ".." segments in dir.
func TestUploadTargetRejectsDotDotInDir(t *testing.T) {
	cases := []struct {
		dir, rel, name string
	}{
		{"/a/../b", "", "x.txt"},
		{"../escape", "", "x.txt"},
		{"/a/b/..", "sub/x.txt", ""},
		{`\a\..\b`, "", "x.txt"},
	}
	for _, tc := range cases {
		got, err := uploadTarget(tc.dir, tc.rel, tc.name)
		if !errors.Is(err, fm.ErrBadPath) {
			t.Fatalf("uploadTarget(%q, %q, %q) = (%q, %v), want fm.ErrBadPath", tc.dir, tc.rel, tc.name, got, err)
		}
	}
}

// TestHandleAdoptRejectsOversizeWith413 verifies handleAdopt enforces uploadMaxFileSize (2 GiB) with 413.
func TestHandleAdoptRejectsOversizeWith413(t *testing.T) {
	tmpDir := t.TempDir()
	bigPath := filepath.Join(tmpDir, "huge.bin")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := f.Truncate(uploadMaxFileSize + 1); err != nil {
		_ = f.Close()
		t.Fatalf("Truncate: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ff := newFakeFiles()
	up := newUploadAPIWithMode(func(vol string) (fm.Files, bool) {
		return ff, vol == "demo"
	}, tmpDir, true)

	body, _ := json.Marshal(adoptRequest{
		Vol:  "demo",
		Dir:  "/",
		Name: "huge.bin",
		Path: bigPath,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/upload/adopt", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	up.handleAdopt(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("handleAdopt oversize status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
}

// TestCopyFdToTempLimitOverflowCleansTemp verifies copyFdToTempLimit returns errUploadTooLarge and deletes the temp file.
func TestCopyFdToTempLimitOverflowCleansTemp(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "payload.bin")
	if err := os.WriteFile(srcFile, make([]byte, 128), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, _, _, err := copyFdToTempLimit(dstDir, srcFile, 64)
	if !errors.Is(err, errUploadTooLarge) {
		t.Fatalf("copyFdToTempLimit err = %v, want errUploadTooLarge", err)
	}
	entries, err := os.ReadDir(dstDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp file leaked after overflow: %v", entries)
	}
}
