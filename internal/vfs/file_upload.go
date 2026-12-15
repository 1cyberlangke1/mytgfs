package vfs

// 文件句柄写入与上传提交生命周期：写临时文件、落 pending 账本、入队上传、原子提交节点。

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path"

	"mytgfs/internal/dirent"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/queue"
	"mytgfs/internal/telegramstore"
	"mytgfs/internal/upload"
)

func (d *FileSystem) uploadCommitter() uploadCommitter {
	if d.commitNode != nil {
		return d.commitNode
	}
	return d.idx
}

// Write 写临时文件，同时累计内容 sha256。
func (f *file) Write(p []byte) (int, error) {
	if !f.write {
		return 0, errors.New(i18n.T("err.dav_not_write"))
	}
	n, err := f.tmp.Write(p)
	if n > 0 && f.sum != nil {
		_, _ = f.sum.Write(p[:n])
	}
	return n, err
}

// Abort 丢弃写模式的临时文件，不提交上传。
//
// 输入：无
// 输出：error（删除临时文件失败）
// 预期：只用于写入中途出错的分支；正常结束走 Close。
// 调用后 Close 变成空操作，避免把半份内容传上去。
func (f *file) Abort() error {
	f.untrack()
	f.releaseOwnedBuf()
	if f.write && f.tmp != nil {
		name := f.tmp.Name()
		_ = f.tmp.Close()
		f.tmp = nil
		return os.Remove(name)
	}
	return nil
}

// Close 关闭：写模式先把内容落账并入队，执行完才返回。
//
// 输入：无
// 输出：error
// 预期：
//   - 先把临时文件刷盘、写 pending 账本，再关句柄（Windows 下执行体要重新打开）
//   - 入队后等待执行结果；进程被杀或断网时任务仍在库中，下次启动继续
func (f *file) Close() error {
	d := f.d
	f.untrack()
	f.releaseOwnedBuf()
	if !f.write || f.tmp == nil {
		return nil
	}
	tmp := f.tmp
	f.tmp = nil
	sha := ""
	if f.sum != nil {
		sha = hex.EncodeToString(f.sum.Sum(nil))
	}
	st, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return err
	}
	// 空文件传不上去（Telegram 会回 FILE_PARTS_INVALID）：
	// 当场报错并丢弃临时文件，绝不假装成功
	if st.Size() <= 0 {
		name := tmp.Name()
		_ = tmp.Close()
		_ = os.Remove(name)
		return errors.New(i18n.T("err.upload_empty"))
	}
	// 断电前内容必须真的落到磁盘，否则重启拿到的是短文件
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	parent, base, ok, err := d.parentOf(d.ctx, f.name)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if !ok {
		_ = tmp.Close()
		return os.ErrNotExist
	}
	body, err := nodeBody(base, parent.ID, false, sha)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	// 提交前先记一笔：入队/上传阶段崩溃也能按账恢复
	if err := d.idx.PutPending(d.ctx, index.PendingUpload{
		Path: f.name, Temp: tmp.Name(), Size: st.Size(), Mtime: nowUnix(),
	}); err != nil {
		_ = tmp.Close()
		return err
	}
	temp := tmp.Name()
	_ = tmp.Close()
	return d.enqueue(d.ctx, jobUpload, f.name, uploadJob{
		Path: f.name, Temp: temp, Size: st.Size(), Sha: sha,
		Base: base, Body: body, Parent: parent.ID,
	})
}

// commitAt 把一份完整内容上传到频道。
//
// 输入：ctx；tmp 已写完的临时文件；p 定稿的任务参数
// 输出：error
// 预期：上传或登记失败时保留 pending 账本，重启由队列重放
func (f *file) commitAt(ctx context.Context, tmp *os.File, p uploadJob, progress func(done int64)) error {
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	part, _, uerr := upload.Write(ctx, f.d.idx, f.d.store, upload.Request{
		Path:       p.Path,
		Reader:     tmp,
		Size:       p.Size,
		SHA:        p.Sha,
		Caption:    p.Body,
		ThumbPath:  p.Thumb,
		OnProgress: progress,
	})
	if uerr != nil {
		return uerr
	}
	if part == nil {
		return errors.New(i18n.T("err.upload_no_result"))
	}
	return f.record(ctx, p.Path, p.Parent, p.Base, p.Sha, part)
}

