package notify

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sentMsg struct {
	title string
	body  string
}

type progressCall struct {
	title   string
	body    string
	percent int
}

type mockSender struct {
	mu       sync.Mutex
	sent     []sentMsg
	progress []progressCall
	clears   int
	sendErr  error
	progErr  error
	clearErr error
	onSend   func()
}

func (m *mockSender) Send(title, body string) error {
	m.mu.Lock()
	m.sent = append(m.sent, sentMsg{title: title, body: body})
	err := m.sendErr
	cb := m.onSend
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	return err
}

func (m *mockSender) UpdateProgress(title, body string, percent int) error {
	m.mu.Lock()
	m.progress = append(m.progress, progressCall{title: title, body: body, percent: percent})
	err := m.progErr
	m.mu.Unlock()
	return err
}

func (m *mockSender) ClearProgress() error {
	m.mu.Lock()
	m.clears++
	err := m.clearErr
	m.mu.Unlock()
	return err
}

func (m *mockSender) counts() (sent, prog, clears int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent), len(m.progress), m.clears
}

func (m *mockSender) snapshotSent() []sentMsg {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]sentMsg, len(m.sent))
	copy(out, m.sent)
	return out
}

func (m *mockSender) snapshotProgress() []progressCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]progressCall, len(m.progress))
	copy(out, m.progress)
	return out
}

// TestDefaultDisabledZeroCalls 默认关闭时严格 0 次调用底层 Sender。
func TestDefaultDisabledZeroCalls(t *testing.T) {
	s := &mockSender{}
	hub := NewHub(Options{
		Sender:           s,
		MergeWindow:      15 * time.Millisecond,
		ProgressInterval: 10 * time.Millisecond,
	})
	defer hub.Close()

	hub.NotifyUploadComplete("/photos/a.jpg")
	hub.NotifyDownloadComplete("/docs/b.pdf")
	hub.UpdateProgress(2, "传输中", "50%", 50)
	hub.UpdateProgress(0, "", "", 0)

	time.Sleep(50 * time.Millisecond)

	sent, prog, clears := s.counts()
	if sent != 0 || prog != 0 || clears != 0 {
		t.Fatalf("默认关闭不应调用 Sender: sent=%d prog=%d clears=%d", sent, prog, clears)
	}
}

// TestSingleFileCompleteNotification 单文件完成发送具体文件名通知。
func TestSingleFileCompleteNotification(t *testing.T) {
	done := make(chan struct{}, 2)
	s := &mockSender{
		onSend: func() {
			select {
			case done <- struct{}{}:
			default:
			}
		},
	}
	hub := NewHub(Options{
		Sender:                  s,
		TransferCompleteEnabled: func() bool { return true },
		MergeWindow:             20 * time.Millisecond,
	})
	defer hub.Close()

	hub.NotifyUploadComplete("/dir/report.pdf")
	hub.NotifyDownloadComplete(`C:\dl\movie.mp4`)

	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("超时未收到单文件完成通知")
		}
	}

	msgs := s.snapshotSent()
	if len(msgs) != 2 {
		t.Fatalf("应收到 2 条通知，实际 %d: %+v", len(msgs), msgs)
	}
	var sawUp, sawDown bool
	for _, msg := range msgs {
		if msg.title == "上传完成" && msg.body == "report.pdf" {
			sawUp = true
		}
		if msg.title == "下载完成" && msg.body == "movie.mp4" {
			sawDown = true
		}
	}
	if !sawUp || !sawDown {
		t.Fatalf("单文件通知内容不符: %+v", msgs)
	}
}

// TestMultiFileMergeAntiSpam 短窗内连续完成多个文件自动合并为一条汇总通知。
func TestMultiFileMergeAntiSpam(t *testing.T) {
	done := make(chan struct{}, 4)
	s := &mockSender{
		onSend: func() {
			select {
			case done <- struct{}{}:
			default:
			}
		},
	}
	hub := NewHub(Options{
		Sender:                  s,
		TransferCompleteEnabled: func() bool { return true },
		MergeWindow:             30 * time.Millisecond,
	})
	defer hub.Close()

	hub.NotifyUploadComplete("/a.txt")
	hub.NotifyUploadComplete("/b.txt")
	hub.NotifyUploadComplete("/c.txt")

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("超时未收到合并通知")
	}

	// 再等一个窗口确认没有多余推送
	time.Sleep(60 * time.Millisecond)

	msgs := s.snapshotSent()
	if len(msgs) != 1 {
		t.Fatalf("3 个文件在合并窗内应只发 1 条汇总通知，实际 %d: %+v", len(msgs), msgs)
	}
	if msgs[0].title != "上传完成" || !strings.Contains(msgs[0].body, "3") {
		t.Fatalf("合并通知文案不符: %+v", msgs[0])
	}
}

