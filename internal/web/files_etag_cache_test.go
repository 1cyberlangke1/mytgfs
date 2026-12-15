package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mytgfs/internal/fm"
	"mytgfs/internal/index"
)

// sqliteRevFiles wraps a real *index.Index as fm.Files + fm.AllLister + Rev().
type sqliteRevFiles struct {
	*fakeFiles
	idx          *index.Index
	listAllCalls atomic.Int64
}

func (f *sqliteRevFiles) ListAll(ctx context.Context) ([]fm.AllEntry, error) {
	f.listAllCalls.Add(1)
	nodes, err := f.idx.ListPrefix(ctx, "/")
	if err != nil {
		return nil, err
	}
	out := make([]fm.AllEntry, 0, len(nodes))
	for _, n := range nodes {
		if n.Path == "" || n.Path == "/" {
			continue
		}
		out = append(out, fm.AllEntry{
			Path: n.Path,
			Dir:  n.IsDir,
			Size: n.Size,
			Mod:  time.Unix(n.Mtime, 0),
		})
	}
	return out, nil
}

func (f *sqliteRevFiles) Rev() uint64 {
	return f.idx.Rev()
}

// memRevFiles is an in-memory AllLister with an explicit atomic revision counter.
type memRevFiles struct {
	*fakeFiles
	mu           sync.RWMutex
	entries      []fm.AllEntry
	rev          atomic.Uint64
	listAllCalls atomic.Int64
}

func (f *memRevFiles) ListAll(ctx context.Context) ([]fm.AllEntry, error) {
	f.listAllCalls.Add(1)
	f.mu.RLock()
	out := make([]fm.AllEntry, len(f.entries))
	copy(out, f.entries)
	f.mu.RUnlock()
	return out, nil
}

func (f *memRevFiles) Rev() uint64 {
	return f.rev.Load()
}

func newTestFilesHandler(t testing.TB, vol string, store fm.Files) http.HandlerFunc {
	t.Helper()
	api := newFilesAPI(
		func(v string) (fm.Files, bool) {
			if v == vol {
				return store, true
			}
			return nil, false
		},
		func() []string { return []string{vol} },
		nil,
		t.TempDir(),
	)
	return handleAPIFiles(api)
}

