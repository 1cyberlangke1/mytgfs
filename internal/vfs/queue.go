package vfs

// 把会改动频道的操作变成可重放的任务。
//
// 输入：vfs 的写接口（Mkdir/Rename/RemoveAll/文件提交）
// 输出：持久化到本地库的任务，执行完才返回
// 预期：
//   - 任务体只描述「做什么」，进程重启后能按同样的参数重跑
//   - 执行函数自己做幂等判断：已经改好的直接算成功，不重复发消息
//   - 网络断、429、5xx 由队列重试，调用方取消只影响本次等待

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"mytgfs/internal/dirent"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/queue"
	"mytgfs/internal/telegramstore"
)

// 任务类型（与 queue.Kind* 对应，单独写常量避免拼错）。
const (
	jobMkdir  = queue.KindMkdir
	jobRename = queue.KindRename
	jobRemove = queue.KindRemove
	jobUpload = queue.KindUpload
	jobCopy   = queue.KindCopy
)

// mkdirJob 建目录所需的最小参数。
type mkdirJob struct {
	Parent int    `json:"parent"`
	Name   string `json:"name"`
}

// renameJob 改名/移动所需参数：节点号、新父号、新名字。
type renameJob struct {
	ID     int    `json:"id"`
	Parent int    `json:"parent"`
	Name   string `json:"name"`
}

// removeJob 删除子树所需的根节点号。
type removeJob struct {
	ID int `json:"id"`
}

// uploadJob 提交一份已落盘的内容。
//
// Parent/Base/Body 在上传时定稿：即使父目录之后改名，重放也能写对。
type uploadJob struct {
	Path   string `json:"path"`
	Temp   string `json:"temp"`
	Size   int64  `json:"size"`
	Sha    string `json:"sha"`
	Base   string `json:"base"`
	Body   string `json:"body"`
	Parent int    `json:"parent"`
	// Thumb 是本地小图路径（可选）：作为文档缩略图随消息发出
	Thumb string `json:"thumb,omitempty"`
}

// errTargetGone 表示上传期间目标目录被删掉。
//
// 输入：Path 提交时的目标路径
// 输出：可直接展示的错误文案
// 预期：消息已发出但没有归属，打删除标记后明确失败，不重试也不静默丢弃
type errTargetGone struct{ Path string }

func (e errTargetGone) Error() string { return i18n.T("err.upload_target_gone", e.Path) }

// AttachQueue 为卷创建持久化队列并启动工作协程。
//
// 输入：ctx 生命周期（进程退出时取消）
// 输出：已启动的队列
// 预期：同一卷只调用一次；队列与索引共用一个 SQLite 库，崩溃后自动重排
func (d *FileSystem) AttachQueue(ctx context.Context) (*queue.Queue, error) {
	// 任务入队/开始/结束都推一次状态，面板的操作队列才能实时走完队列→执行→完成
	q, err := queue.Open(d.idx.DB(), 0, d.notify)
	if err != nil {
		return nil, err
	}
	// 字节进度单独一条通道：上传每落一个分片都要报，不该触发整份状态推送
	q.SetProgressNotifier(d.notifyProgress)
	q.SetHandler(d.handleJob)
	d.q = q
	q.Start(ctx)
	return q, nil
}

// Close 停止队列工作协程，并归还本卷在共享读块缓存中的块内存。
//
// 输入：无
// 输出：无
// 预期：必须在关闭索引之前调用，否则在跑任务会踩到已关闭的连接；
// 共享缓存按 cacheScope 整卷丢弃，其他卷的块不受影响，可重复调用
func (d *FileSystem) Close() {
	if d.q != nil {
		d.q.Close()
	}
	d.readCache().DropScope(d.cacheScope)
}