// TestProgressThrottleAndAutoClear 进度更新节流，活跃任务归零时立即撤销进度条。
func TestProgressThrottleAndAutoClear(t *testing.T) {
	s := &mockSender{}
	var nowMu sync.Mutex
	cur := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		cur = cur.Add(d)
		nowMu.Unlock()
	}

	hub := NewHub(Options{
		Sender:           s,
		ProgressEnabled:  func() bool { return true },
		ProgressInterval: 100 * time.Millisecond,
		Now:              nowFn,
	})
	defer hub.Close()

	// 首次立即发送，窗内后续更新被节流
	hub.UpdateProgress(2, "正在传输", "10%", 10)
	advance(30 * time.Millisecond)
	hub.UpdateProgress(2, "正在传输", "25%", 25)
	advance(30 * time.Millisecond)
	hub.UpdateProgress(2, "正在传输", "40%", 40)

	if got := len(s.snapshotProgress()); got != 1 {
		t.Fatalf("节流窗内应只发 1 次进度更新，实际 %d", got)
	}

	// 超过节流间隔后放行，且百分比越界被夹在 0..100
	advance(50 * time.Millisecond)
	hub.UpdateProgress(1, "正在传输", "120%", 120)
	progs := s.snapshotProgress()
	if len(progs) != 2 || progs[1].percent != 100 {
		t.Fatalf("节流后应放行并夹取百分比: %+v", progs)
	}

	// 活跃任务归零时立即 ClearProgress
	hub.UpdateProgress(0, "", "", 0)
	_, _, clears := s.counts()
	if clears != 1 {
		t.Fatalf("活跃任务归零应调用 ClearProgress 1 次，实际 %d", clears)
	}

	// 再次归零不重复 ClearProgress
	hub.UpdateProgress(0, "", "", 0)
	_, _, clears = s.counts()
	if clears != 1 {
		t.Fatalf("重复归零不应重复 ClearProgress，实际 %d", clears)
	}
}

// TestSenderErrorDoesNotPanic 发送失败只静默记录，不崩溃主流程。
func TestSenderErrorDoesNotPanic(t *testing.T) {
	var errCount atomic.Int32
	done := make(chan struct{}, 1)
	s := &mockSender{
		sendErr:  errors.New("send boom"),
		progErr:  errors.New("prog boom"),
		clearErr: errors.New("clear boom"),
		onSend: func() {
			select {
			case done <- struct{}{}:
			default:
			}
		},
	}
	hub := NewHub(Options{
		Sender:                  s,
		TransferCompleteEnabled: func() bool { return true },
		ProgressEnabled:         func() bool { return true },
		MergeWindow:             15 * time.Millisecond,
		ProgressInterval:        10 * time.Millisecond,
		OnError: func(error) {
			errCount.Add(1)
		},
	})
	defer hub.Close()

	hub.NotifyDownloadComplete("broken.bin")
	hub.UpdateProgress(1, "下载中", "50%", 50)
	hub.UpdateProgress(0, "", "", 0)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("超时未触发 Send")
	}

	// 等 recordError 执行完毕
	deadline := time.Now().Add(time.Second)
	for errCount.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := errCount.Load(); got != 3 {
		t.Fatalf("应静默记录 3 次错误，实际 %d", got)
	}
}

// TestCloseSafeAndNoGoroutineLeak 验证 Close 幂等退出且无协程泄漏。
func TestCloseSafeAndNoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	s := &mockSender{}
	for i := 0; i < 10; i++ {
		hub := NewHub(Options{
			Sender:                  s,
			TransferCompleteEnabled: func() bool { return true },
			MergeWindow:             500 * time.Millisecond,
		})
		hub.NotifyUploadComplete("pending.dat")
		hub.Close()
		hub.Close() // 幂等
		hub.NotifyUploadComplete("after_close.dat")
	}

	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		runtime.Gosched()
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("Close 后疑似存在 goroutine 泄漏: before=%d after=%d", before, after)
	}
	if sent, _, _ := s.counts(); sent != 0 {
		t.Fatalf("Close 取消未到期批次后不应发送，实际 %d", sent)
	}
}
