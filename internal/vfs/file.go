package vfs

// 文件句柄：读、写、提交、列目录。
//
// 输入：File 接口调用
// 输出：字节流、FileInfo、提交结果
// 预期：写入落临时文件，Close 时整份上传，节点消息自述名字与父消息号

import (
	"context"
	"errors"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"sync"
	"time"

	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/telegramstore"
)

// streamBlockMaxBytes 是媒体流（MarkStream）单块读取大小上限（2 MiB）。
// 视频播放与拖动进度条通常只消费较小区间，限制单块上限可减少 seek 无效预拉取；
// 普通顺序下载保持默认块大小（如 8 MiB）。
const streamBlockMaxBytes int64 = 2 << 20

// maxPooledBlockBytes 限制 BypassCache 读缓冲池的单块上限（16 MiB），避免异常大块常驻内存。
const maxPooledBlockBytes = 16 << 20

// rangeIntoStore 是 Store 的可选零分配读取扩展：把远端区间直接写入调用方复用缓冲区。
type rangeIntoStore interface {
	ReadRangeInto(ctx context.Context, p *telegramstore.Part, offset int64, dst []byte, progress func(done int64)) (int, error)
}

var bypassBufPool sync.Pool

func acquireBypassBuf(n int) *[]byte {
	if v := bypassBufPool.Get(); v != nil {
		bp := v.(*[]byte)
		if cap(*bp) >= n {
			*bp = (*bp)[:n]
			return bp
		}
		if cap(*bp) <= maxPooledBlockBytes {
			bypassBufPool.Put(bp)
		}
	}
	b := make([]byte, n)
	return &b
}

func releaseBypassBuf(bp *[]byte) {
	if bp == nil {
		return
	}
	if cap(*bp) > 0 && cap(*bp) <= maxPooledBlockBytes {
		*bp = (*bp)[:0]
		bypassBufPool.Put(bp)
	}
}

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
	// ownedBuf 是 BypassCache 未命中时独占复用的读块缓冲；
	// 绝不放入 sharedCache，仅由当前单句柄顺序复用并在 Close/Abort 时归还池中。
	ownedBuf *[]byte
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

// releaseOwnedBuf 归还 BypassCache 独占读块缓冲。
func (f *file) releaseOwnedBuf() {
	if f.ownedBuf != nil {
		f.buf = nil
		releaseBypassBuf(f.ownedBuf)
		f.ownedBuf = nil
	}
}

// borrowOwnedBuf 为 BypassCache 未命中分配或复用独占读块缓冲。
func (f *file) borrowOwnedBuf(n int) []byte {
	if f.ownedBuf != nil && cap(*f.ownedBuf) >= n {
		*f.ownedBuf = (*f.ownedBuf)[:n]
		return *f.ownedBuf
	}
	f.releaseOwnedBuf()
	f.ownedBuf = acquireBypassBuf(n)
	return *f.ownedBuf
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
		if rs, ok := f.d.store.(rangeIntoStore); ok {
			f.buf = nil
			dst := f.borrowOwnedBuf(int(want))
			n, err := f.readRangeInto(reqCtx, rs, base, dst)
			if err != nil {
				return nil, 0, err
			}
			return dst[:n], base, nil
		}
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

// readRangeInto 把一块远端数据直接写入 dst；file_reference 过期时刷新元数据并重试一次。
func (f *file) readRangeInto(ctx context.Context, rs rangeIntoStore, ofst int64, dst []byte) (int, error) {
	prog := func(done int64) { f.trackProgress(done) }
	n, err := rs.ReadRangeInto(ctx, partOf(*f.node), ofst, dst, prog)
	if err == nil {
		return n, nil
	}
	if !telegramstore.IsFileReferenceError(err) {
		return 0, err
	}
	part, rerr := f.d.store.Refresh(ctx, f.node.ID)
	if rerr != nil {
		return 0, rerr
	}
	updated, perr := f.d.applyRefreshed(ctx, f.node.ID, part)
	if perr != nil {
		return 0, perr
	}
	f.node = updated
	return rs.ReadRangeInto(ctx, partOf(*updated), ofst, dst, prog)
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
