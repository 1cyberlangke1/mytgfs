package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mytgfs/internal/config"
)

func TestConfigCacheLiveReloadAndReuse(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	dlA := filepath.Join(dir, "downloads-a")
	dlB := filepath.Join(dir, "downloads-b")

	initial := "[downloads]\ndir = \"" + filepath.ToSlash(dlA) + "\"\nbackfill_thumb_on_download = true\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}

	cache := newConfigCache(cfgPath)

	// Steady-state repeated reads must parse from disk only once.
	for i := range 20 {
		cfg, err := cache.Load()
		if err != nil {
			t.Fatalf("load #%d failed: %v", i, err)
		}
		if cfg.Downloads.Dir != filepath.ToSlash(dlA) {
			t.Fatalf("load #%d dir = %q, want %q", i, cfg.Downloads.Dir, filepath.ToSlash(dlA))
		}
		if !cfg.BackfillThumbEnabled() {
			t.Fatalf("load #%d backfill = false, want true", i)
		}
	}
	if got := cache.loadCount(); got != 1 {
		t.Fatalf("steady-state disk parse count = %d, want 1", got)
	}

	// Live edit to config.toml must take effect immediately on next Load.
	updated := "[downloads]\ndir = \"" + filepath.ToSlash(dlB) + "\"\nbackfill_thumb_on_download = false\n"
	if err := os.WriteFile(cfgPath, []byte(updated), 0o600); err != nil {
		t.Fatalf("write updated config: %v", err)
	}
	// Ensure ModTime differs even on coarse filesystems.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(cfgPath, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	cfg2, err := cache.Load()
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if cfg2.Downloads.Dir != filepath.ToSlash(dlB) {
		t.Fatalf("reloaded dir = %q, want %q", cfg2.Downloads.Dir, filepath.ToSlash(dlB))
	}
	if cfg2.BackfillThumbEnabled() {
		t.Fatal("reloaded backfill = true, want false")
	}
	if got := cache.loadCount(); got != 2 {
		t.Fatalf("post-edit disk parse count = %d, want 2", got)
	}

	// Subsequent steady-state reads stay at 2 parses and are race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				c, err := cache.Load()
				if err != nil {
					t.Errorf("concurrent load failed: %v", err)
					return
				}
				if c.Downloads.Dir != filepath.ToSlash(dlB) {
					t.Errorf("concurrent dir = %q, want %q", c.Downloads.Dir, filepath.ToSlash(dlB))
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := cache.loadCount(); got != 2 {
		t.Fatalf("after concurrent reads parse count = %d, want 2", got)
	}
}

func TestHTTPServerTimeoutsAndLimits(t *testing.T) {
	srv := newHTTPServer(context.Background(), http.NewServeMux())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 1<<20)
	}
}

func BenchmarkConfigCache(b *testing.B) {
	dir := b.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	content := `
[web]
port = 8720

[downloads]
dir = "data/downloads"
backfill_thumb_on_download = true

[notify]
notify_transfer_complete = false
notify_android_progress = false
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		b.Fatalf("write config: %v", err)
	}

	b.Run("Before_DirectLoad", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			cfg, err := config.Load(cfgPath)
			if err != nil {
				b.Fatal(err)
			}
			_ = cfg.Downloads.Dir
			_ = cfg.BackfillThumbEnabled()
		}
	})

	b.Run("After_CachedLoad", func(b *testing.B) {
		cache := newConfigCache(cfgPath)
		if _, err := cache.Load(); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			cfg, err := cache.Load()
			if err != nil {
				b.Fatal(err)
			}
			_ = cfg.Downloads.Dir
			_ = cfg.BackfillThumbEnabled()
		}
	})
}