func TestAPIFilesAllETagCacheHitSkipsListAll(t *testing.T) {
	ctx := context.Background()
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()

	if err := idx.PutNode(ctx, index.Node{ID: 1, ParentID: 0, Name: "docs", IsDir: true, Mtime: 1700000000}); err != nil {
		t.Fatalf("PutNode dir: %v", err)
	}
	if err := idx.PutNode(ctx, index.Node{ID: 2, ParentID: 1, Name: "a.txt", Size: 123, Mtime: 1700000001}); err != nil {
		t.Fatalf("PutNode file: %v", err)
	}

	store := &sqliteRevFiles{fakeFiles: newFakeFiles(), idx: idx}
	h := newTestFilesHandler(t, "v1", store)

	// 1. Initial request populates the ETag cache via one ListAll.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 status = %d, want 200", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" || strings.HasPrefix(etag1, "W/") || !strings.HasPrefix(etag1, `"`) {
		t.Fatalf("expected strong quoted ETag, got %q", etag1)
	}
	if got := store.listAllCalls.Load(); got != 1 {
		t.Fatalf("after req1 listAllCalls = %d, want 1", got)
	}

	// 2. Repeated If-None-Match requests must return 304 with ZERO additional ListAll calls.
	for _, inm := range []string{etag1, "W/" + etag1, `"other", ` + etag1} {
		req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
		req.Header.Set("If-None-Match", inm)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q: status = %d, want 304", inm, rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("304 body len = %d, want 0", rec.Body.Len())
		}
		if got := rec.Header().Get("ETag"); got != etag1 {
			t.Fatalf("304 ETag = %q, want %q", got, etag1)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("304 Cache-Control = %q, want no-cache", cc)
		}
		if got := store.listAllCalls.Load(); got != 1 {
			t.Fatalf("If-None-Match=%q triggered ListAll (listAllCalls = %d, want 1)", inm, got)
		}
	}

	// 3. Mismatched If-None-Match returns 200 with full body.
	reqMiss := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqMiss.Header.Set("If-None-Match", `"stale-etag"`)
	recMiss := httptest.NewRecorder()
	h.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusOK {
		t.Fatalf("stale If-None-Match status = %d, want 200", recMiss.Code)
	}
	if got := recMiss.Header().Get("ETag"); got != etag1 {
		t.Fatalf("stale If-None-Match ETag = %q, want %q", got, etag1)
	}

	// 4. Mutating the index bumps Rev() and immediately invalidates the cache.
	if err := idx.PutNode(ctx, index.Node{ID: 3, ParentID: 1, Name: "b.txt", Size: 456, Mtime: 1700000002}); err != nil {
		t.Fatalf("PutNode b.txt: %v", err)
	}
	reqAfterPut := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqAfterPut.Header.Set("If-None-Match", etag1)
	recAfterPut := httptest.NewRecorder()
	h.ServeHTTP(recAfterPut, reqAfterPut)
	if recAfterPut.Code != http.StatusOK {
		t.Fatalf("after PutNode status = %d, want 200", recAfterPut.Code)
	}
	etag2 := recAfterPut.Header().Get("ETag")
	if etag2 == "" || etag2 == etag1 {
		t.Fatalf("expected new ETag after PutNode, got %q (old %q)", etag2, etag1)
	}
	callsAfterPut := store.listAllCalls.Load()

	// 5. Subsequent If-None-Match with etag2 hits cache again with 0 ListAll calls.
	reqHit2 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqHit2.Header.Set("If-None-Match", etag2)
	recHit2 := httptest.NewRecorder()
	h.ServeHTTP(recHit2, reqHit2)
	if recHit2.Code != http.StatusNotModified {
		t.Fatalf("reqHit2 status = %d, want 304", recHit2.Code)
	}
	if got := store.listAllCalls.Load(); got != callsAfterPut {
		t.Fatalf("reqHit2 triggered ListAll: got %d, want %d", got, callsAfterPut)
	}

	// 6. MoveNode and DeleteNode also invalidate immediately.
	if _, _, err := idx.MoveNode(ctx, 3, 1, "b-renamed.txt"); err != nil {
		t.Fatalf("MoveNode: %v", err)
	}
	reqAfterMove := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqAfterMove.Header.Set("If-None-Match", etag2)
	recAfterMove := httptest.NewRecorder()
	h.ServeHTTP(recAfterMove, reqAfterMove)
	if recAfterMove.Code != http.StatusOK {
		t.Fatalf("after MoveNode status = %d, want 200", recAfterMove.Code)
	}
	etag3 := recAfterMove.Header().Get("ETag")
	if etag3 == "" || etag3 == etag2 {
		t.Fatalf("expected new ETag after MoveNode, got %q", etag3)
	}

	if err := idx.DeleteNode(ctx, 3); err != nil {
		t.Fatalf("DeleteNode: %v", err)
	}
	reqAfterDel := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqAfterDel.Header.Set("If-None-Match", etag3)
	recAfterDel := httptest.NewRecorder()
	h.ServeHTTP(recAfterDel, reqAfterDel)
	if recAfterDel.Code != http.StatusOK {
		t.Fatalf("after DeleteNode status = %d, want 200", recAfterDel.Code)
	}
	if got := recAfterDel.Header().Get("ETag"); got != etag1 {
		t.Fatalf("after deleting added node ETag = %q, want original %q", got, etag1)
	}
}

func TestAPIFilesAllETagCacheTruncated(t *testing.T) {
	entries := make([]fm.AllEntry, maxAllFiles+1)
	for i := range entries {
		entries[i] = fm.AllEntry{
			Path: fmt.Sprintf("/f%06d.bin", i),
			Size: int64(i),
			Mod:  time.Unix(1700000000, 0),
		}
	}
	store := &memRevFiles{fakeFiles: newFakeFiles(), entries: entries}
	h := newTestFilesHandler(t, "v1", store)

	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 status = %d, want 200", rec1.Code)
	}
	var body1 struct {
		Files     []fileItem `json:"files"`
		Truncated bool       `json:"truncated"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &body1); err != nil {
		t.Fatalf("unmarshal body1: %v", err)
	}
	if !body1.Truncated || len(body1.Files) != maxAllFiles {
		t.Fatalf("truncated=%v len=%d, want true and %d", body1.Truncated, len(body1.Files), maxAllFiles)
	}
	etag1 := rec1.Header().Get("ETag")

	req2 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req2.Header.Set("If-None-Match", etag1)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("req2 status = %d, want 304", rec2.Code)
	}
	if got := store.listAllCalls.Load(); got != 1 {
		t.Fatalf("req2 listAllCalls = %d, want 1", got)
	}

	// Shrink below maxAllFiles and bump rev.
	store.mu.Lock()
	store.entries = store.entries[:2]
	store.mu.Unlock()
	store.rev.Add(1)

	req3 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req3.Header.Set("If-None-Match", etag1)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("req3 status = %d, want 200", rec3.Code)
	}
	var body3 struct {
		Files     []fileItem `json:"files"`
		Truncated bool       `json:"truncated"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &body3); err != nil {
		t.Fatalf("unmarshal body3: %v", err)
	}
	if body3.Truncated || len(body3.Files) != 2 {
		t.Fatalf("truncated=%v len=%d, want false and 2", body3.Truncated, len(body3.Files))
	}
}

