package web

// 下载目录：把卷内文件复制到本地磁盘，并列出已下载文件。
//
// 复制在后台任务里进行：请求立刻返回任务，进度通过推送通道节流上报，
// 支持暂停（保留已落盘字节）、继续（从断点续写）与取消。
// 中断只留下临时文件，不会把半份内容当成成品。
//
// 本文件是核心状态与持久化；HTTP 路由与接口处理在 downloads_api.go。

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/push"
)

var (
	// errDownloadUnavailable 表示没有可用的卷后端，下载功能整体不可用。
	errDownloadUnavailable = errors.New(i18n.T("err.downloads_unavailable"))
	// errDownloadVolume 表示请求里的卷名不在配置中。
	errDownloadVolume = errors.New(i18n.T("err.downloads_no_volume"))
	// errDownloadPath 表示卷内路径越界或不是绝对路径。
	errDownloadPath = errors.New(i18n.T("err.downloads_bad_path"))
	// errDownloadName 表示已下载文件名不合法（含路径分隔符或空名）。
	errDownloadName = errors.New(i18n.T("err.downloads_bad_name"))
	// errDownloadTask 表示任务不存在或状态不允许该操作。
	errDownloadTask = errors.New(i18n.T("err.downloads_task"))
)

// 下载任务状态。
const (
	downloadRunning = "running"
	downloadPaused  = "paused"
	downloadFailed  = "failed"
)

// downloadChunk 是单次读写大小：越大系统调用越少，越小进度越细。
const downloadChunk = 256 << 10

