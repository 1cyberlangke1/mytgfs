package web

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mytgfs/internal/fm"
)

// TestFinalizeRunsBackfillThumbAsyncAfterTaskRemoval verifies finalize removes the task and notifies
// without blocking on backfillThumb, and Close waits cleanly for in-flight backfill goroutines.
func TestFinalizeRunsBackfillThumbAsyncAfterTaskRemoval(t *testing.T) {
	dir := t.TempDir()
	tmpFile := filepath.Join(dir, "part.tmp")
	if err := os.WriteFile(tmpFile, []byte("not-an-image"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	started := make(chan struct{})
	release := make(chan struct{})

	d := newDownloadStore(func() string { return dir }, nil, nil)
	d.thumbs = newThumbCache(t.TempDir())
	d.backfillEnabled = func() bool {
		close(started)
		<-release
		return false
	}

	task := &downloadTask{
		ID:    "dl-1",
		Name:  "photo.jpg",
		Vol:   "demo",
		Path:  "/photo.jpg",
		State: downloadRunning,
		dir:   dir,
		tmp:   tmpFile,
		entry: fm.Entry{Name: "photo.jpg", Size: 12, Mod: time.Now()},
	}
	d.mu.Lock()
	d.tasks[task.ID] = task
	d.order = []string{task.ID}
	d.mu.Unlock()

	finDone := make(chan struct{})
	go func() {
		defer close(finDone)
		d.finalize(task)
	}()

	select {
	case <-finDone:
	case <-time.After(500 * time.Millisecond):
		close(release)
		t.Fatal("finalize blocked on backfillThumb instead of running it asynchronously")
	}

	d.mu.Lock()
	_, stillPresent := d.tasks[task.ID]
	d.mu.Unlock()
	if stillPresent {
		close(release)
		t.Fatal("task still present in d.tasks after finalize")
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("async backfillThumb did not start")
	}

	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		d.Close()
	}()

	select {
	case <-closeDone:
		close(release)
		t.Fatal("Close returned before in-flight backfillThumb finished")
	case <-time.After(40 * time.Millisecond):
	}

	close(release)
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish after backfillThumb completed")
	}
}
