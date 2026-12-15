package vfs

// 上传登记与临时文件账本的回归测试：
// 目标是「远端正文字段」与「本地节点」永远指向同一个目录，
// 任何一步失败都必须明确报错，不能静默丢文件。

import (
	"context"
	"errors"
	"os"
	"testing"

	"mytgfs/internal/dirent"
	"mytgfs/internal/index"
	"mytgfs/internal/queue"
	"mytgfs/internal/telegramstore"
)

// 父目录在上传排队期间改名：登记用消息里定稿的父号，不能按旧路径重查。
func TestRecordUsesJobParentAfterParentRename(t *testing.T) {
	fsys, st, done := newTestFS(t)
	defer done()
	ctx := t.Context()

	parent := mkdir(t, fsys, "/a")
	if err := fsys.Rename(ctx, "/a", "/b"); err != nil {
		t.Fatalf("改名父目录: %v", err)
	}
	// 消息正文里的父号是改名前定稿的，登记也必须用同一个
	part := &telegramstore.Part{MessageID: 900, DocumentID: 1, AccessHash: 2, Size: 3}
	f := &file{d: fsys, name: "/a/x.bin"}
	if err := f.record(ctx, "/a/x.bin", parent, "x.bin", "deadbeef", part); err != nil {
		t.Fatalf("record: %v", err)
	}

	n, ok, err := fsys.idx.NodeByID(ctx, 900)
	if err != nil || !ok {
		t.Fatalf("节点未登记: ok=%v err=%v", ok, err)
	}
	if n.ParentID != parent {
		t.Fatalf("父号 = %d, 期望 %d（必须与消息正文一致）", n.ParentID, parent)
	}
	if n.Name != "x.bin" || n.Path != "/b/x.bin" {
		t.Fatalf("节点 = %+v, 期望 /b/x.bin", n)
	}
	if _, exists, _ := fsys.idx.NodeByPath(ctx, "/a/x.bin"); exists {
		t.Fatal("不该按旧路径另建一个节点")
	}
	if len(st.uploadKeys) != 0 {
		t.Fatal("record 不该再触发上传")
	}
}

// 目标目录在排队期间被删：消息已发出但没有归属，必须打标记并明确失败。
func TestRecordRejectsMissingTargetAndMarksMessage(t *testing.T) {
	fsys, st, done := newTestFS(t)
	defer done()
	ctx := t.Context()

	parent := mkdir(t, fsys, "/a")
	if err := fsys.RemoveAll(ctx, "/a"); err != nil {
		t.Fatalf("删目录: %v", err)
	}
	part := &telegramstore.Part{MessageID: 901, Size: 1}
	f := &file{d: fsys, name: "/a/x.bin"}
	err := f.record(ctx, "/a/x.bin", parent, "x.bin", "sha", part)
	if err == nil {
		t.Fatal("目标目录已删时必须报错，不能静默成功")
	}
	if queue.Retryable(err) {
		t.Fatalf("确定性失败不该重试: %v", err)
	}
	if _, ok, _ := fsys.idx.NodeByID(ctx, 901); ok {
		t.Fatal("不能留下父节点不存在的本地孤儿")
	}
	node, ok := dirent.Parse(st.edits[901])
	if !ok || !node.Tombstone {
		t.Fatalf("无主消息应打删除标记, 实际正文 = %q", st.edits[901])
	}
}

// 空文件不能假装上传成功。
func TestEmptyUploadRejected(t *testing.T) {
	fsys, st, done := newTestFS(t)
	defer done()
	ctx := t.Context()

	f, err := fsys.OpenFile(ctx, "/empty.bin", os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开: %v", err)
	}
	cerr := f.Close()
	if cerr == nil {
		t.Fatal("0 字节上传应报错")
	}
	if len(st.uploadKeys) != 0 {
		t.Fatal("空文件不该发消息")
	}
	if _, ok, _ := fsys.idx.NodeByPath(ctx, "/empty.bin"); ok {
		t.Fatal("空文件不该登记节点")
	}
	if pending, _ := fsys.idx.ListPending(ctx); len(pending) != 0 {
		t.Fatalf("空文件不该留 pending 账本: %+v", pending)
	}
}

// 临时文件与记账尺寸不符：清账并明确失败，不静默丢文件。
func TestUploadNowRejectsTruncatedTemp(t *testing.T) {
	fsys, st, done := newTestFS(t)
	defer done()
	ctx := t.Context()

	tmp, err := os.CreateTemp(t.TempDir(), "up-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fsys.idx.PutPending(ctx, index.PendingUpload{
		Path: "/x.bin", Temp: tmp.Name(), Size: 10,
	}); err != nil {
		t.Fatal(err)
	}

	err = fsys.uploadNow(ctx, uploadJob{
		Path: "/x.bin", Temp: tmp.Name(), Size: 10, Sha: "s", Base: "x.bin", Parent: 0,
	}, nil)
	if err == nil {
		t.Fatal("尺寸不符应报错")
	}
	if queue.Retryable(err) {
		t.Fatalf("尺寸不符重放也不会好，不该重试: %v", err)
	}
	if pending, _ := fsys.idx.ListPending(ctx); len(pending) != 0 {
		t.Fatalf("账本应清掉: %+v", pending)
	}
	if _, serr := os.Stat(tmp.Name()); !errors.Is(serr, os.ErrNotExist) {
		t.Fatal("坏临时文件应删除")
	}
	if len(st.uploadKeys) != 0 {
		t.Fatal("不该上传")
	}
}