// handleJob 按 Kind 分发任务。
//
// 输入：ctx；job 任务
// 输出：执行错误；nil 表示完成
// 预期：未知类型直接失败，不静默丢弃
func (d *FileSystem) handleJob(ctx context.Context, job queue.Job) error {
	switch job.Kind {
	case jobMkdir:
		var p mkdirJob
		if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
			return err
		}
		return d.mkdirNow(ctx, p.Parent, p.Name)
	case jobRename:
		var p renameJob
		if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
			return err
		}
		return d.renameNow(ctx, p.ID, p.Parent, p.Name)
	case jobRemove:
		var p removeJob
		if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
			return err
		}
		return d.removeNow(ctx, p.ID)
	case jobUpload:
		var p uploadJob
		if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
			return err
		}
		// 队列进度给面板，回调进度给命令行等单次调用方；两者互不影响
		qprog := d.reporter(job.ID, p.Size)
		return d.uploadNow(ctx, p, func(done int64) {
			if qprog != nil {
				qprog(done)
			}
			d.reportUpload(p.Path, done, p.Size)
		})
	case jobCopy:
		var p copyJob
		if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
			return err
		}
		return d.copyNow(ctx, p)
	default:
		return fmt.Errorf("%s: %s: %w", i18n.T("err.queue_unknown_kind"), job.Volume, errors.New(job.Kind))
	}
}

// mustJSON 把任务参数编码成字符串；结构体编码不会失败。
func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// enqueueAsync 落库后立即返回任务 id，不等待执行。
//
// 输入：ctx；kind 类型；name 展示名；payload 参数结构
// 输出：任务 id（无队列时为 0）；error
// 预期：
//   - 调用方只关心「任务已持久化」，不关心这次执行是否成功
//   - 没有队列时只能同步跑一遍，保持 CLI/测试的单次调用语义
func (d *FileSystem) enqueueAsync(ctx context.Context, kind, name string, payload any) (int64, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	if d.q == nil {
		if err := d.handleJob(ctx, queue.Job{
			Volume: d.volume, Kind: kind, Name: name, Payload: string(raw),
		}); err != nil {
			return 0, err
		}
		return 0, nil
	}
	return d.q.EnqueueOnce(ctx, queue.Job{
		Volume: d.volume, Kind: kind, Name: name, Payload: string(raw),
	})
}

// enqueue 落库并等待任务结束。
//
// 输入：ctx；kind 类型；name 展示名；payload 参数结构
// 输出：error
// 预期：队列未挂时直接执行同一份逻辑（测试与 CLI 单跑）
func (d *FileSystem) enqueue(ctx context.Context, kind, name string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if d.q == nil {
		return d.handleJob(ctx, queue.Job{
			Volume: d.volume, Kind: kind, Name: name, Payload: string(raw),
		})
	}
	id, err := d.q.EnqueueOnce(ctx, queue.Job{
		Volume: d.volume, Kind: kind, Name: name, Payload: string(raw),
	})
	if err != nil {
		return err
	}
	return d.q.Wait(ctx, id)
}

// ---- 幂等执行体 ----

// mkdirNow 发目录消息并登记；同名已存在视为已完成。
func (d *FileSystem) mkdirNow(ctx context.Context, parent int, name string) error {
	cur, exists, err := d.idx.Child(ctx, parent, name)
	if err != nil {
		return err
	}
	if exists {
		if cur.IsDir {
			return nil
		}
		return os.ErrExist
	}
	id, err := d.sendNode(ctx, name, parent, true, "")
	if err != nil {
		return err
	}
	if err := d.idx.PutNode(ctx, index.Node{
		ID: id, ParentID: parent, Name: name, IsDir: true, Mtime: nowUnix(),
	}); err != nil {
		return d.reconcileNode(ctx, id)
	}
	d.notify()
	return nil
}

// renameNow 编辑一条消息完成改名/移动；已经改好的直接成功。
func (d *FileSystem) renameNow(ctx context.Context, id, parent int, name string) error {
	src, ok, err := d.idx.NodeByID(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return d.reconcileNode(ctx, id)
	}
	if src.ParentID == parent && src.Name == name {
		return nil
	}
	body, err := nodeBody(name, parent, src.IsDir, src.Sha256)
	if err != nil {
		return err
	}
	if err := d.store.EditNode(ctx, id, body); err != nil {
		return err
	}
	if _, _, err := d.idx.MoveNode(ctx, id, parent, name); err != nil {
		return d.reconcileNode(ctx, id)
	}
	d.notify()
	return nil
}

