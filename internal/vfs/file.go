package vfs

// 文件句柄：读、写、提交、列目录。
//
// 输入：File 接口调用
// 输出：字节流、FileInfo、提交结果
// 预期：写入落临时文件，Close 时整份上传，节点消息自述名字与父消息号

import (
	"context"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"time"

	"mytgfs/internal/dirent"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/queue"
	"mytgfs/internal/telegramstore"
	"mytgfs/internal/upload"
)

// streamBlockMaxBytes 是媒体流（MarkStream）单块读取大小上限（2 MiB）。
// 视频播放与拖动进度条通常只消费较小区间，限制单块上限可减少 seek 无效预拉取；
// 普通顺序下载保持默认块大小（如 8 MiB）。
const streamBlockMaxBytes int64 = 2 << 20

type file struct {
	d     *FileSystem
	name  string
	tmp   *os.File
	write bool
	dir   bool
	perm  os.FileMode
	// node 是读模式下打开的文件或目录节点
	node *index.Node
	// ctx 是打开句柄时的调用方 ctx：读远端数据与回写索引都用它，
	// 请求取消后不该继续在后台写库；为零值时退回进程级 ctx
	ctx context.Context

	off  int64
	buf  []byte
	base int64
	// sum 在写模式下累计内容 sha256，作为断点键与去重依据
	sum hash.Hash
	// stream 表示这次读取来自媒体播放：进度标成 stream 且单块大小受 streamBlockMaxBytes 封顶
	stream bool
	// bypassCache 表示本次顺序下载读命中缓存直接用，未命中不回填 sharedCache，避免冲刷热点块
	bypassCache bool
	// tracked 表示该读句柄已在 d.trRefs 中登记过一次引用
	tracked bool
}

// MarkStream 把本次读取标记为媒体播放。
//
// 输入：无
// 输出：无
// 预期：进度类型标为 stream，且单块读取上限缩减至 streamBlockMaxBytes（不超过默认块大小）
func (f *file) MarkStream() { f.stream = true }

// BypassCache 标记本次读取不回填共享块缓存。
//
// 输入：无
// 输出：无
// 预期：读命中 sharedCache 时直接复用，未命中时直接读远端但不写入 sharedCache，
// 避免大文件顺序下载把预览热点块冲刷出缓存
func (f *file) BypassCache() { f.bypassCache = true }

// blockSize 返回当前句柄的单块读取字节数。
// 仅对需要缓存的媒体流预览（stream && !bypassCache）封顶 2 MiB；
// 顺序下载同时带 BypassCache 时保持完整块大小，避免多倍 RPC 往返。
func (f *file) blockSize() int64 {
	size := f.d.chunk.Load()
	if size <= 0 {
		size = 1 << 20
	}
	if f.stream && !f.bypassCache && size > streamBlockMaxBytes {
		return streamBlockMaxBytes
	}
	return size
}

// transferKind 返回本次读取对应的进度类型。
func (f *file) transferKind() string {
	if f.stream {
		return TransferStream
	}
	return TransferDownload
}

// Abort 丢弃写模式的临时文件，不提交上传。
//
// 输入：无
// 输出：error（删除临时文件失败）
// 预期：只用于写入中途出错的分支；正常结束走 Close。
// 调用后 Close 变成空操作，避免把半份内容传上去。
func (f *file) Abort() error {
	f.untrack()
	if f.write && f.tmp != nil {
		name := f.tmp.Name()
		_ = f.tmp.Close()
		f.tmp = nil
		return os.Remove(name)
	}
	return nil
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
//   - 覆盖写时先删旧本地节点，再给旧消息打删除标记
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
	// 先删旧的本地节点，再写新的：nodes 表对 (parent_id, name) 唯一，
	// 同路径覆盖写若先插新行会撞约束。
	if hadOld && old.ID > 0 && old.ID != part.MessageID {
		if derr := f.d.idx.DeleteNode(ctx, old.ID); derr != nil {
			return derr
		}
	}
	if err := f.d.idx.PutNode(ctx, index.Node{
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
	}); err != nil {
		return err
	}
	// 远端旧消息最后打删除标记：标记失败只留下未标记的旧节点，
	// 重建时同路径按消息号新者胜，本地视图不受影响
	if hadOld && old.ID > 0 && old.ID != part.MessageID {
		f.markGone(ctx, old.ID)
	}
	if err := f.d.idx.DeletePendingDone(ctx, name); err != nil {
		slog.Debug(i18n.T("log.cleanup_acked"), "path", name, "err", err)
	}
	committed = true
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

// Read 按需拉取一块再返回。
func (f *file) Read(p []byte) (int, error) {
	if f.dir || f.node == nil {
		return 0, io.EOF
	}
	if f.off >= f.node.Size {
		f.untrack()
		return 0, io.EOF
	}
	if f.buf == nil || f.off < f.base || f.off >= f.base+int64(len(f.buf)) {
		data, base, err := f.blockAt(f.off)
		if err != nil {
			// 消息在 Telegram 侧被删了：本地这条已经没有意义，删掉并按文件不存在处理
			if telegramstore.IsMessageGone(err) {
				slog.Debug(i18n.T("log.remote_gone"), "path", f.name, "msg", f.node.ID)
				_ = f.d.idx.DeleteNode(f.d.ctx, f.node.ID)
				f.d.readCache().DropNode(f.d.cacheScope, f.node.ID)
				return 0, os.ErrNotExist
			}
			return 0, err
		}
		f.buf, f.base = data, base
	}
	if f.off-f.base >= int64(len(f.buf)) {
		// 短读（远端只给了块的一部分）：按读到文件尾处理，不能让切片越界
		return 0, io.EOF
	}
	n := copy(p, f.buf[f.off-f.base:])
	f.off += int64(n)
	return n, nil
}

// blockAt 取包含 off 的读块，命中共享缓存时不再访问远端。
//
// 输入：off 文件内偏移
// 输出：块数据、块起点偏移、error
// 预期：块按 blockSize 对齐且不超过文件尾；同一节点同一块只下载一次；
// BypassCache 命中缓存时仍直接复用，未命中时不回填共享缓存
func (f *file) blockAt(off int64) ([]byte, int64, error) {
	size := f.blockSize()
	blockIdx := off / size
	base := blockIdx * size
	want := f.node.Size - base
	if want > size {
		want = size
	}
	if want <= 0 {
		return nil, base, io.EOF
	}
	key := blockKey{scope: f.d.cacheScope, id: f.node.ID, offset: base, index: blockIdx, length: int(want)}
	if data, ok := f.d.readCache().Get(key); ok && off < base+int64(len(data)) {
		return data, base, nil
	}
	reqCtx := f.ctx
	if reqCtx == nil {
		reqCtx = f.d.ctx
	}
	if f.bypassCache {
		data, err := f.readRange(reqCtx, base, int(want))
		if err != nil {
			return nil, 0, err
		}
		return data, base, nil
	}
	sfKey := formatBlockSFKey(key)
	ch := f.d.blockSF.DoChan(sfKey, func() (any, error) {
		if data, ok := f.d.readCache().Get(key); ok && off < base+int64(len(data)) {
			return data, nil
		}
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), 60*time.Second)
		defer cancel()
		data, err := f.readRange(sfCtx, base, int(want))
		if err != nil {
			return nil, err
		}
		f.d.readCache().Put(key, data)
		return data, nil
	})
	select {
	case <-reqCtx.Done():
		return nil, 0, reqCtx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, 0, res.Err
		}
		return res.Val.([]byte), base, nil
	}
}

