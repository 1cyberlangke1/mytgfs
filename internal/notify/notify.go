package notify

// 跨平台传输通知调度：完成通知防轰炸合并、进度通知节流与归零自动撤销。
//
// 所有开关默认关闭；关闭状态下严格 0 次调用底层 Sender。

import (
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"mytgfs/internal/logging"
)

// TransferKind 区分传输方向，合并通知时上传与下载分开汇总。
type TransferKind int

const (
	KindUpload TransferKind = iota
	KindDownload
)

const (
	// DefaultMergeWindow 是完成通知防抖合并窗的默认时长。
	DefaultMergeWindow = 2 * time.Second
	// DefaultProgressInterval 是进度条通知更新的默认最小节流间隔。
	DefaultProgressInterval = time.Second
)

// Sender 是平台通知发送器接口，便于桌面端、Android 端与单测分别实现。
type Sender interface {
	Send(title, body string) error
	UpdateProgress(title, body string, percent int) error
	ClearProgress() error
}

// NoopSender 是空发送器，供纯 CLI（mytgfs web）与单测使用。
type NoopSender struct{}

func (NoopSender) Send(string, string) error                { return nil }
func (NoopSender) UpdateProgress(string, string, int) error { return nil }
func (NoopSender) ClearProgress() error                     { return nil }

// Options 控制通知调度器的行为与测试注入点。
type Options struct {
	Sender                  Sender
	TransferCompleteEnabled func() bool
	ProgressEnabled         func() bool
	MergeWindow             time.Duration
	ProgressInterval        time.Duration
	OnError                 func(error)
	Now                     func() time.Time
}

// Hub 统一调度传输完成通知与进度通知。
type Hub struct {
	sender           Sender
	completeEnabled  func() bool
	progressEnabled  func() bool
	mergeWindow      time.Duration
	progressInterval time.Duration
	onError          func(error)
	now              func() time.Time

	mu              sync.Mutex
	closed          bool
	uploadBatch     []string
	uploadFlushAt   time.Time
	downloadBatch   []string
	downloadFlushAt time.Time

	progMu         sync.Mutex
	progressShown  bool
	lastProgressAt time.Time

	wakeCh chan struct{}
	stopCh chan struct{}
	doneCh chan struct{}
}

// NewHub 创建并启动通知调度器；退出前必须调用 Close。
func NewHub(opts Options) *Hub {
	sender := opts.Sender
	if sender == nil {
		sender = NoopSender{}
	}
	mergeWin := opts.MergeWindow
	if mergeWin <= 0 {
		mergeWin = DefaultMergeWindow
	}
	progInt := opts.ProgressInterval
	if progInt <= 0 {
		progInt = DefaultProgressInterval
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	h := &Hub{
		sender:           sender,
		completeEnabled:  opts.TransferCompleteEnabled,
		progressEnabled:  opts.ProgressEnabled,
		mergeWindow:      mergeWin,
		progressInterval: progInt,
		onError:          opts.OnError,
		now:              nowFn,
		wakeCh:           make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
	go h.loop()
	return h
}

// NotifyUploadComplete 记录一个文件上传完成，按防抖窗合并后发送通知。
func (h *Hub) NotifyUploadComplete(name string) {
	h.NotifyComplete(KindUpload, name)
}

// NotifyDownloadComplete 记录一个文件下载完成，按防抖窗合并后发送通知。
func (h *Hub) NotifyDownloadComplete(name string) {
	h.NotifyComplete(KindDownload, name)
}

// NotifyComplete 记录一个传输完成事件；开关关闭时严格不触发任何发送。
func (h *Hub) NotifyComplete(kind TransferKind, name string) {
	if h == nil || !h.isCompleteEnabled() {
		return
	}
	clean := cleanName(name)
	now := h.now()
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	switch kind {
	case KindUpload:
		if len(h.uploadBatch) == 0 {
			h.uploadFlushAt = now.Add(h.mergeWindow)
		}
		h.uploadBatch = append(h.uploadBatch, clean)
	case KindDownload:
		if len(h.downloadBatch) == 0 {
			h.downloadFlushAt = now.Add(h.mergeWindow)
		}
		h.downloadBatch = append(h.downloadBatch, clean)
	}
	h.mu.Unlock()
	select {
	case h.wakeCh <- struct{}{}:
	default:
	}
}

// UpdateProgress 更新进度通知；activeCount 归零时立即撤销通知栏进度条。
func (h *Hub) UpdateProgress(activeCount int, title, body string, percent int) {
	if h == nil {
		return
	}
	if activeCount <= 0 {
		h.progMu.Lock()
		if !h.progressShown {
			h.progMu.Unlock()
			return
		}
		h.progressShown = false
		h.lastProgressAt = time.Time{}
		h.progMu.Unlock()
		h.safeClearProgress()
		return
	}
	if !h.isProgressEnabled() {
		h.progMu.Lock()
		wasShown := h.progressShown
		h.progressShown = false
		h.lastProgressAt = time.Time{}
		h.progMu.Unlock()
		if wasShown {
			h.safeClearProgress()
		}
		return
	}
	if percent < 0 {
		percent = 0
	} else if percent > 100 {
		percent = 100
	}
	now := h.now()
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		return
	}
	h.progMu.Lock()
	if h.progressShown && now.Sub(h.lastProgressAt) < h.progressInterval {
		h.progMu.Unlock()
		return
	}
	h.progressShown = true
	h.lastProgressAt = now
	h.progMu.Unlock()
	h.safeUpdateProgress(title, body, percent)
}

// Close 停止后台合并协程并等待退出；可重复调用。
func (h *Hub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		<-h.doneCh
		return
	}
	h.closed = true
	h.uploadBatch = nil
	h.downloadBatch = nil
	close(h.stopCh)
	h.mu.Unlock()
	<-h.doneCh
}