// removeNow 删除子树：给节点消息打删除标记，本地整棵移除。
//
// 输入：ctx；id 被删节点消息号
// 输出：error
// 预期：
//   - O(1) 次远端编辑：只标记节点自己，子节点消息不动，
//     子树由「父已删除」语义一并视为删除
//   - 重复执行时再打一次标记无害（幂等）
//   - 远端消息已不存在：直接清本地
func (d *FileSystem) removeNow(ctx context.Context, id int) error {
	if _, ok, err := d.idx.NodeByID(ctx, id); err != nil {
		return err
	} else if !ok {
		return nil
	}
	body, err := dirent.EncodeTombstone()
	if err != nil {
		return err
	}
	if err := d.store.EditNode(ctx, id, body); err != nil && !telegramstore.IsMessageGone(err) {
		return err
	}
	if _, err := d.idx.DeleteSubtree(ctx, id); err != nil {
		return d.reconcileNode(ctx, id)
	}
	d.notify()
	return nil
}

// reporter 把上传字节进度转给队列，供面板显示真实百分比。
//
// 输入：jobID 队列任务 id；size 文件总字节
// 输出：回调；队列未接入时返回 nil
// 预期：回调只写内存映射并推事件，不会产生 Telegram 请求
func (d *FileSystem) reporter(jobID, size int64) func(done int64) {
	if d.q == nil || jobID == 0 {
		return nil
	}
	return func(done int64) { d.q.Report(jobID, done, size) }
}

// uploadNow 提交临时文件；临时文件已不存在则清账收尾。
func (d *FileSystem) uploadNow(ctx context.Context, p uploadJob, progress func(done int64)) error {
	tmp, err := os.Open(p.Temp)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if p.Thumb != "" {
				_ = os.Remove(p.Thumb)
			}
			_ = d.idx.DeletePending(ctx, p.Path)
			return nil
		}
		return err
	}
	st, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if st.Size() != p.Size || p.Size <= 0 || st.Size() <= 0 {
		// 临时文件被截断/清空：重放也不会变好。清账后明确失败，
		// 不能静默把用户刚传的文件吞掉
		_ = tmp.Close()
		if p.Thumb != "" {
			_ = os.Remove(p.Thumb)
		}
		_ = d.idx.DeletePending(ctx, p.Path)
		_ = os.Remove(p.Temp)
		return queue.Permanent(errors.New(i18n.T("err.upload_incomplete")))
	}
	// 上次已经上传成功但没写成节点：只补登记，不重传
	helper := &file{d: d, name: p.Path}
	done, ok, derr := d.idx.GetPendingDone(ctx, p.Path)
	if derr != nil {
		// 查库失败不等于「没有记录」：直接重传会重复占用频道空间，
		// 交给队列重试，让错误暴露出来
		_ = tmp.Close()
		return derr
	}
	if ok && done.Sha256 == p.Sha {
		err = helper.record(ctx, p.Path, p.Parent, p.Base, p.Sha, &telegramstore.Part{
			MessageID:     done.MessageID,
			DocumentID:    done.DocumentID,
			AccessHash:    done.AccessHash,
			FileReference: done.FileReference,
			Size:          done.Size,
		})
		if err != nil {
			_ = tmp.Close()
			return err
		}
		_ = tmp.Close()
		_ = d.idx.DeletePending(ctx, p.Path)
		if p.Thumb != "" {
			_ = os.Remove(p.Thumb)
		}
		_ = os.Remove(p.Temp)
		return nil
	}
	cerr := helper.commitAt(ctx, tmp, p, progress)
	_ = tmp.Close()
	if cerr != nil {
		if queue.IsCancelled(ctx) {
			// 仅在明确为用户取消时清掉临时文件、缩略图和账本；
			// 进程停机取消时保留它们，以便下次重启重排继续。
			bg := context.WithoutCancel(ctx)
			_ = d.idx.DeletePending(bg, p.Path)
			_ = os.Remove(p.Temp)
			if p.Thumb != "" {
				_ = os.Remove(p.Thumb)
			}
		}
		return cerr
	}
	_ = d.idx.DeletePending(ctx, p.Path)
	if p.Thumb != "" {
		// 缩略图已经随消息发出去，本地这份只在本次上传里用一次
		_ = os.Remove(p.Thumb)
	}
	return os.Remove(p.Temp)
}
