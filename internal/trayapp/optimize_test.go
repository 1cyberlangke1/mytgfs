package trayapp

// 常驻优化纯逻辑的单测：参数合并、配置指纹跳过判定、可见性门控、采样间隔。

import (
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

// TestMergeWindowsBrowserArgs 缓存封顶与 e2e 调试参数共存，去重与去空白。
func TestMergeWindowsBrowserArgs(t *testing.T) {
	cases := []struct {
		name  string
		extra []string
		want  []string
	}{
		{"无额外参数只有封顶", nil, []string{webview2DiskCacheArg}},
		{"保留远程调试", []string{"--remote-debugging-port=9333"},
			[]string{webview2DiskCacheArg, "--remote-debugging-port=9333"}},
		{"去空白与空串", []string{"  --foo=1 ", "", "   "},
			[]string{webview2DiskCacheArg, "--foo=1"}},
		{"重复封顶不翻倍", []string{webview2DiskCacheArg, "--a", "--a"},
			[]string{webview2DiskCacheArg, "--a"}},
	}
	for _, c := range cases {
		if got := mergeWindowsBrowserArgs(c.extra); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: mergeWindowsBrowserArgs(%q) = %q，期望 %q", c.name, c.extra, got, c.want)
		}
	}
}

// TestStatFileSig 内容不变指纹不变，大小变化指纹必变。
func TestStatFileSig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("a=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := statFileSig(p)
	if err != nil {
		t.Fatal(err)
	}
	again, err := statFileSig(p)
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatalf("同一文件两次 stat 指纹应相等: %+v vs %+v", first, again)
	}
	if err := os.WriteFile(p, []byte("a=12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := statFileSig(p)
	if err != nil {
		t.Fatal(err)
	}
	if changed == first {
		t.Fatal("大小变化后指纹应不同")
	}
	if _, err := statFileSig(filepath.Join(t.TempDir(), "missing.toml")); err == nil {
		t.Fatal("不存在的文件应返回 error")
	}
}

// TestShouldSkipTimedReconcile 只有指纹未变且卷都挂齐时才跳过。
func TestShouldSkipTimedReconcile(t *testing.T) {
	prev := fileSig{modTimeNano: 100, size: 10}
	same := prev
	other := fileSig{modTimeNano: 100, size: 11}
	cases := []struct {
		name       string
		loaded     bool
		statOK     bool
		prev, cur  fileSig
		allMounted bool
		want       bool
	}{
		{"未变且挂齐跳过", true, true, prev, same, true, true},
		{"文件变了不跳", true, true, prev, other, true, false},
		{"卷没挂齐不跳", true, true, prev, same, false, false},
		{"没加载过不跳", false, true, prev, same, true, false},
		{"stat 失败不跳", true, false, prev, same, true, false},
	}
	for _, c := range cases {
		if got := shouldSkipTimedReconcile(c.loaded, c.statOK, c.prev, c.cur, c.allMounted); got != c.want {
			t.Errorf("%s: shouldSkip = %v，期望 %v", c.name, got, c.want)
		}
	}
}

// TestVisibilityGate 隐藏期只记脏、显示时消费一次。
func TestVisibilityGate(t *testing.T) {
	var visible, dirty atomic.Bool

	// 可见时放行且不记脏
	visible.Store(true)
	if !gateEmit(&visible, &dirty) || dirty.Load() {
		t.Fatal("可见时应放行 Emit 且不置脏")
	}

	// 隐藏时拦截并置脏
	visible.Store(false)
	if gateEmit(&visible, &dirty) || !dirty.Load() {
		t.Fatal("隐藏时应拦截 Emit 并置脏标记")
	}

	// 显示时消费脏标记：补推一次，之后不再补
	if !gateOnShow(&visible, &dirty) {
		t.Fatal("有积压时显示应要求补推")
	}
	if !visible.Load() || dirty.Load() {
		t.Fatal("显示后应可见且脏标记已清")
	}
	if gateOnShow(&visible, &dirty) {
		t.Fatal("无积压时不应重复补推")
	}
}

// TestTooltipInterval 有活跃传输 1 秒采样，空闲 10 秒采样。
func TestTooltipInterval(t *testing.T) {
	if got := tooltipInterval(true); got != time.Second {
		t.Errorf("活跃时 = %v，期望 1s", got)
	}
	if got := tooltipInterval(false); got != 10*time.Second {
		t.Errorf("空闲时 = %v，期望 10s", got)
	}
}
