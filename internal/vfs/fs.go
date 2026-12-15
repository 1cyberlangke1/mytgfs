package vfs

// 卷内虚拟文件系统：把频道内容暴露成文件系统语义。
//
// 远端每条消息自述名字与父消息号，改名/移动只编辑这一条消息，
// 删除只给节点自己那条消息打删除标记；本地索引里的 path 只是派生缓存。

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"mytgfs/internal/dirent"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/push"
	"mytgfs/internal/queue"
	"mytgfs/internal/telegramstore"
)

// Store 是本层需要的存储能力。
type Store interface {
	ReadRange(ctx context.Context, p *telegramstore.Part, offset int64, length int, progress func(done int64)) ([]byte, error)
	// UploadResumable 按内容 key 断点续传，中断后能跳过已上传分片
	UploadResumable(ctx context.Context, r io.ReaderAt, size int64, key, name, mime, caption string, opts ...telegramstore.UploadOption) (*telegramstore.Part, error)
	// Refresh 按消息 ID 重新拉取 document 元数据（file_reference 过期时用）
	Refresh(ctx context.Context, messageID int) (*telegramstore.Part, error)
	// Copy 引用已有 document 发一条新消息，不重传字节（写时去重用）
	Copy(ctx context.Context, src *telegramstore.Part, name, mime, caption string) (*telegramstore.Part, error)
	// CopyFrom 引用另一个卷的 document 发一条新消息（跨卷复制用）
	CopyFrom(ctx context.Context, ref telegramstore.RefreshSource, src *telegramstore.Part, name, mime, caption string) (*telegramstore.Part, *telegramstore.Part, error)

	// 节点消息读写
	SendNode(ctx context.Context, body string) (int, error)
	EditNode(ctx context.Context, id int, body string) error
	ReadNode(ctx context.Context, id int) (string, error)
}

// uploadCommitter 抽象上传落库时的原子提交（删旧节点 + 写新节点 + 清 pending_done）。
type uploadCommitter interface {
	CommitUploadedNode(ctx context.Context, oldID int, n index.Node, pendingDonePath string) error
}

// FileSystem 是卷内的文件系统实现。
type FileSystem struct {
	ctx        context.Context
	idx        *index.Index
	commitNode uploadCommitter
	store      Store
	// chunk 运行期可调：设置页改完读块大小不用重新挂卷
	chunk  atomic.Int64
	volume string
	// q 非空时所有改动频道的操作走持久化队列
	q *queue.Queue
	// tmpDir 是上传临时文件目录；空表示系统临时目录
	tmpDir string
	// tmpOnce 保证每个进程只扫一次旧临时文件
	tmpOnce sync.Once
	// tr 记录正在下载的文件进度；键是卷内路径，trRefs 记录并发读句柄引用计数
	trMu   sync.Mutex
	tr     map[string]*Transfer
	trRefs map[string]int
	// blockSF 对同块并发读去重，缓存未命中时同一块只向 Telegram 拉取一次
	blockSF singleflight.Group
	// events 是写操作完成后通知前端的通道；构造时必填，忘接就编译不过
	events push.Events
	// upProg 是命令行等单次调用方的上传进度回调；面板走队列推送
	upProg atomic.Pointer[UploadProgressFunc]
	// copySource 解析跨卷复制的源卷；未接入时跨卷复制任务直接失败
	copySource CopySource
	// cache 是跨句柄共享的读块缓存：每个 /api/file 窗口都会新开句柄，
	// 若块缓存只挂在句柄上，同一段数据会被反复从 Telegram 重下；
	// 默认全进程共享一份，单测可直接替换为独立缓存
	cache *blockCache
	// cacheScope 是本实例在共享缓存中的作用域号，构造时原子递增唯一分配，
	// 不同卷相同消息号靠它隔离；Close 时按它整卷归还块内存
	cacheScope uint64
}

// fileSystemScopeSeq 为每个 FileSystem 实例分配唯一缓存作用域号。
var fileSystemScopeSeq atomic.Uint64