// record 把上传结果登记到本地节点表，并清理被覆盖的旧消息。
//
// 输入：ctx；submitted 提交时的路径（只用于清 pending 账本）；
//
//	parent/base 发送消息时定稿的父消息号与名字；sha 内容摘要；part 已上传成功的消息
//
// 输出：error
// 预期：
//   - 用任务里定稿的父号与名字登记，不按路径现查：上传排队期间父目录改名/移动
//     不会让远端消息与本地记录挂到不同目录
//   - 目标目录已经不存在：给刚发的消息打删除标记并明确失败，
//     绝不静默留下不可见的孤儿节点
//   - 通过 CommitUploadedNode 在单事务内原子完成删旧节点、写新节点与清 pending_done
func (f *file) record(ctx context.Context, submitted string, parent int, base, sha string, part *telegramstore.Part) error {
	if base == "" {
		base = path.Base(submitted)
	}
	dir := "/"
	if parent != 0 {
		pn, ok, err := f.d.idx.NodeByID(ctx, parent)
		if err != nil {
			return err
		}
		if !ok || !pn.IsDir {
			// 目标目录在排队期间被删：这条消息已经无家可归，打标记后报错
			f.markGone(ctx, part.MessageID)
			_ = f.d.idx.DeletePending(ctx, submitted)
			_ = f.d.idx.DeletePendingDone(ctx, submitted)
			return queue.Permanent(errTargetGone{Path: submitted})
		}
		dir = pn.Path
	}
	name := joinPath(dir, base)
	if err := f.d.idx.PutPendingDone(ctx, index.PendingDone{
		Path:          name,
		MessageID:     part.MessageID,
		DocumentID:    part.DocumentID,
		AccessHash:    part.AccessHash,
		FileReference: part.FileReference,
		Size:          part.Size,
		Sha256:        sha,
		Mtime:         nowUnix(),
	}); err != nil {
		return err
	}
	old, hadOld, gerr := f.d.idx.NodeByPath(ctx, name)
	if gerr != nil {
		return gerr
	}
	// 失败路径要把刚写的 pending_done 撤掉：它指向的节点还没进 nodes 表，
	// 留着会让下一次同 sha 上传走「只补登记」分支，登记到旧消息上
	committed := false
	defer func() {
		if committed {
			return
		}
		if derr := f.d.idx.DeletePendingDone(context.WithoutCancel(ctx), name); derr != nil {
			slog.Debug(i18n.T("log.cleanup_acked"), "path", name, "err", derr)
		}
	}()
	oldID := 0
	if hadOld && old.ID > 0 && old.ID != part.MessageID {
		oldID = old.ID
	}
	node := index.Node{
		ID:            part.MessageID,
		ParentID:      parent,
		Name:          base,
		Path:          name,
		DocumentID:    part.DocumentID,
		AccessHash:    part.AccessHash,
		FileReference: part.FileReference,
		Size:          part.Size,
		Mtime:         nowUnix(),
		Sha256:        sha,
		Thumb:         part.Thumb,
	}
	if err := f.d.uploadCommitter().CommitUploadedNode(ctx, oldID, node, name); err != nil {
		return err
	}
	committed = true
	// 远端旧消息最后打删除标记：标记失败只留下未标记的旧节点，
	// 重建时同路径按消息号新者胜，本地视图不受影响
	if oldID > 0 {
		f.markGone(ctx, oldID)
	}
	f.d.notify()
	return nil
}

// markGone 给一条远端消息打删除标记；失败只记调试日志。
//
// 输入：ctx；id 消息号
// 输出：无
// 预期：用于覆盖写清旧消息、以及上传目标目录已删时回收无主消息
func (f *file) markGone(ctx context.Context, id int) {
	if id <= 0 {
		return
	}
	tb, err := dirent.EncodeTombstone()
	if err != nil {
		return
	}
	if derr := f.d.store.EditNode(ctx, id, tb); derr != nil {
		slog.Debug(i18n.T("log.delete_old_msg"), "msg", id, "err", derr)
	}
}