// readRange 读取一块远端数据；file_reference 过期时刷新元数据并重试一次。
func (f *file) readRange(ctx context.Context, ofst int64, length int) ([]byte, error) {
	prog := func(done int64) { f.trackProgress(done) }
	data, err := f.d.store.ReadRange(ctx, partOf(*f.node), ofst, length, prog)
	if err == nil {
		return data, nil
	}
	if !telegramstore.IsFileReferenceError(err) {
		return nil, err
	}
	part, rerr := f.d.store.Refresh(ctx, f.node.ID)
	if rerr != nil {
		return nil, rerr
	}
	updated, perr := f.d.applyRefreshed(ctx, f.node.ID, part)
	if perr != nil {
		return nil, perr
	}
	f.node = updated
	return f.d.store.ReadRange(ctx, partOf(*updated), ofst, length, prog)
}

// applyRefreshed 把刷新到的文档引用写回本地节点，返回最新节点。
//
// 输入：ctx 请求作用域；id 节点消息号；part 远端最新元数据
// 输出：写回后的节点；error
// 预期：只更新 document/access_hash/file_reference/size（以及缺失的缩略图）；
// 名字、父号、路径、时间、摘要以库里现有值为准（可能已被同步循环改过），
// 否则打开句柄时的旧快照会把刚应用的改名覆盖回去
func (d *FileSystem) applyRefreshed(ctx context.Context, id int, part *telegramstore.Part) (*index.Node, error) {
	cur, ok, err := d.idx.NodeByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	cur.DocumentID = part.DocumentID
	cur.AccessHash = part.AccessHash
	cur.FileReference = part.FileReference
	cur.Size = part.Size
	if len(part.Thumb) > 0 && len(cur.Thumb) == 0 {
		cur.Thumb = part.Thumb
	}
	if err := d.idx.PutNode(ctx, cur); err != nil {
		return nil, err
	}
	return &cur, nil
}

// Seek 只支持顺序定位，跳转后重新拉块。
func (f *file) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += f.off
	case io.SeekEnd:
		if f.node == nil {
			return 0, errors.New(i18n.T("err.dav_unknown_size"))
		}
		offset += f.node.Size
	default:
		return 0, errors.New(i18n.T("err.dav_whence"))
	}
	if offset < 0 {
		return 0, errors.New(i18n.T("err.dav_negative_offset"))
	}
	f.off = offset
	f.buf = nil
	return offset, nil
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

// Readdir 列出目录项。
func (f *file) Readdir(count int) ([]fs.FileInfo, error) {
	if !f.dir || f.node == nil {
		return nil, errors.New(i18n.T("err.dav_not_dir"))
	}
	children, err := f.d.idx.Children(f.d.ctx, f.node.ID)
	if err != nil {
		return nil, err
	}
	out := make([]fs.FileInfo, 0, len(children))
	for _, c := range children {
		if c.IsDir {
			out = append(out, info{name: c.Name, dir: true, mod: unixTime(c.Mtime)})
			continue
		}
		out = append(out, info{name: c.Name, size: c.Size, mod: unixTime(c.Mtime)})
	}
	return out, nil
}

// Stat 返回自身信息。
func (f *file) Stat() (fs.FileInfo, error) {
	if f.node == nil {
		return f.tmp.Stat()
	}
	if f.node.IsDir {
		return info{name: path.Base(f.name), dir: true, mod: unixTime(f.node.Mtime)}, nil
	}
	return info{name: path.Base(f.name), size: f.node.Size, mod: unixTime(f.node.Mtime)}, nil
}

// info 是 fs.FileInfo 的最小实现。
type info struct {
	name string
	size int64
	dir  bool
	mod  time.Time
}

func (i info) Name() string { return i.name }
func (i info) Size() int64  { return i.size }
func (i info) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (i info) ModTime() time.Time { return i.mod }
func (i info) IsDir() bool        { return i.dir }
func (i info) Sys() any           { return nil }
