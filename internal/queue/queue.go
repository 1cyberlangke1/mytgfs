package queue

// 持久化任务队列：所有会改动 Telegram 的操作都先落库，再串行执行。
//
// 为什么落库：断电、杀进程、断网都可能在「请求已发出、结果没记下」的瞬间发生。
// 内存队列一崩就丢，用户看到的是文件没了、目录莫名其妙回退。
// 这里把任务写进本地 SQLite（与索引同一个库），进程重启后 queued/running 的
// 任务会重新排上，瞬时错误（断网、429、5xx）按退避一直重试。
//
// 并发模型：同一个卷严格串行（Telegram 单频道约 1 条消息/秒），不同卷互不阻塞。

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"mytgfs/internal/i18n"
)

// 任务类型。值会写进数据库，改名需要迁移。
const (
	KindUpload = "upload"
	KindMkdir  = "mkdir"
	KindRename = "rename"
	KindRemove = "remove"
	KindCopy   = "copy"
)

// 任务状态。
//
// 输入：无
// 输出：持久化与接口里出现的状态字符串
// 预期：面板按这些字符串渲染，改动会同时影响两边
const (
	StateQueued    = "queued"
	StateRunning   = "running"
	StateDone      = "done"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
)

const (
	stateQueued    = StateQueued
	stateRunning   = StateRunning
	stateDone      = StateDone
	stateFailed    = StateFailed
	stateCancelled = StateCancelled
)

// 运行参数。
const (
	// keepFinished 是持久化保留的已结束任务条数：超出就按 id 删最旧的，
	// 避免 jobs 表随使用时间无限增长。
	keepFinished = 20
	// maxPending 是排队中 + 执行中的任务上限：防止一次批量操作把表撑爆。
	maxPending     = 2000
	defaultWorkers = 4
	maxBackoff     = time.Minute
	// progressGap 是执行中进度推送的最小间隔。
	progressGap  = 200 * time.Millisecond
	maxFloodWait = 15 * time.Minute
	// uploadLane 是同一卷内允许同时推进的上传任务数。
	//
	// 每个上传任务内部本来就有 upload_parallel 路分片；再叠 3 个任务，
	// 是为了让「每个文件固定的几次往返」重叠起来，频道消息速率仍由 Store 的
	// 1 msg/s 限流兜住，不随这里放大。
	uploadLane = 3
)

// minBackoff 是重试退避的起始间隔；测试可临时调小以加速。
var minBackoff = time.Second

// Job 是一条待执行任务。
type Job struct {
	ID      int64
	Volume  string
	Kind    string
	Name    string
	Payload string
	Attempt int
}