func (h *Hub) isCompleteEnabled() bool {
	return h.completeEnabled != nil && h.completeEnabled()
}

func (h *Hub) isProgressEnabled() bool {
	return h.progressEnabled != nil && h.progressEnabled()
}

func (h *Hub) loop() {
	defer close(h.doneCh)
	for {
		delay, up, down := h.popDueOrNextDelay()
		if len(up) > 0 {
			h.flushBatch(KindUpload, up)
		}
		if len(down) > 0 {
			h.flushBatch(KindDownload, down)
		}
		if len(up) > 0 || len(down) > 0 {
			continue
		}
		if delay < 0 {
			select {
			case <-h.stopCh:
				return
			case <-h.wakeCh:
			}
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-h.stopCh:
			timer.Stop()
			return
		case <-h.wakeCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (h *Hub) popDueOrNextDelay() (time.Duration, []string, []string) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return -1, nil, nil
	}
	var up, down []string
	if len(h.uploadBatch) > 0 && !now.Before(h.uploadFlushAt) {
		up = h.uploadBatch
		h.uploadBatch = nil
		h.uploadFlushAt = time.Time{}
	}
	if len(h.downloadBatch) > 0 && !now.Before(h.downloadFlushAt) {
		down = h.downloadBatch
		h.downloadBatch = nil
		h.downloadFlushAt = time.Time{}
	}
	if len(up) > 0 || len(down) > 0 {
		return 0, up, down
	}
	next := time.Duration(-1)
	if len(h.uploadBatch) > 0 {
		next = max(time.Duration(0), h.uploadFlushAt.Sub(now))
	}
	if len(h.downloadBatch) > 0 {
		d := max(time.Duration(0), h.downloadFlushAt.Sub(now))
		if next < 0 || d < next {
			next = d
		}
	}
	return next, nil, nil
}

func (h *Hub) flushBatch(kind TransferKind, names []string) {
	if len(names) == 0 || !h.isCompleteEnabled() {
		return
	}
	title, body := formatComplete(kind, names)
	h.safeSend(title, body)
}

func formatComplete(kind TransferKind, names []string) (title, body string) {
	if kind == KindUpload {
		title = "上传完成"
		if len(names) == 1 {
			return title, names[0]
		}
		return title, fmt.Sprintf("已完成 %d 个文件上传", len(names))
	}
	title = "下载完成"
	if len(names) == 1 {
		return title, names[0]
	}
	return title, fmt.Sprintf("已完成 %d 个文件下载", len(names))
}

func cleanName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "file"
	}
	b := path.Base(strings.ReplaceAll(s, "\\", "/"))
	if b == "." || b == "/" || b == "" {
		return s
	}
	return b
}

func (h *Hub) recordError(err error) {
	if err == nil {
		return
	}
	if h.onError != nil {
		h.onError(err)
		return
	}
	logging.Warn("notify: %v", err)
}

func (h *Hub) safeSend(title, body string) {
	defer func() {
		if r := recover(); r != nil {
			h.recordError(fmt.Errorf("notify send panic: %v", r))
		}
	}()
	h.recordError(h.sender.Send(title, body))
}

func (h *Hub) safeUpdateProgress(title, body string, percent int) {
	defer func() {
		if r := recover(); r != nil {
			h.recordError(fmt.Errorf("notify progress panic: %v", r))
		}
	}()
	h.recordError(h.sender.UpdateProgress(title, body, percent))
}

func (h *Hub) safeClearProgress() {
	defer func() {
		if r := recover(); r != nil {
			h.recordError(fmt.Errorf("notify clear progress panic: %v", r))
		}
	}()
	h.recordError(h.sender.ClearProgress())
}