// downloadTask 是一次进行中的下载。
type downloadTask struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Vol  string `json:"vol"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	Done int64  `json:"done"`
	// State 取 running/paused/failed；完成的任务直接从列表移除，
	// 由 downloads 文件列表接管展示。
	State string `json:"state"`
	Err   string `json:"error,omitempty"`

	cancel context.CancelFunc
	dir    string
	tmp    string
	// stop 在旧协程真正退出后关闭：继续时先等它走完，避免两个协程同时写同一个临时文件
	stop  chan struct{}
	entry fm.Entry
}

// clone 返回可安全返回给 HTTP 层的副本。
func (t *downloadTask) clone() downloadTask {
	return downloadTask{
		ID: t.ID, Name: t.Name, Vol: t.Vol, Path: t.Path,
		Size: t.Size, Done: t.Done, State: t.State, Err: t.Err,
	}
}

// downloadStore 管理下载目录与后台下载任务。
//
// open 按卷名取文件后端；dirFn 每次操作现取目录（空串表示功能不可用），
// 配置里改 downloads.dir 后无需重启
type downloadStore struct {
	dirFn           func() string
	open            func(volume string) (fm.Files, bool)
	events          push.Events
	thumbs          *thumbCache
	backfillEnabled func() bool
	base            context.Context
	cancel          context.CancelFunc
	// mu 同时保护目录命名与任务表，避免同一瞬间两次下载抢同一个文件名
	mu    sync.Mutex
	tasks map[string]*downloadTask
	order []string
}

// newDownloadStore 创建下载目录管理器。
//
// 输入：dirFn 每次操作现取下载目录；open 卷名到文件后端的解析函数；events 进度推送通道（可为 nil）
// 输出：*downloadStore
// 预期：只保存参数，不创建目录；首次写入或打开时才建目录。
// base 可取消：进程/面板关闭时由 Close 停掉所有在跑的复制协程
func newDownloadStore(dirFn func() string, open func(string) (fm.Files, bool), events push.Events) *downloadStore {
	base, cancel := context.WithCancel(context.Background())
	return &downloadStore{
		dirFn: dirFn, open: open, events: events,
		base:   base,
		cancel: cancel,
		tasks:  make(map[string]*downloadTask),
	}
}

// Close 停止所有在跑的下载协程。
//
// 输入：无
// 输出：无
// 预期：面板/进程关闭时调用；之后 Start 返回任务不可用
func (d *downloadStore) Close() {
	if d == nil || d.cancel == nil {
		return
	}
	d.cancel()
	if d.dirFn != nil {
		if dir := d.dirFn(); dir != "" {
			d.sweepTemp(dir, true)
		}
	}
}

// Dir 返回下载目录的绝对路径。
//
// 输入：无
// 输出：绝对路径；目录为空时返回空串
// 预期：仅用于界面展示与打开目录，不负责建目录
func (d *downloadStore) Dir() string {
	if d == nil || d.dirFn == nil {
		return ""
	}
	dir := d.dirFn()
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// notify 推一次「状态变了」。
//
// 输入：无
// 输出：无
// 预期：通道由 Hub 节流到 400ms，逐块调用也不会打爆前端
func (d *downloadStore) notify() {
	if d.events == nil {
		return
	}
	d.events.Publish(push.TopicStatus)
}

// notifyProgress 推一次「只有字节数在涨」。
//
// 输入：无
// 输出：无
// 预期：每读写一块调用一次；前端只刷新任务条，不重新拉文件树
func (d *downloadStore) notifyProgress() {
	if d.events == nil {
		return
	}
	d.events.Publish(push.TopicProgress)
}

// Start 建一个后台下载任务，立即返回。
//
// 输入：vol 卷名；p 卷内绝对路径
// 输出：任务快照
// 预期：
//   - 只做参数校验与临时文件创建，不复制内容
//   - 同名文件在完成时才决定最终名，重名加 " (n)" 后缀
func (d *downloadStore) Start(vol, p string) (downloadTask, error) {
	if d == nil || d.dirFn == nil || d.open == nil {
		return downloadTask{}, errDownloadUnavailable
	}
	if d.base != nil && d.base.Err() != nil {
		return downloadTask{}, errDownloadUnavailable
	}
	dir := d.dirFn()
	if dir == "" {
		return downloadTask{}, errDownloadUnavailable
	}
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
		return downloadTask{}, errDownloadPath
	}
	m, ok := d.open(vol)
	if !ok {
		return downloadTask{}, errDownloadVolume
	}
	// 用 Info 而不是 Open+Stat：下载前只想知道大小与类型，
	// 额外开一次远端文件等于白跑一轮 RPC
	info, err := m.Info(context.Background(), p)
	if err != nil {
		return downloadTask{}, err
	}
	if info.Dir {
		return downloadTask{}, errDownloadPath
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return downloadTask{}, err
	}
	d.sweepTemp(dir, false)
	tmp, err := os.CreateTemp(dir, ".mytgfs-dl-*")
	if err != nil {
		return downloadTask{}, err
	}
	tmpName := tmp.Name()
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return downloadTask{}, err
	}

	t := &downloadTask{
		ID:    newToken(8),
		Name:  safeDownloadName(path.Base(p)),
		Vol:   vol,
		Path:  p,
		Size:  info.Size,
		State: downloadRunning,
		dir:   dir,
		tmp:   tmpName,
		entry: info,
	}
	d.mu.Lock()
	d.tasks[t.ID] = t
	d.order = append(d.order, t.ID)
	d.mu.Unlock()

	snap := t.clone()
	d.launch(t)
	d.notify()
	return snap, nil
}

// launch 启动复制协程并登记退出信号。
//
// 输入：任务
// 输出：无
// 预期：任务已被取消/不在表里时不重启；协程退出时关闭 stop，
// Resume 据此确认旧协程已经停手
func (d *downloadStore) launch(t *downloadTask) {
	stop := make(chan struct{})
	d.mu.Lock()
	if _, alive := d.tasks[t.ID]; !alive || t.State != downloadRunning {
		d.mu.Unlock()
		close(stop)
		return
	}
	t.stop = stop
	d.mu.Unlock()
	go func() {
		defer close(stop)
		d.run(t)
	}()
}

// Pause 暂停一个正在跑的任务。
//
// 输入：id 任务 ID
// 输出：error；任务不存在或已暂停时返回 errDownloadTask
// 预期：已写入磁盘的字节保留，继续时从断点开始读
func (d *downloadStore) Pause(id string) error {
	d.mu.Lock()
	t, ok := d.tasks[id]
	if !ok || t.State != downloadRunning {
		d.mu.Unlock()
		return errDownloadTask
	}
	t.State = downloadPaused
	cancel := t.cancel
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.notify()
	return nil
}

// Resume 继续一个暂停的任务。
//
// 输入：id 任务 ID
// 输出：error；任务不存在或不在暂停态时返回 errDownloadTask
// 预期：重新打开源文件并 Seek 到已下载字节，不重传已完成部分
func (d *downloadStore) Resume(id string) error {
	d.mu.Lock()
	t, ok := d.tasks[id]
	if !ok || t.State != downloadPaused {
		d.mu.Unlock()
		return errDownloadTask
	}
	t.State = downloadRunning
	prev := t.stop
	d.mu.Unlock()

	// 等旧协程真正退出再续写：cancel 只是请求，读写可能还在进行
	go func() {
		if prev != nil {
			<-prev
		}
		d.launch(t)
	}()
	d.notify()
	return nil
}

// Cancel 取消任务并删除临时文件。
//
// 输入：id 任务 ID
// 输出：error；任务不存在时返回 errDownloadTask
// 预期：立即返回，不等正在跑的读操作；临时文件由复制协程退出后删除，
// 否则 Windows 上正在写的文件删不掉，留下半份残片。
// 若复制协程还没启动（stop 已关闭），就地删除。
func (d *downloadStore) Cancel(id string) error {
	d.mu.Lock()
	t, ok := d.tasks[id]
	if !ok {
		d.mu.Unlock()
		return errDownloadTask
	}
	delete(d.tasks, id)
	d.order = slices.DeleteFunc(d.order, func(x string) bool { return x == id })
	cancel := t.cancel
	stop := t.stop
	tmp := t.tmp
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if tmp == "" {
		d.notify()
		return nil
	}
	if stop == nil {
		_ = os.Remove(tmp)
	} else {
		select {
		case <-stop:
			_ = os.Remove(tmp)
		default:
			// 复制协程还在跑：等它退出后再删，期间 Cancel 不阻塞调用方
			go func() {
				<-stop
				_ = os.Remove(tmp)
			}()
		}
	}
	d.notify()
	return nil
}

// Tasks 返回当前任务快照，按开始顺序。
//
// 输入：无
// 输出：任务副本；没有任务时返回空切片
// 预期：读取方拿不到 cancel/tmp 等内部字段
func (d *downloadStore) Tasks() []downloadTask {
	if d == nil {
		return []downloadTask{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]downloadTask, 0, len(d.order))
	for _, id := range d.order {
		if t, ok := d.tasks[id]; ok {
			out = append(out, t.clone())
		}
	}
	return out
}

// run 执行复制：分块读写、逐块上报进度、完成时原子改名。
//
// 输入：任务
// 输出：无
// 预期：
//   - 暂停/取消导致的读错误按当前状态处理，不记成失败
//   - 成功后才把临时文件改名成最终文件
func (d *downloadStore) run(t *downloadTask) {
	ctx, cancel := context.WithCancel(d.base)
	d.mu.Lock()
	t.cancel = cancel
	offset := t.Done
	// 登记 cancel 之前可能已经被暂停/取消：拿到锁后确认一次，别抢跑
	running := t.State == downloadRunning
	_, alive := d.tasks[t.ID]
	d.mu.Unlock()
	defer cancel()
	// 任务被取消后退出：临时文件不留在下载目录里
	defer func() {
		d.mu.Lock()
		_, still := d.tasks[t.ID]
		d.mu.Unlock()
		if !still || d.base.Err() != nil {
			_ = os.Remove(t.tmp)
		}
	}()
	if !running || !alive {
		return
	}

	fail := func(err error) {
		d.mu.Lock()
		// 暂停/取消已经把状态改掉，这里不覆盖
		if t.State == downloadRunning {
			t.State = downloadFailed
			t.Err = err.Error()
		}
		d.mu.Unlock()
		d.notify()
	}

	m, ok := d.open(t.Vol)
	if !ok {
		fail(errDownloadVolume)
		return
	}
	src, err := m.Open(ctx, t.Path)
	if err != nil {
		fail(err)
		return
	}
	defer src.Close()
	if s, ok := src.(interface{ MarkStream() }); ok {
		s.MarkStream()
	}
	// 顺序大文件下载跳过读块缓存，避免冲刷 32MiB 媒体预览缓存
	if b, ok := src.(interface{ BypassCache() }); ok {
		b.BypassCache()
	}
	if offset > 0 {
		if _, err := src.Seek(offset, io.SeekStart); err != nil {
			fail(err)
			return
		}
	}
	f, err := os.OpenFile(t.tmp, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		fail(err)
		return
	}
	// 续传必须把写指针也移到断点，否则会从头覆盖已下载的内容
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			fail(err)
			return
		}
	}
	bp := getCopyBuf()
	defer putCopyBuf(bp)
	buf := (*bp)[:downloadChunk]
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				fail(werr)
				return
			}
			d.mu.Lock()
			t.Done += int64(n)
			d.mu.Unlock()
			d.notifyProgress()
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Close()
			d.mu.Lock()
			paused := t.State != downloadRunning
			d.mu.Unlock()
			if paused || ctx.Err() != nil {
				return
			}
			fail(rerr)
			return
		}
	}
	if err := f.Close(); err != nil {
		fail(err)
		return
	}
	d.finalize(t)
}

// finalize 把临时文件改名成最终文件并移除任务。
//
// 输入：已复制完成的任务
// 输出：无
// 预期：改名失败按失败处理并保留临时文件，便于排查
func (d *downloadStore) finalize(t *downloadTask) {
	d.mu.Lock()
	if _, alive := d.tasks[t.ID]; !alive {
		// 复制期间被取消：任务已从表里摘除，临时文件由 run 的收尾删掉
		d.mu.Unlock()
		return
	}
	dir := cmp.Or(t.dir, d.dirFn())
	target, err := d.uniquePath(dir, t.Name)
	if err != nil {
		t.State = downloadFailed
		t.Err = err.Error()
		d.mu.Unlock()
		d.notify()
		return
	}
	if err := os.Rename(t.tmp, target); err != nil {
		t.State = downloadFailed
		t.Err = err.Error()
		d.mu.Unlock()
		d.notify()
		return
	}
	vol, p, entry := t.Vol, t.Path, t.entry
	d.mu.Unlock()
	// 文件已原子落盘：按配置从本地成品补全缺失缩略图，不重新拉远端也不持任务锁解码
	d.backfillThumb(vol, p, entry, target)
	d.mu.Lock()
	delete(d.tasks, t.ID)
	d.order = slices.DeleteFunc(d.order, func(x string) bool { return x == t.ID })
	d.mu.Unlock()
	d.notify()
}

// backfillThumb 在图片下载落盘后按配置自动补全缺失的本地缩略图缓存。
//
// 输入：vol 卷名；p 卷内路径；e 文件元信息；localPath 最终落盘路径
// 输出：无
// 预期：配置关闭、非支持图片或缓存已存在时直接跳过；仅读本地文件生成 320px JPEG，绝不回源拉原图
func (d *downloadStore) backfillThumb(vol, p string, e fm.Entry, localPath string) {
	if d.thumbs == nil {
		return
	}
	if d.backfillEnabled != nil && !d.backfillEnabled() {
		return
	}
	if !thumbExts[strings.ToLower(path.Ext(p))] {
		return
	}
	key := thumbKey(vol, p, e)
	if d.thumbs.load(vol, p, key) != nil {
		return
	}
	data := d.thumbs.generateLocal(localPath, thumbMaxSide)
	if len(data) == 0 {
		return
	}
	d.thumbs.save(vol, p, key, data)
}
