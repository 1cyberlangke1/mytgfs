package web

// 缓存生命周期测试：缓存文件在删文件/删卷/覆盖写时必须跟着消失，
// 不允许孤儿堆积。布局：thumbs/<vol>/<路径哈希>-<kind>-<版本>。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFileForTest(t *testing.T, path string, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// purgeEntry 只删同一路径的缓存，别的路径不动。
func TestPurgeEntryRemovesOnlyThatPath(t *testing.T) {
	dir := t.TempDir()
	keep := posterPath(dir, "demo", "/keep.txt", "111")
	kill := posterPath(dir, "demo", "/kill.txt", "222")
	other := posterPath(dir, "demo2", "/kill.txt", "222")
	writeFileForTest(t, keep, "k")
	writeFileForTest(t, kill, "k")
	writeFileForTest(t, other, "o")

	removed := (&thumbCache{dir: dir}).purgeEntry("demo", "/kill.txt")
	if removed != 1 {
		t.Fatalf("removed = %d; want 1", removed)
	}
	if _, err := os.Stat(kill); !os.IsNotExist(err) {
		t.Fatal("目标路径的缓存应被删除")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("别的路径缓存不应被动")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("别的卷缓存不应被动")
	}
}

// SweepFlatLegacy 只清根目录下的旧 flat 文件，子目录与新文件不动。
func TestSweepFlatLegacyRemovesOnlyStaleFlatFiles(t *testing.T) {
	dir := t.TempDir()
	oldFlat := filepath.Join(dir, "poster-deadbeef-0.jpg")
	newFlat := filepath.Join(dir, "poster-fresh-0.jpg")
	inSub := posterPath(dir, "demo", "/v.mp4", "0")
	writeFileForTest(t, oldFlat, "old")
	writeFileForTest(t, newFlat, "new")
	writeFileForTest(t, inSub, "sub")

	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldFlat, past, past); err != nil {
		t.Fatal(err)
	}

	removed := SweepFlatLegacy(dir, time.Hour)
	if removed != 1 {
		t.Fatalf("removed = %d; want 1", removed)
	}
	if _, err := os.Stat(oldFlat); !os.IsNotExist(err) {
		t.Fatal("旧 flat 文件应被清掉")
	}
	if _, err := os.Stat(newFlat); err != nil {
		t.Fatal("新 flat 文件不应被清")
	}
	if _, err := os.Stat(inSub); err != nil {
		t.Fatal("子目录里的缓存不应被清")
	}
}

// posterPath 的 v 参数必须收敛成数字，防路径注入；非法/空版本回落 0。
func TestPosterPathSanitizesVersion(t *testing.T) {
	dir := t.TempDir()
	safe := posterPath(dir, "demo", "/v.mp4", "123")
	if filepath.Dir(safe) != filepath.Join(dir, "demo") {
		t.Fatalf("safe 路径越界: %s", safe)
	}
	evil := posterPath(dir, "demo", "/v.mp4", "../../evil")
	if filepath.Dir(evil) != filepath.Join(dir, "demo") {
		t.Fatalf("evil 版本号应回落 0，不得越界: %s", evil)
	}
	zero := posterPath(dir, "demo", "/v.mp4", "0")
	rfc1 := posterPath(dir, "demo", "/v.mp4", "2026-01-01T00:00:00Z")
	rfc2 := posterPath(dir, "demo", "/v.mp4", "2026-01-02T00:00:00Z")
	if filepath.Dir(rfc1) != filepath.Join(dir, "demo") || rfc1 == rfc2 || rfc1 == zero {
		t.Fatalf("RFC3339 版本号应稳定区分: rfc1=%s rfc2=%s zero=%s", rfc1, rfc2, zero)
	}
	empty := posterPath(dir, "demo", "/v.mp4", "")
	if empty != zero {
		t.Fatalf("空版本号应与 0 同路径: %s", empty)
	}
}

// writeSizedForTest 写一个指定字节数的缓存文件并固定 ModTime（淘汰顺序的锚）。
func writeSizedForTest(t *testing.T, path string, size int, mod time.Time) {
	t.Helper()
	writeFileForTest(t, path, strings.Repeat("x", size))
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("文件应保留: %s (%v)", path, err)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("文件应被淘汰: %s (err=%v)", path, err)
	}
}

// 未超上限：PruneCache 不删任何文件。
func TestPruneCacheUnderLimitRemovesNothing(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "demo", "a.jpg")
	b := filepath.Join(dir, "demo2", "b.jpg")
	writeFileForTest(t, a, strings.Repeat("x", 100))
	writeFileForTest(t, b, strings.Repeat("x", 100))

	removed, freed := PruneCache(dir, 1000)
	if removed != 0 || freed != 0 {
		t.Fatalf("removed=%d freed=%d; want (0, 0)", removed, freed)
	}
	assertExists(t, a)
	assertExists(t, b)
}