// Item 是任务快照，供面板与托盘读取。
type Item struct {
	ID      int64  `json:"id"`
	Volume  string `json:"volume"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Attempt int    `json:"attempt"`
	Err     string `json:"error,omitempty"`
	// Done 是已推进的字节数，Size 是总字节数；未知时为 0。
	// 只有执行中的任务会上报，面板据此显示真实进度而不是 0/100
	Done int64 `json:"done,omitempty"`
	Size int64 `json:"size,omitempty"`
}

// ErrQueueFull 表示排队任务已达上限。
type errQueueFull struct{}

func (errQueueFull) Error() string { return i18n.T("err.queue_full") }

var ErrQueueFull error = errQueueFull{}

// ErrJobNotFound 表示任务记录不存在（已被清理或从未存在）。
var ErrJobNotFound error = errors.New(i18n.T("err.queue_job_missing"))

// ErrJobFinished 表示任务已经结束（成功/失败/已取消），无需再取消。
var ErrJobFinished error = errors.New(i18n.T("err.queue_job_finished"))

// ErrJobCancelled 表示任务被用户主动取消（区别于进程停机导致的上下文取消）。
var ErrJobCancelled error = errors.New("queue: job cancelled")

// IsCancelled 判断任务上下文是否因用户主动取消而终止。
// 进程停机导致的父上下文取消返回 false，调用方可据此保留断点与临时文件。
func IsCancelled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	return errors.Is(context.Cause(ctx), ErrJobCancelled)
}

// Handler 执行一条任务；必须能从 Job 的字段完全重建操作，不能依赖闭包。
type Handler func(ctx context.Context, j Job) error

// Queue 是持久化串行队列。
type Queue struct {
	db      *sql.DB
	workers int

	mu      sync.RWMutex
	handler Handler
	// onChange 可选：任务入队、开始、结束时各回调一次，供上层推送状态
	onChange func()
	// onProgress 可选：执行中的字节进度回调，单独一条通道，
	// 避免每个分片都触发一次完整状态推送
	onProgress func()

	// wakes 是每个 worker 一个的唤醒通道：Open 时按 workers 固定长度创建，
	// 之后只读不增删，signal 广播不会与 worker 生命周期竞态
	wakes []chan struct{}
	// waitMu/waiters 保护任务完成通知：finish 关闭对应通道，Wait 不再轮询
	waitMu  sync.Mutex
	waiters map[int64][]chan struct{}
	// cancelMu 保护下面两张表：执行中任务的取消函数，以及「已请求取消但还没登记」的标记
	cancelMu  sync.Mutex
	cancels   map[int64]context.CancelFunc
	cancelReq map[int64]struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	stopOnce  sync.Once

	// progMu/progress 记录执行中任务的字节进度：键是任务 id。
	// 只放内存、不落库：重启后任务重排，进度从 0 重新上报即可
	progMu   sync.Mutex
	progress map[int64]progress
	// progAt 是上一次推送进度的时间：一个 150MB 文件有近 300 个分片，
	// 逐片推送会把面板刷成每秒几十次重绘，统一在这里节流
	progAt time.Time
}

// progress 是一条任务的字节进度。
type progress struct {
	done int64
	size int64
}

// schema 是任务表；state+id 建索引因为取队首是热路径。
const schema = `
CREATE TABLE IF NOT EXISTS jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	volume TEXT NOT NULL,
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	payload TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	attempt INTEGER NOT NULL DEFAULT 0,
	err TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jobs_state ON jobs(state, id);
CREATE INDEX IF NOT EXISTS idx_jobs_state_volume_kind ON jobs(state, volume, kind);
CREATE INDEX IF NOT EXISTS idx_jobs_kind_state ON jobs(kind, state, id);
CREATE INDEX IF NOT EXISTS idx_jobs_dedup ON jobs(volume, kind, name, state, id);
`

// Open 准备任务表，并把上次进程残留的 running 任务退回排队。
//
// 输入：db 本地索引库；workers 并发槽数（<=0 用默认 4）；
// onChange 任务入队/开始/结束时的通知回调（必填，接前端推送）
// 输出：*Queue，尚未启动
// 预期：Open 只做建表与崩溃恢复，调用方必须再调 Start 才会执行任务
func Open(db *sql.DB, workers int, onChange func()) (*Queue, error) {
	if db == nil {
		return nil, errors.New("queue: nil db")
	}
	if workers <= 0 {
		workers = defaultWorkers
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	// 上次进程在执行中被杀：没有结果可判断，统一重排，交给任务自身做幂等
	if _, err := db.Exec(
		`UPDATE jobs SET state = ?, err = '', updated_at = ? WHERE state = ?`,
		stateQueued, nowUnix(), stateRunning); err != nil {
		return nil, err
	}
	// 每个 worker 一个容量 1 的唤醒通道：make([]chan, n) 得到的是 nil 通道，
	// 必须逐个 make，否则 signal 的非阻塞发送全部落空，空闲 worker 睡死
	wakes := make([]chan struct{}, workers)
	for i := range wakes {
		wakes[i] = make(chan struct{}, 1)
	}
	return &Queue{
		db:        db,
		workers:   workers,
		wakes:     wakes,
		waiters:   make(map[int64][]chan struct{}),
		progress:  make(map[int64]progress),
		cancels:   make(map[int64]context.CancelFunc),
		cancelReq: make(map[int64]struct{}),
		onChange:  onChange,
	}, nil
}

// SetHandler 注册任务执行器。
//
// 输入：fn 按 Kind 分发的执行函数
// 输出：无
// 预期：必须在 Start 之前设置；进程重启后同样的任务会再走一次这个函数
func (q *Queue) SetHandler(fn Handler) {
	q.mu.Lock()
	q.handler = fn
	q.mu.Unlock()
}

// changed 在锁外调用状态变化回调。
func (q *Queue) changed() {
	q.mu.RLock()
	fn := q.onChange
	q.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// SetProgressNotifier 注册执行中进度回调。
//
// 输入：fn 每收到一次 Report 调用一次；传 nil 表示回落成 onChange
// 输出：无
// 预期：进度推送与状态推送分开，面板不用为每个分片重拉整份状态
func (q *Queue) SetProgressNotifier(fn func()) {
	q.mu.Lock()
	q.onProgress = fn
	q.mu.Unlock()
}

// progressChanged 推送一次字节进度。
func (q *Queue) progressChanged() {
	q.mu.RLock()
	fn := q.onProgress
	if fn == nil {
		fn = q.onChange
	}
	q.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// Start 启动工作协程。
//
// 输入：ctx 生命周期，取消即停止领取新任务
// 输出：无
// 预期：可重复调用无副作用；重复调用直接返回
func (q *Queue) Start(ctx context.Context) {
	q.mu.Lock()
	if q.cancel != nil {
		q.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	q.ctx, q.cancel = runCtx, cancel
	q.mu.Unlock()

	for i := range q.wakes {
		wake := q.wakes[i]
		q.wg.Go(func() { q.loop(runCtx, wake) })
	}
	q.signal()
}

// Close 停止领取任务并等待在跑的任务退出。
//
// 输入：无
// 输出：无
// 预期：在关闭索引库之前调用；在跑任务被取消时保持 running，下次启动自动重排
func (q *Queue) Close() {
	q.stopOnce.Do(func() {
		q.mu.Lock()
		cancel := q.cancel
		q.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		q.signal()
		q.wg.Wait()
	})
}

// signal 唤醒所有空闲工作协程。
func (q *Queue) signal() {
	for _, ch := range q.wakes {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func nowUnix() int64 { return time.Now().Unix() }
