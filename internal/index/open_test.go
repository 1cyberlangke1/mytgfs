package index

// Open 与 DSN 单测：PRAGMA 参数、文件库基本读写、关闭时 WAL 收缩。

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDSNForPragmas 桌面与安卓的 dsnFor 都应带齐新增 PRAGMA，安卓须以 file: 开头。
//
// 输入：固定路径字符串
// 输出：无断言失败即通过
// 预期：包含 journal_mode、busy_timeout、synchronous、cache_size、wal_autocheckpoint
func TestDSNForPragmas(t *testing.T) {
	dsn := dsnFor("/data/index.db")
	for _, want := range []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=busy_timeout(5000)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=cache_size(-2000)",
		"_pragma=wal_autocheckpoint(500)",
		"_txlock=immediate",
	} {
		if !strings.Contains(dsn, want) {
			t.Fatalf("dsnFor 缺少 %q: %s", want, dsn)
		}
	}
	if runtime.GOOS == "android" && !strings.HasPrefix(dsn, "file:") {
		t.Fatalf("安卓 dsnFor 必须以 file: 开头: %s", dsn)
	}
}

// TestOpenFileRoundTripAndClose 文件库基本读写、池上限、PRAGMA 生效，关闭后 WAL 已回收。
//
// 输入：临时目录下的索引文件路径
// 输出：无断言失败即通过
// 预期：写入后可读回，重开仍可见；关闭后 -wal 不存在或大小为 0
func TestOpenFileRoundTripAndClose(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")

	idx, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := idx.DB().Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("文件库 MaxOpenConnections=%d, want 4", got)
	}

	var mode string
	if err := idx.DB().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode=%q, want wal", mode)
	}
	var syncMode int
	if err := idx.DB().QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatalf("PRAGMA synchronous: %v", err)
	}
	if syncMode != 1 { // NORMAL
		t.Fatalf("synchronous=%d, want 1(NORMAL)", syncMode)
	}
	var cacheSize int
	if err := idx.DB().QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		t.Fatalf("PRAGMA cache_size: %v", err)
	}
	if cacheSize != -2000 {
		t.Fatalf("cache_size=%d, want -2000", cacheSize)
	}
	var checkpoint int
	if err := idx.DB().QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&checkpoint); err != nil {
		t.Fatalf("PRAGMA wal_autocheckpoint: %v", err)
	}
	if checkpoint != 500 {
		t.Fatalf("wal_autocheckpoint=%d, want 500", checkpoint)
	}

	if err := idx.PutMeta(ctx, MetaKeyChannelPts, 42); err != nil {
		t.Fatalf("PutMeta: %v", err)
	}
	if err := idx.PutNode(ctx, Node{ID: 1, Name: "a.txt", Size: 3, Sha256: "abc"}); err != nil {
		t.Fatalf("PutNode: %v", err)
	}
	if v, ok, err := idx.GetMeta(ctx, MetaKeyChannelPts); err != nil || !ok || v != 42 {
		t.Fatalf("GetMeta=(%d,%v,%v)", v, ok, err)
	}

	if err := idx.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() != 0 {
		t.Fatalf("-wal 关闭后未回收: size=%d", info.Size())
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatalf("stat -wal: %v", err)
	}

	// 重开同一文件，数据应仍在，证明检查点后的关闭不丢数据。
	idx2, err := Open(path)
	if err != nil {
		t.Fatalf("重开 Open: %v", err)
	}
	defer func() { _ = idx2.Close() }()
	if v, ok, err := idx2.GetMeta(ctx, MetaKeyChannelPts); err != nil || !ok || v != 42 {
		t.Fatalf("重开 GetMeta=(%d,%v,%v)", v, ok, err)
	}
	if _, ok, err := idx2.NodeByPath(ctx, "/a.txt"); err != nil || !ok {
		t.Fatalf("重开 NodeByPath ok=%v err=%v", ok, err)
	}
}
