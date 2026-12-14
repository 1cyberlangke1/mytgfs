package web

// 后台下载协程执行器：分块读写、断点续传、原子落盘与本地缩略图补全。

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"mytgfs/internal/fm"
)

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
	delete(d.tasks, t.ID)
	d.order = slices.DeleteFunc(d.order, func(x string) bool { return x == t.ID })
	startBackfill := !d.closed && d.base.Err() == nil
	if startBackfill {
		d.backfillWG.Add(1)
	}
	d.mu.Unlock()
	d.notify()
	if startBackfill {
		// 文件已原子落盘并通知完成：后台异步补全缺失缩略图，不阻塞任务摘除与面板刷新
		go func() {
			defer d.backfillWG.Done()
			d.backfillThumb(vol, p, entry, target)
		}()
	}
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
