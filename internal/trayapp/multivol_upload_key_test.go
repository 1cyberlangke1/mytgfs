package trayapp

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mytgfs/internal/app"
	"mytgfs/internal/config"
	"mytgfs/internal/index"
	"mytgfs/internal/notify"
	"mytgfs/internal/queue"
	"mytgfs/internal/vfs"
)

type captureNotifySender struct {
	mu   sync.Mutex
	sent []string
}

func (c *captureNotifySender) Send(_, body string) error {
	c.mu.Lock()
	c.sent = append(c.sent, body)
	c.mu.Unlock()
	return nil
}
func (c *captureNotifySender) UpdateProgress(string, string, int) error { return nil }
func (c *captureNotifySender) ClearProgress() error                     { return nil }

func newVolWithRunningUpload(t *testing.T, volName, fileName string) (*trayVolume, *sql.DB) {
	t.Helper()
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	dsn := filepath.Join(t.TempDir(), volName+".db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	q, err := queue.Open(db, 1, nil)
	if err != nil {
		t.Fatalf("queue.Open: %v", err)
	}
	t.Cleanup(q.Close)

	id, err := q.Enqueue(context.Background(), queue.Job{Volume: volName, Kind: queue.KindUpload, Name: fileName})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if id != 1 {
		t.Fatalf("expected job ID 1 for %s, got %d", volName, id)
	}
	if _, err := db.Exec(`UPDATE jobs SET state = 'running' WHERE id = 1`); err != nil {
		t.Fatalf("mark running: %v", err)
	}

	fsys := vfs.New(context.Background(), idx, nil, 4096, nil)
	fsys.SetQueue(q)
	t.Cleanup(fsys.Close)

	return &trayVolume{name: volName, idx: idx, fsys: fsys}, db
}

// TestMultiVolumeUploadIDCollision verifies two volumes with the same upload job ID do not collide.
func TestMultiVolumeUploadIDCollision(t *testing.T) {
	volA, dbA := newVolWithRunningUpload(t, "volA", "/a.txt")
	volB, _ := newVolWithRunningUpload(t, "volB", "/b.txt")

	reg := app.NewVolumeRegistry[*trayVolume]()
	reg.Put("volA", volA)
	reg.Put("volB", volB)

	sender := &captureNotifySender{}
	yes := true
	cfg := config.Config{Notify: config.Notify{NotifyTransferComplete: &yes}}
	appRoot := app.New(cfg, app.Options{})
	nh := notify.NewHub(notify.Options{
		Sender:                  sender,
		TransferCompleteEnabled: func() bool { return true },
		MergeWindow:             20 * time.Millisecond,
	})
	t.Cleanup(nh.Close)

	rt := &trayRuntime{
		reg:           reg,
		appRoot:       appRoot,
		notifyHub:     nh,
		prevDownloads: map[string]string{},
	}

	// Snapshot 1: both volA(id=1) and volB(id=1) are running.
	rt.syncTransferNotifications()

	// Finish volA(id=1), keep volB(id=1) running.
	if _, err := dbA.Exec(`UPDATE jobs SET state = 'done' WHERE id = 1`); err != nil {
		t.Fatalf("mark done: %v", err)
	}
	rt.syncTransferNotifications()

	deadline := time.Now().Add(2 * time.Second)
	for {
		sender.mu.Lock()
		got := append([]string(nil), sender.sent...)
		sender.mu.Unlock()
		if len(got) > 0 {
			if got[0] != "a.txt" {
				t.Fatalf("notified %v, want [a.txt]", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("volA upload completion notification was lost due to multi-volume ID collision")
		}
		time.Sleep(15 * time.Millisecond)
	}
}
