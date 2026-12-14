package uploadcache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mytgfs/internal/telegramstore"
)

// TestSaveIdempotentAndRecreatesDeletedDir 校验 Save 幂等覆盖及目录被删后的自愈。
func TestSaveIdempotentAndRecreatesDeletedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "cache")
	s := New(dir)

	r1 := &telegramstore.UploadResume{FileID: 101, PartSize: 524288, TotalParts: 4, Done: []int{0, 1}}
	if err := s.Save("abc123", r1); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	got, err := s.Load("abc123")
	if err != nil || got == nil || got.FileID != 101 || len(got.Done) != 2 {
		t.Fatalf("Load after first Save = (%+v, %v)", got, err)
	}

	// 幂等覆写（此时 dirReady=true，不再重复 MkdirAll）
	r2 := &telegramstore.UploadResume{FileID: 101, PartSize: 524288, TotalParts: 4, Done: []int{0, 1, 2}}
	if err := s.Save("abc123", r2); err != nil {
		t.Fatalf("second Save: %v", err)
	}
	got, err = s.Load("abc123")
	if err != nil || got == nil || len(got.Done) != 3 || got.TotalParts != 4 {
		t.Fatalf("Load after second Save = (%+v, %v)", got, err)
	}

	// 运行期间目录被外部删掉：遇到 os.ErrNotExist 应自动补建目录并写成功
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	r3 := &telegramstore.UploadResume{FileID: 202, PartSize: 524288, TotalParts: 8, Done: []int{0, 1, 2, 3, 4}}
	if err := s.Save("abc123", r3); err != nil {
		t.Fatalf("Save after dir deleted: %v", err)
	}
	got, err = s.Load("abc123")
	if err != nil || got == nil || got.FileID != 202 || len(got.Done) != 5 {
		t.Fatalf("Load after recovery = (%+v, %v)", got, err)
	}
}

// TestSaveCrossPlatformPathSafety 校验 Windows/POSIX 特殊字符与路径穿越键不会逃出目录。
func TestSaveCrossPlatformPathSafety(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)

	keys := []string{
		"",
		`../escape/key`,
		`..\win\escape`,
		`C:\Users\name:stream*?<>|".txt`,
		"a/b/c:d",
	}
	for i, k := range keys {
		p := s.path(k)
		if filepath.Dir(p) != dir {
			t.Fatalf("key %q escaped dir: path=%q dir=%q", k, p, dir)
		}
		base := filepath.Base(p)
		for _, bad := range []string{"/", `\`, ":", "*", "?", `"`, "<", ">", "|", ".."} {
			if strings.Contains(base, bad) {
				t.Fatalf("key %q produced unsafe filename %q (contains %q)", k, base, bad)
			}
		}
		r := &telegramstore.UploadResume{FileID: int64(i + 1), PartSize: 524288, TotalParts: 2, Done: []int{0}}
		if err := s.Save(k, r); err != nil {
			t.Fatalf("Save(%q): %v", k, err)
		}
		got, err := s.Load(k)
		if err != nil || got == nil || got.FileID != int64(i+1) {
			t.Fatalf("Load(%q) = (%+v, %v)", k, got, err)
		}
	}
}