type spyUploadCommitter struct {
	next   *index.Index
	err    error
	calls  int
	oldIDs []int
	nodes  []index.Node
	paths  []string
}

func (s *spyUploadCommitter) CommitUploadedNode(ctx context.Context, oldID int, n index.Node, pendingDonePath string) error {
	s.calls++
	s.oldIDs = append(s.oldIDs, oldID)
	s.nodes = append(s.nodes, n)
	s.paths = append(s.paths, pendingDonePath)
	if s.err != nil {
		return s.err
	}
	return s.next.CommitUploadedNode(ctx, oldID, n, pendingDonePath)
}

// TestRecordUsesCommitUploadedNode verifies that upload finalization commits
// old-node deletion, new-node insert, and pending_done cleanup atomically via
// CommitUploadedNode instead of separate WAL transactions.
func TestRecordUsesCommitUploadedNode(t *testing.T) {
	fsys, st, done := newTestFS(t)
	defer done()
	ctx := t.Context()

	spy := &spyUploadCommitter{next: fsys.idx}
	fsys.commitNode = spy

	// 1. Fresh upload: oldID == 0, node inserted, pending_done cleared.
	f := &file{d: fsys, name: "/doc.bin"}
	p1 := &telegramstore.Part{MessageID: 501, DocumentID: 11, AccessHash: 22, Size: 100}
	if err := f.record(ctx, "/doc.bin", 0, "doc.bin", "sha1", p1); err != nil {
		t.Fatalf("first record: %v", err)
	}
	if spy.calls != 1 {
		t.Fatalf("CommitUploadedNode calls = %d, want 1", spy.calls)
	}
	if spy.oldIDs[0] != 0 || spy.nodes[0].ID != 501 || spy.paths[0] != "/doc.bin" {
		t.Fatalf("first CommitUploadedNode args = (oldID=%d, id=%d, path=%q)", spy.oldIDs[0], spy.nodes[0].ID, spy.paths[0])
	}
	if _, ok, err := fsys.idx.GetPendingDone(ctx, "/doc.bin"); err != nil || ok {
		t.Fatalf("pending_done should be cleared after first commit: ok=%v err=%v", ok, err)
	}

	// 2. Overwrite upload: oldID == 501, old node replaced, old remote message tombstoned.
	p2 := &telegramstore.Part{MessageID: 502, DocumentID: 12, AccessHash: 23, Size: 200}
	if err := f.record(ctx, "/doc.bin", 0, "doc.bin", "sha2", p2); err != nil {
		t.Fatalf("overwrite record: %v", err)
	}
	if spy.calls != 2 {
		t.Fatalf("CommitUploadedNode calls = %d, want 2", spy.calls)
	}
	if spy.oldIDs[1] != 501 || spy.nodes[1].ID != 502 || spy.paths[1] != "/doc.bin" {
		t.Fatalf("second CommitUploadedNode args = (oldID=%d, id=%d, path=%q)", spy.oldIDs[1], spy.nodes[1].ID, spy.paths[1])
	}
	if _, ok, _ := fsys.idx.NodeByID(ctx, 501); ok {
		t.Fatal("old node 501 should be deleted after overwrite")
	}
	got, ok, err := fsys.idx.NodeByPath(ctx, "/doc.bin")
	if err != nil || !ok || got.ID != 502 {
		t.Fatalf("new node = (%+v, ok=%v, err=%v), want ID 502", got, ok, err)
	}
	if _, ok, err := fsys.idx.GetPendingDone(ctx, "/doc.bin"); err != nil || ok {
		t.Fatalf("pending_done should be cleared after overwrite: ok=%v err=%v", ok, err)
	}
	if node, ok := dirent.Parse(st.edits[501]); !ok || !node.Tombstone {
		t.Fatalf("old message 501 should be tombstoned, got %q", st.edits[501])
	}

	// 3. Atomic rollback on CommitUploadedNode error: old node intact, no tombstone, pending_done cleaned up.
	spy.err = errors.New("tx failed")
	p3 := &telegramstore.Part{MessageID: 503, DocumentID: 13, AccessHash: 24, Size: 300}
	if err := f.record(ctx, "/doc.bin", 0, "doc.bin", "sha3", p3); err == nil {
		t.Fatal("expected error when CommitUploadedNode fails")
	}
	if spy.calls != 3 {
		t.Fatalf("CommitUploadedNode calls = %d, want 3", spy.calls)
	}
	if got, ok, _ := fsys.idx.NodeByPath(ctx, "/doc.bin"); !ok || got.ID != 502 {
		t.Fatalf("existing node 502 should remain intact after failed commit, got (%+v, ok=%v)", got, ok)
	}
	if _, ok, err := fsys.idx.GetPendingDone(ctx, "/doc.bin"); err != nil || ok {
		t.Fatalf("pending_done should be rolled back by defer: ok=%v err=%v", ok, err)
	}
	if _, edited := st.edits[502]; edited {
		t.Fatalf("existing message 502 must not be tombstoned on failed commit")
	}
}
