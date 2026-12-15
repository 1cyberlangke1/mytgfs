package web

import (
	"os"
	"sync"
	"sync/atomic"
	"time"

	"mytgfs/internal/config"
)

// configCache caches parsed config.Config keyed by os.Stat ModTime and Size.
// Steady-state calls only stat config.toml and skip file open/read/TOML parse,
// while any edit to config.toml invalidates the cache immediately.
type configCache struct {
	path string

	mu      sync.RWMutex
	loaded  bool
	modTime time.Time
	size    int64
	cfg     config.Config

	loads atomic.Int64
}

func newConfigCache(path string) *configCache {
	return &configCache{path: path}
}

// Load returns the cached config when config.toml's ModTime and Size are unchanged,
// or reloads and caches it from disk on first call or after any modification.
func (c *configCache) Load() (config.Config, error) {
	if c == nil || c.path == "" {
		return config.Load("")
	}
	st, err := os.Stat(c.path)
	if err != nil {
		c.Invalidate()
		return config.Load(c.path)
	}
	mod := st.ModTime()
	size := st.Size()

	c.mu.RLock()
	if c.loaded && c.size == size && c.modTime.Equal(mod) {
		cfg := c.cfg
		c.mu.RUnlock()
		return cfg, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded && c.size == size && c.modTime.Equal(mod) {
		return c.cfg, nil
	}
	cfg, err := config.Load(c.path)
	if err != nil {
		return config.Config{}, err
	}
	c.cfg = cfg
	c.modTime = mod
	c.size = size
	c.loaded = true
	c.loads.Add(1)
	return cfg, nil
}

// Invalidate drops any cached config so the next Load reads from disk.
func (c *configCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.RLock()
	loaded := c.loaded
	c.mu.RUnlock()
	if !loaded {
		return
	}
	c.mu.Lock()
	c.loaded = false
	c.mu.Unlock()
}

// loadCount returns the number of disk parses performed by this cache (for tests).
func (c *configCache) loadCount() int64 {
	if c == nil {
		return 0
	}
	return c.loads.Load()
}
