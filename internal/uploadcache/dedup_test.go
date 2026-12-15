package uploadcache

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mytgfs/internal/telegramstore"
)

// TestSaveSkipsIdenticalDiskWrite verifies that repeated Save calls with the
// exact same serialized UploadResume skip redundant disk writes, while
// modified content or post-Clear saves still persist to disk.
func TestSaveSkipsIdenticalDiskWrite(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	const key = "same-sha-key"
	r1 := &telegramstore.UploadResume{
		FileID:     42,
		PartSize:   524288,
		TotalParts: 10,
		Done:       []int{0, 1, 2},
	}

	if err := s.Save(key, r1); err != nil {
		t.Fatalf("first Save: %v", err)
	}

	p := filepath.Join(dir, key+".json")
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(p, past, past); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Second Save with identical bytes must not rewrite the file on disk.
	r1Copy := &telegramstore.UploadResume{
		FileID:     42,
		PartSize:   524288,
		TotalParts: 10,
		Done:       []int{0, 1, 2},
	}
	if err := s.Save(key, r1Copy); err != nil {
		t.Fatalf("second identical Save: %v", err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat after identical Save: %v", err)
	}
	if !info.ModTime().Equal(past) {
		t.Fatalf("identical Save rewrote file on disk: modtime=%v, want unchanged %v", info.ModTime(), past)
	}

	// Modified content must write to disk and update modtime.
	r2 := &telegramstore.UploadResume{
		FileID:     42,
		PartSize:   524288,
		TotalParts: 10,
		Done:       []int{0, 1, 2, 3},
	}
	if err := s.Save(key, r2); err != nil {
		t.Fatalf("modified Save: %v", err)
	}
	info, err = os.Stat(p)
	if err != nil {
		t.Fatalf("Stat after modified Save: %v", err)
	}
	if info.ModTime().Equal(past) {
		t.Fatal("modified Save did not write to disk")
	}

	// Clear must invalidate cached bytes so re-saving r2 writes back to disk.
	if err := s.Clear(key); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if err := s.Save(key, r2); err != nil {
		t.Fatalf("Save after Clear: %v", err)
	}
	got, err := s.Load(key)
	if err != nil || got == nil || len(got.Done) != 4 {
		t.Fatalf("Load after Clear+Save = (%+v, %v), want 4 done parts", got, err)
	}
}

// BenchmarkSaveIdentical measures repeated identical Save calls to quantify
// disk-write elimination.
func BenchmarkSaveIdentical(b *testing.B) {
	s := New(b.TempDir())
	r := &telegramstore.UploadResume{
		FileID:     99,
		PartSize:   524288,
		TotalParts: 64,
		Done:       []int{0, 1, 2, 3, 4, 5, 6, 7},
	}
	if err := s.Save("bench-key", r); err != nil {
		b.Fatalf("seed Save: %v", err)
	}
	b.ResetTimer()
	for b.Loop() {
		if err := s.Save("bench-key", r); err != nil {
			b.Fatalf("Save: %v", err)
		}
	}
}