// 超上限：跨卷子目录精确按最旧 ModTime 淘汰到 80% 以下，断言 removed/freedBytes 精确数值。
// 总量 400（90+70+100+140），上限 250，目标 int64(250*0.8)=200：
// 删 90 → 310 > 200，再删 70 → 240 > 200，再删 100 → 140 <= 200 停。
// 期望 removed=3、freedBytes=260，仅最新文件保留。
func TestPruneCacheOverLimitEvictsOldestTo80Percent(t *testing.T) {
	if DefaultThumbCacheMaxBytes != 128<<20 {
		t.Fatalf("DefaultThumbCacheMaxBytes = %d; want %d", DefaultThumbCacheMaxBytes, 128<<20)
	}
	dir := t.TempDir()
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	oldest := filepath.Join(dir, "volA", "oldest.jpg")
	second := filepath.Join(dir, "volB", "second.jpg")
	third := filepath.Join(dir, "volA", "third.jpg")
	newest := filepath.Join(dir, "volB", "newest.jpg")
	writeSizedForTest(t, oldest, 90, base)
	writeSizedForTest(t, second, 70, base.Add(time.Hour))
	writeSizedForTest(t, third, 100, base.Add(2*time.Hour))
	writeSizedForTest(t, newest, 140, base.Add(3*time.Hour))

	removed, freed := PruneCache(dir, 250)
	if removed != 3 || freed != 260 {
		t.Fatalf("removed=%d freed=%d; want (3, 260)", removed, freed)
	}
	assertGone(t, oldest)
	assertGone(t, second)
	assertGone(t, third)
	assertExists(t, newest)
}

// 同 ModTime：按路径字典序先淘汰较小路径，保证顺序确定性。
// 总量 300，上限 250，目标 200：同龄的 a.jpg（路径较小）先删，删完剩 200 即停。
func TestPruneCacheSameModTimeBreaksTieByPath(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	sameA := filepath.Join(dir, "volA", "a.jpg")
	sameB := filepath.Join(dir, "volB", "b.jpg")
	newest := filepath.Join(dir, "volA", "newest.jpg")
	writeSizedForTest(t, sameA, 100, base)
	writeSizedForTest(t, sameB, 100, base)
	writeSizedForTest(t, newest, 100, base.Add(time.Hour))

	removed, freed := PruneCache(dir, 250)
	if removed != 1 || freed != 100 {
		t.Fatalf("removed=%d freed=%d; want (1, 100)", removed, freed)
	}
	assertGone(t, sameA)
	assertExists(t, sameB)
	assertExists(t, newest)
}

// 目录不存在：安全返回 (0, 0)。
func TestPruneCacheNonexistentDir(t *testing.T) {
	removed, freed := PruneCache(filepath.Join(t.TempDir(), "nope"), 1024)
	if removed != 0 || freed != 0 {
		t.Fatalf("removed=%d freed=%d; want (0, 0)", removed, freed)
	}
}

// maybePruneThumbs 节流：10 分钟内第二次调用不更新上次清理时间。
func TestMaybePruneThumbsThrottles(t *testing.T) {
	dir := filepath.Clean(t.TempDir())
	writeFileForTest(t, filepath.Join(dir, "volA", "a.jpg"), "x")
	defer func() {
		pruneMu.Lock()
		delete(lastPruneTimes, dir)
		pruneMu.Unlock()
	}()

	maybePruneThumbs(dir)
	pruneMu.Lock()
	first, ok := lastPruneTimes[dir]
	pruneMu.Unlock()
	if !ok || first.IsZero() {
		t.Fatal("首次调用应记录清理时间")
	}
	maybePruneThumbs(dir)
	pruneMu.Lock()
	second := lastPruneTimes[dir]
	pruneMu.Unlock()
	if !second.Equal(first) {
		t.Fatalf("节流窗口内不应重复触发: first=%v second=%v", first, second)
	}
}

// thumbCache.save 覆盖写时清掉同路径旧键：覆盖不留孤儿。
func TestThumbCacheSaveCleansStaleKeys(t *testing.T) {
	c := newThumbCache(t.TempDir())
	stale := []byte{1}
	fresh := []byte{2}

	c.save("demo", "/v.mp4", "key-v1-mtime-a", stale)
	if got := c.load("demo", "/v.mp4", "key-v1-mtime-a"); got == nil {
		t.Fatal("旧键应可读")
	}
	c.save("demo", "/v.mp4", "key-v2-mtime-b", fresh)
	if got := c.load("demo", "/v.mp4", "key-v2-mtime-b"); got == nil {
		t.Fatal("新键应可读")
	}
	if got := c.load("demo", "/v.mp4", "key-v1-mtime-a"); got != nil {
		t.Fatal("覆盖写后旧键应被清掉")
	}
}