func TestAPIFilesAllETagCacheFallbackWithoutRev(t *testing.T) {
	f := &allListFakeFiles{
		fakeFiles: newFakeFiles(),
		allEntries: []fm.AllEntry{
			{Path: "/a.txt", Size: 10, Mod: time.Unix(1700000000, 0)},
		},
	}
	h := newTestFilesHandler(t, "v1", f)

	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 status = %d, want 200", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")

	req2 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req2.Header.Set("If-None-Match", etag1)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("req2 status = %d, want 304", rec2.Code)
	}
	if got := f.listAllCalls.Load(); got != 2 {
		t.Fatalf("fallback without Rev() should call ListAll each time: got %d, want 2", got)
	}
}

func TestAPIFilesAllETagCacheConcurrent(t *testing.T) {
	ctx := context.Background()
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()

	if err := idx.PutNode(ctx, index.Node{ID: 1, ParentID: 0, Name: "init.txt", Size: 1, Mtime: 1700000000}); err != nil {
		t.Fatalf("PutNode: %v", err)
	}
	store := &sqliteRevFiles{fakeFiles: newFakeFiles(), idx: idx}
	h := newTestFilesHandler(t, "v1", store)

	recInit := httptest.NewRecorder()
	h.ServeHTTP(recInit, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil))
	initETag := recInit.Header().Get("ETag")

	var wg sync.WaitGroup
	// Concurrent readers
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			etag := initETag
			for range 30 {
				req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
				req.Header.Set("If-None-Match", etag)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
					t.Errorf("unexpected status %d", rec.Code)
					return
				}
				if got := rec.Header().Get("ETag"); got != "" {
					etag = got
				}
			}
		}()
	}
	// Concurrent writer
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 2; i <= 25; i++ {
			_ = idx.PutNode(ctx, index.Node{
				ID:       i,
				ParentID: 0,
				Name:     fmt.Sprintf("f%03d.txt", i),
				Size:     int64(i * 10),
				Mtime:    int64(1700000000 + i),
			})
		}
	}()
	wg.Wait()

	// After writes settle, stale initETag must return 200 with latest ETag,
	// and subsequent request with latest ETag must return 304 with 0 ListAll calls.
	reqFinal := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	reqFinal.Header.Set("If-None-Match", initETag)
	recFinal := httptest.NewRecorder()
	h.ServeHTTP(recFinal, reqFinal)
	if recFinal.Code != http.StatusOK {
		t.Fatalf("final status = %d, want 200", recFinal.Code)
	}
	finalETag := recFinal.Header().Get("ETag")
	callsBefore := store.listAllCalls.Load()

	req304 := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
	req304.Header.Set("If-None-Match", finalETag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("final 304 status = %d, want 304", rec304.Code)
	}
	if got := store.listAllCalls.Load(); got != callsBefore {
		t.Fatalf("final 304 triggered ListAll: got %d, want %d", got, callsBefore)
	}
}

func BenchmarkAPIFilesAllETag304(b *testing.B) {
	ctx := context.Background()
	idx, err := index.OpenMemory()
	if err != nil {
		b.Fatalf("OpenMemory: %v", err)
	}
	defer idx.Close()

	const numFiles = 5000
	nodes := make([]index.Node, 0, numFiles+1)
	nodes = append(nodes, index.Node{
		ID: 1, ParentID: 0, Name: "media", IsDir: true, Path: "/media", Mtime: 1700000000,
	})
	for i := range numFiles {
		name := fmt.Sprintf("item_%05d.jpg", i)
		nodes = append(nodes, index.Node{
			ID:       i + 2,
			ParentID: 1,
			Name:     name,
			Path:     "/media/" + name,
			Size:     int64(4096 + i*17),
			Mtime:    int64(1700000000 + i),
		})
	}
	if err := idx.ReplaceAllNodes(ctx, nodes); err != nil {
		b.Fatalf("ReplaceAllNodes: %v", err)
	}

	store := &sqliteRevFiles{fakeFiles: newFakeFiles(), idx: idx}
	h := newTestFilesHandler(b, "v1", store)

	// Warmup request to obtain ETag and populate cache.
	warmRec := httptest.NewRecorder()
	h.ServeHTTP(warmRec, httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil))
	if warmRec.Code != http.StatusOK {
		b.Fatalf("warmup status = %d, want 200", warmRec.Code)
	}
	etag := warmRec.Header().Get("ETag")
	if etag == "" {
		b.Fatalf("warmup returned empty ETag")
	}

	callsBefore := store.listAllCalls.Load()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		req := httptest.NewRequest(http.MethodGet, "/api/files?vol=v1&all=1", nil)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			b.Fatalf("status = %d, want 304", rec.Code)
		}
	}
	b.StopTimer()
	listAllDelta := store.listAllCalls.Load() - callsBefore
	b.ReportMetric(float64(listAllDelta)/float64(b.N), "listAll/op")
}