// readCache 返回本实例使用的读块缓存。
//
// 输入：无
// 输出：*blockCache
// 预期：显式注入过的缓存优先，否则用全进程共享份（结构体字面量构造时兜底）
func (d *FileSystem) readCache() *blockCache {
	if d.cache != nil {
		return d.cache
	}
	return sharedBlockCache()
}

// notify 推送一次「卷内容变了」。
//
// 输入：无
// 输出：无
// 预期：由所有会改动频道的路径调用；没有推送通道时（命令行单跑）直接返回
func (d *FileSystem) notify() {
	if d.events == nil {
		return
	}
	d.events.Publish(push.TopicStatus)
}

// notifyProgress 推送一次「进度在动，文件树没变」。
//
// 输入：无
// 输出：无
// 预期：只由读写进度路径调用；前端收到后只刷新任务条与状态，
//
//	不重新拉文件树，否则大文件传输期间整棵树会被反复重拉
func (d *FileSystem) notifyProgress() {
	if d.events == nil {
		return
	}
	d.events.Publish(push.TopicProgress)
}

// New 创建卷内文件系统。
//
// 输入：ctx；idx 索引；store 存储；chunk 读块大小；events 状态推送通道（必填）
// 输出：*FileSystem
// 预期：所有路径都相对于卷根 "/"；events 为 nil 表示当前进程没有面板可通知
func New(ctx context.Context, idx *index.Index, store Store, chunk int64, events push.Events) *FileSystem {
	d := &FileSystem{ctx: ctx, idx: idx, store: store, events: events, cache: sharedBlockCache(), cacheScope: fileSystemScopeSeq.Add(1)}
	d.SetChunk(chunk)
	return d
}

// SetChunk 运行期调整读块大小。
//
// 输入：size 字节数；<=0 时回到 1MB
// 输出：无
// 预期：只影响之后的读请求，已经在读的块按原大小读完；
//
//	设置页改 read_chunk_mb 后不需要重新挂卷
func (d *FileSystem) SetChunk(size int64) {
	if size <= 0 {
		size = 1 << 20
	}
	d.chunk.Store(size)
}

// SetQueue 挂上串行队列（测试可注入内存实现）。
func (d *FileSystem) SetQueue(q *queue.Queue) { d.q = q }

// SetVolume 设置卷名；任务落库时用来区分频道。
func (d *FileSystem) SetVolume(name string) { d.volume = name }

// SetTempDir 指定上传临时文件目录。
// SetTempDir 设置上传临时目录，并在启动时清扫一次上次进程的残留。
//
// 输入：dir 临时目录（空则系统临时目录）
// 输出：无
// 预期：
//   - 清扫放在设置目录时做：进程启动后即使没有任何上传，异常中断留下的
//     临时文件也会被清掉（早先只挂在首次 newTemp 里）
func (d *FileSystem) SetTempDir(dir string) {
	d.tmpDir = dir
	dir = cmp.Or(dir, os.TempDir())
	d.tmpOnce.Do(func() {
		n, err := SweepTemp(dir, tempMaxAge)
		if err != nil {
			slog.Warn(i18n.T("log.tmp_sweep_failed"), "dir", dir, "err", err)
			return
		}
		if n > 0 {
			slog.Info(i18n.T("log.tmp_sweep"), "count", n, "dir", dir)
		}
	})
}

// Queue 返回挂上的队列，未设置时为 nil。
func (d *FileSystem) Queue() *queue.Queue { return d.q }

// Index 返回本地索引，供命令行在写入后回读统计。
func (d *FileSystem) Index() *index.Index { return d.idx }

// nodeAt 按路径取节点。
//
// 输入：ctx；p 卷内路径
// 输出：节点、是否存在、error
// 预期：路径 "/" 是虚拟卷根，不对应任何消息；其余按派生路径查本地索引
func (d *FileSystem) nodeAt(ctx context.Context, p string) (index.Node, bool, error) {
	if clean(p) == "/" {
		return index.Node{IsDir: true, Path: "/"}, true, nil
	}
	return d.idx.NodeByPath(ctx, p)
}

