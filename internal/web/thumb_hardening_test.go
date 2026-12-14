package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"mytgfs/internal/fm"
)

// TestErrorResponsesDoNotLeakCacheHeaders verifies 404/502/415 responses never carry ETag or Cache-Control.
func TestErrorResponsesDoNotLeakCacheHeaders(t *testing.T) {
	t.Run("vthumb 404", func(t *testing.T) {
		h := handleFileVideoThumb(t.TempDir(), func(context.Context, string, string) ([]byte, string, error) {
			return nil, "", os.ErrNotExist
		})
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/missing.mp4&v=123", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "" {
			t.Fatalf("404 leaked Cache-Control: %q", cc)
		}
		if etag := rec.Header().Get("ETag"); etag != "" {
			t.Fatalf("404 leaked ETag: %q", etag)
		}
	})

	t.Run("vthumb 502", func(t *testing.T) {
		h := handleFileVideoThumb(t.TempDir(), func(context.Context, string, string) ([]byte, string, error) {
			return nil, "", errors.New("upstream error")
		})
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/api/vthumb?vol=demo&path=/err.mp4&v=123", nil))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "" {
			t.Fatalf("502 leaked Cache-Control: %q", cc)
		}
		if etag := rec.Header().Get("ETag"); etag != "" {
			t.Fatalf("502 leaked ETag: %q", etag)
		}
	})

	t.Run("thumb 415", func(t *testing.T) {
		ff := &modFiles{
			fakeFiles: newFakeFiles(),
			info: map[string]fm.Entry{
				"/bad.jpg": {Name: "bad.jpg", Size: 100, Mod: time.Now()},
			},
		}
		api := newFilesAPI(
			func(vol string) (fm.Files, bool) { return ff, vol == "demo" },
			func() []string { return []string{"demo"} },
			nil,
			t.TempDir(),
		)
		h := handleFileThumb(api)
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/api/thumb?vol=demo&path=/bad.jpg", nil))
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d, want 415", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "" {
			t.Fatalf("415 leaked Cache-Control: %q", cc)
		}
		if etag := rec.Header().Get("ETag"); etag != "" {
			t.Fatalf("415 leaked ETag: %q", etag)
		}
	})
}

// TestThumbCacheObtainLeaderCancelOnSemDoesNotPoisonWaiter verifies a leader cancelling while
// waiting on c.sem does not fail a coalesced waiter with nil.
func TestThumbCacheObtainLeaderCancelOnSemDoesNotPoisonWaiter(t *testing.T) {
	c := newThumbCache(t.TempDir())
	// Saturate semaphore slots.
	capSem := cap(c.sem)
	for range capSem {
		c.sem <- struct{}{}
	}

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()

	want := []byte("\xff\xd8\xff\xe0ok-thumb")
	gen := func(context.Context) []byte { return want }

	leaderDone := make(chan []byte, 1)
	go func() {
		leaderDone <- c.obtain(leaderCtx, "demo", "/a.jpg", "k1", gen)
	}()

	// Wait until leader registers inflight entry.
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.mu.Lock()
		_, registered := c.inflight["k1"]
		c.mu.Unlock()
		if registered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("leader never registered inflight")
		}
		time.Sleep(5 * time.Millisecond)
	}

	waiterDone := make(chan []byte, 1)
	go func() {
		waiterDone <- c.obtain(context.Background(), "demo", "/a.jpg", "k1", gen)
	}()
	time.Sleep(30 * time.Millisecond)

	// Cancel leader while semaphore is still full.
	leaderCancel()
	select {
	case got := <-leaderDone:
		if got != nil {
			t.Fatalf("cancelled leader got %q, want nil", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return promptly on cancel")
	}

	// Release semaphore slots; waiter should still get the thumbnail.
	for range capSem {
		<-c.sem
	}
	select {
	case got := <-waiterDone:
		if string(got) != string(want) {
			t.Fatalf("waiter got %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not finish")
	}
}