// parentOf 取父目录节点与最后一段名字。
//
// 输入：p 卷内路径（不能是根）
// 输出：父节点（根节点 ParentID/ID 为 0）、名字；父目录不存在时 ok=false
func (d *FileSystem) parentOf(ctx context.Context, p string) (index.Node, string, bool, error) {
	p = clean(p)
	if p == "/" {
		return index.Node{}, "", false, nil
	}
	dir, base := path.Split(p)
	parent, ok, err := d.nodeAt(ctx, dir)
	if err != nil || !ok || !parent.IsDir {
		return index.Node{}, "", false, err
	}
	return parent, base, true, nil
}

// nodeBody 生成节点消息正文；目录无摘要。
//
// 输入：name 名字；parent 父消息号；isDir 是否目录；sha 文件内容摘要
// 输出：JSON 正文；名字超长时返回本地化的 err.name_too_long
func nodeBody(name string, parent int, isDir bool, sha string) (string, error) {
	body, err := dirent.Encode(dirent.Node{Name: name, Parent: parent, Dir: isDir, Sha: sha})
	if errors.Is(err, dirent.ErrNameTooLong) {
		return "", fmt.Errorf("%s", i18n.T("err.name_too_long", dirent.MaxNameBytes))
	}
	return body, err
}

// sendNode 发一条节点消息，把消息号作为节点 id 返回。
func (d *FileSystem) sendNode(ctx context.Context, name string, parent int, isDir bool, sha string) (int, error) {
	body, err := nodeBody(name, parent, isDir, sha)
	if err != nil {
		return 0, err
	}
	return d.store.SendNode(ctx, body)
}

// reconcileNode 以远端节点正文为准纠正本地单条记录。
//
// 输入：ctx；id 节点消息号
// 输出：error
// 预期：
//   - 远端改名/移动已经成功、本地更新失败时，按 id 重读正文并对齐
//   - 正文不是合法节点或消息已删：删掉本地节点，避免视图残留
//   - 不删任何远端消息，纯对账，可重复调用
func (d *FileSystem) reconcileNode(ctx context.Context, id int) error {
	body, err := d.store.ReadNode(ctx, id)
	if err != nil {
		// 远端都读不到：本地这条没有权威依据，删掉
		return d.idx.DeleteNode(ctx, id)
	}
	node, ok := dirent.Parse(body)
	if !ok {
		return d.idx.DeleteNode(ctx, id)
	}
	if node.Tombstone {
		// 远端已是删除标记：本地连同子树一起清掉，绝不能按空名节点入库
		_, err := d.idx.DeleteSubtree(ctx, id)
		return err
	}
	pid := node.Parent
	if pid != 0 {
		if _, exists, _ := d.idx.NodeByID(ctx, pid); !exists {
			pid = 0
		}
	}
	cur, known, err := d.idx.NodeByID(ctx, id)
	if err != nil {
		return err
	}
	if !known {
		return d.idx.PutNode(ctx, index.Node{
			ID: id, ParentID: pid, Name: node.Name, IsDir: node.Dir,
			Sha256: node.Sha,
		})
	}
	if cur.ParentID != pid || cur.Name != node.Name {
		if _, _, merr := d.idx.MoveNode(ctx, id, pid, node.Name); merr != nil {
			return merr
		}
	}
	return nil
}

// Mkdir 创建目录：发一条目录节点消息，再登记本地索引。
//
// 输入：name 卷内路径
// 输出：error
// 预期：父目录不存在返回 os.ErrNotExist，同名已存在返回 os.ErrExist
func (d *FileSystem) Mkdir(ctx context.Context, name string, _ os.FileMode) error {
	name = clean(name)
	if name == "/" {
		return os.ErrExist
	}
	parent, base, ok, err := d.parentOf(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return os.ErrNotExist
	}
	if _, exists, err := d.idx.Child(ctx, parent.ID, base); err != nil {
		return err
	} else if exists {
		return os.ErrExist
	}
	return d.enqueue(ctx, jobMkdir, name, mkdirJob{Parent: parent.ID, Name: base})
}

// Search 在索引里递归搜索文件名。
func (d *FileSystem) Search(ctx context.Context, dir, query string, limit int) ([]index.SearchHit, error) {
	return d.idx.Search(ctx, dir, query, limit)
}

// OpenFile 打开文件或目录。
func (d *FileSystem) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (File, error) {
	name = clean(name)
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE) != 0 {
		tmp, err := d.newTemp()
		if err != nil {
			return nil, err
		}
		return &file{d: d, ctx: ctx, name: name, tmp: tmp, write: true, perm: perm, sum: sha256.New()}, nil
	}
	n, ok, err := d.nodeAt(ctx, name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	if n.IsDir {
		return &file{d: d, ctx: ctx, name: name, node: &n, dir: true}, nil
	}
	return &file{d: d, ctx: ctx, name: name, node: &n}, nil
}

// RemoveAll 删除文件或目录。
//
// 输入：name 卷内路径
// 输出：error
// 预期：批量删掉子树消息与本地记录；根目录不可删
func (d *FileSystem) RemoveAll(ctx context.Context, name string) error {
	name = clean(name)
	if name == "/" {
		return errors.New(i18n.T("err.dav_root_delete"))
	}
	n, ok, err := d.nodeAt(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return os.ErrNotExist
	}
	return d.enqueue(ctx, jobRemove, name, removeJob{ID: n.ID})
}

// Rename 改名或移动：只编辑节点自己那条消息。
//
// 输入：oldName 旧路径；newName 新路径
// 输出：error
// 预期：
//   - O(1) 次远端编辑：与子树大小无关
//   - 目录不能移进自己的子树（本地 parent 链判定）
func (d *FileSystem) Rename(ctx context.Context, oldName, newName string) error {
	oldName, newName = clean(oldName), clean(newName)
	if oldName == newName {
		return nil
	}
	if oldName == "/" {
		return errors.New(i18n.T("err.dav_root_rename"))
	}
	src, ok, err := d.nodeAt(ctx, oldName)
	if err != nil {
		return err
	}
	if !ok {
		return os.ErrNotExist
	}
	newParent, newBase, ok, err := d.parentOf(ctx, newName)
	if err != nil {
		return err
	}
	if !ok {
		return os.ErrNotExist
	}
	if src.IsDir {
		inside, derr := d.idx.IsDescendant(ctx, src.ID, newParent.ID)
		if derr != nil {
			return derr
		}
		if inside {
			return errors.New(i18n.T("err.dav_dir_into_self"))
		}
	}
	if existing, exists, err := d.idx.Child(ctx, newParent.ID, newBase); err != nil {
		return err
	} else if exists && existing.ID != src.ID {
		return os.ErrExist
	}
	return d.enqueue(ctx, jobRename, newName, renameJob{ID: src.ID, Parent: newParent.ID, Name: newBase})
}

// Stat 返回文件或目录信息。
func (d *FileSystem) Stat(ctx context.Context, name string) (fs.FileInfo, error) {
	n, ok, err := d.nodeAt(ctx, name)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	if n.IsDir {
		return info{name: path.Base(name), dir: true, mod: unixTime(n.Mtime)}, nil
	}
	return info{name: path.Base(name), size: n.Size, mod: unixTime(n.Mtime)}, nil
}

// joinPath 拼父路径与名字。
func joinPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return parent + "/" + name
}

// clean 规范化路径。
func clean(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

// partOf 把节点记录转成下载所需元数据。
func partOf(n index.Node) *telegramstore.Part {
	return &telegramstore.Part{
		MessageID:     n.ID,
		DocumentID:    n.DocumentID,
		AccessHash:    n.AccessHash,
		FileReference: n.FileReference,
		Size:          n.Size,
	}
}
