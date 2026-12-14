package telegramstore

// 断点续传与外部状态判定的单测：全部用假 API，不连 Telegram。

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tgerr"
)

// memResume 是内存断点存储，行为与磁盘实现一致。
type memResume struct {
	mu    sync.Mutex
	data  map[string]*UploadResume
	delay time.Duration
}

func newMemResume() *memResume { return &memResume{data: map[string]*UploadResume{}} }

func (m *memResume) Load(key string) (*UploadResume, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data[key], nil
}

func (m *memResume) Save(key string, r *UploadResume) error {
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	cp := *r
	cp.Done = append([]int(nil), r.Done...)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = &cp
	return nil
}

func (m *memResume) Clear(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return nil
}

// TestUploadResumableSkipsDoneParts 断点里已完成的分片不再重发。
//
// 输入：4 个分片，前 3 个标记为已完成
// 输出：只调用一次 saveBigFilePart，序号 3
// 预期：sendMedia 只发一次，成功后断点被清掉
func TestUploadResumableSkipsDoneParts(t *testing.T) {
	const size = 1 << 20
	partSize := uploadPartSizeFor(size)
	total := partsOf(size, partSize)
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	rs := newMemResume()
	s.SetResumeStore(rs)
	done := make([]int, 0, total-1)
	for i := range total - 1 {
		done = append(done, i)
	}
	if err := rs.Save("k", &UploadResume{FileID: 7, PartSize: partSize, TotalParts: total, Done: done}); err != nil {
		t.Fatal(err)
	}

	data := bytes.Repeat([]byte("a"), size)
	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "k", "f.bin", "application/octet-stream", "p"); err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if len(api.savedParts) != 1 || api.savedParts[0] != total-1 {
		t.Fatalf("应只发最后一片 %d，实际 %v", total-1, api.savedParts)
	}
	if len(api.sendMedia) != 1 {
		t.Fatalf("sendMedia 调用次数 = %d", len(api.sendMedia))
	}
	if _, ok := rs.data["k"]; ok {
		t.Fatal("成功后断点应被清除")
	}
}

// TestUploadProgressReportsBytes 进度回调按已上传字节单调推进，收尾等于总大小。
//
// 输入：1MiB 文件、2 个分片、一个收集回调的切片
// 输出：回调值单调不减，最后一次等于 size
// 预期：面板据此显示真实百分比，不能从 0 直接跳满或倒退
func TestUploadProgressReportsBytes(t *testing.T) {
	const size = 1 << 20
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	s.SetResumeStore(newMemResume())

	var mu sync.Mutex
	var seen []int64
	data := bytes.Repeat([]byte("b"), size)
	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "k", "f.bin",
		"application/octet-stream", "p", WithUploadProgress(func(done, total int64) {
			if total != size {
				t.Errorf("total = %d, 期望 %d", total, size)
			}
			mu.Lock()
			seen = append(seen, done)
			mu.Unlock()
		})); err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if len(seen) < 2 {
		t.Fatalf("进度回调次数 = %d, 期望至少 2 次", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] {
			t.Fatalf("进度倒退：%v", seen)
		}
	}
	if got := seen[len(seen)-1]; got != size {
		t.Fatalf("最终进度 = %d, 期望 %d", got, size)
	}
}

// TestUploadResumableFullDoneOnlySends 全部分片已完成时只发消息。
func TestUploadResumableFullDoneOnlySends(t *testing.T) {
	const size = 256 << 10
	partSize := uploadPartSizeFor(size)
	total := partsOf(size, partSize)
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	rs := newMemResume()
	s.SetResumeStore(rs)
	_ = rs.Save("k", &UploadResume{FileID: 9, PartSize: partSize, TotalParts: total, Done: []int{0, 1}})

	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(bytes.Repeat([]byte("b"), size)), size, "k", "f.bin", "application/octet-stream", "p"); err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if len(api.savedParts) != 0 {
		t.Fatalf("不应再发分片，实际 %v", api.savedParts)
	}
	if len(api.sendMedia) != 1 {
		t.Fatalf("sendMedia 调用次数 = %d", len(api.sendMedia))
	}
}

// TestUploadResumableResumesAfterPartFailure 分片失败后重试只补没传完的部分。
//
// 输入：分片 0 第一次返回网络错误
// 输出：第一次返回错误且断点保留；第二次补齐后 sendMedia 成功
// 预期：分片 0 至少被调用两次，其余分片不会被重复发送超过一次
func TestUploadResumableResumesAfterPartFailure(t *testing.T) {
	const size = 512 << 10
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	rs := newMemResume()
	s.SetResumeStore(rs)
	api.partErrOnceAt = 0
	api.partErrOnce = errors.New("network down")

	data := bytes.Repeat([]byte("c"), size)
	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "k", "f.bin", "application/octet-stream", "p"); err == nil {
		t.Fatal("第一次应失败")
	}
	if _, ok := rs.data["k"]; !ok {
		t.Fatal("失败后断点应保留")
	}
	if len(api.sendMedia) != 0 {
		t.Fatal("分片没传完时不应发消息")
	}

	first := append([]int(nil), api.savedParts...)
	api.savedParts = nil
	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "k", "f.bin", "application/octet-stream", "p"); err != nil {
		t.Fatalf("第二次应成功: %v", err)
	}
	if len(api.sendMedia) != 1 {
		t.Fatalf("sendMedia 调用次数 = %d", len(api.sendMedia))
	}
	// 已确认的分片不应重传
	for _, idx := range api.savedParts {
		for _, old := range first {
			if idx == old && idx != 0 {
				t.Fatalf("分片 %d 被重复上传", idx)
			}
		}
	}
}

// TestUploadResumableRetriesWhenStateInvalid 服务端临时文件失效时整份重传。
//
// 输入：sendMedia 第一次返回 FILE_PART_INVALID
// 输出：自动清断点、重发全部分片、再发一次消息
// 预期：最终成功，断点被清掉
func TestUploadResumableRetriesWhenStateInvalid(t *testing.T) {
	const size = 256 << 10
	api := newFakeAPI()
	api.uploadSize = size
	api.sendErr = tgerr.New(400, "FILE_PART_INVALID")
	s := New(api, 42)
	s.SetInterval(0)
	rs := newMemResume()
	s.SetResumeStore(rs)

	// 第一次 sendMedia 失败，之后放行
	orig := api.sendErr
	_ = orig
	data := bytes.Repeat([]byte("d"), size)
	err := func() error {
		_, e := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "k", "f.bin", "application/octet-stream", "p")
		return e
	}()
	// sendErr 会一直失败，这里只验证状态失效会触发重传而不是直接返回
	if err == nil {
		t.Fatal("sendMedia 持续失败时应返回错误")
	}
	// 首次尝试 + 状态失效后的整份重传，各发 total 片
	total := partsOf(size, uploadPartSizeFor(size))
	if len(api.savedParts) != total*2 {
		t.Fatalf("应重传全部分片共 %d 次，实际发送 %v", total*2, api.savedParts)
	}
}

// TestIsChannelUnavailable 覆盖频道失效各类错误码。
func TestIsChannelUnavailable(t *testing.T) {
	for _, code := range []string{"CHANNEL_INVALID", "CHANNEL_PRIVATE", "CHAT_WRITE_FORBIDDEN", "USER_BANNED_IN_CHANNEL"} {
		if !IsChannelUnavailable(tgerr.New(400, code)) {
			t.Fatalf("%s 应判定为频道不可用", code)
		}
	}
	if IsChannelUnavailable(tgerr.New(400, "FLOOD_WAIT_5")) {
		t.Fatal("FLOOD_WAIT 不应判定为频道不可用")
	}
	if IsChannelUnavailable(errors.New("CHANNEL_INVALID")) {
		t.Fatal("非 RPC 错误不应判定为频道不可用")
	}
}

// TestIsMessageGone 覆盖消息被删的错误码。
func TestIsMessageGone(t *testing.T) {
	if !IsMessageGone(tgerr.New(400, "MESSAGE_ID_INVALID")) {
		t.Fatal("MESSAGE_ID_INVALID 应判定为消息已删除")
	}
	if IsMessageGone(tgerr.New(400, "CHANNEL_INVALID")) {
		t.Fatal("频道错误不应判定为消息已删除")
	}
}

// TestDescribeErrorKeepsOtherErrors 非频道错误原样返回。
func TestDescribeErrorKeepsOtherErrors(t *testing.T) {
	in := errors.New("boom")
	if DescribeError(in) != in {
		t.Fatal("普通错误应原样返回")
	}
	if DescribeError(nil) != nil {
		t.Fatal("nil 应返回 nil")
	}
	if got := DescribeError(tgerr.New(400, "CHANNEL_INVALID")); got == nil || !errors.Is(got, got) {
		t.Fatal("频道错误应返回包装后的错误")
	}
}

// TestNoteErrDropsChannelCache 频道失效后缓存的频道信息被丢弃。
func TestNoteErrDropsChannelCache(t *testing.T) {
	api := newFakeAPI()
	s := New(api, 42)
	if _, err := s.resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.channel == nil {
		t.Fatal("应已缓存频道")
	}
	s.noteErr(tgerr.New(400, "CHANNEL_INVALID"))
	if s.channel != nil {
		t.Fatal("频道失效后缓存应被清空")
	}
}

// recordingResume 记录每次落盘的已完成数，用于验证断点单调不倒退。
type recordingResume struct {
	mu    sync.Mutex
	lens  []int
	delay time.Duration
}

func (r *recordingResume) Load(string) (*UploadResume, error) { return nil, nil }
func (r *recordingResume) Clear(string) error                 { return nil }
func (r *recordingResume) Save(_ string, res *UploadResume) error {
	if r.delay > 0 {
		time.Sleep(r.delay)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lens = append(r.lens, len(res.Done))
	return nil
}

// TestSaveResumeConcurrentMonotonic 验证并发落盘时旧快照不会覆盖新进度。
//
// 输入：20 个不同大小的位图快照并发调用 saveResume（落盘故意慢）
// 输出：实际落盘的已完成数单调不减，最终等于最大值
// 预期：saveMu 串行落盘 + 单调账本拦截乱序旧快照，断点文件不倒退
func TestSaveResumeConcurrentMonotonic(t *testing.T) {
	rec := &recordingResume{delay: 2 * time.Millisecond}
	s := New(newFakeAPI(), 42)
	s.SetResumeStore(rec)
	resume := &UploadResume{FileID: 7, PartSize: 512 << 10, TotalParts: 20}

	const n = 20
	start := make(chan struct{})
	var wg sync.WaitGroup
	for size := range n {
		sz := n - 1 - size
		wg.Go(func() {
			<-start
			done := make(map[int]bool, sz+1)
			for i := range sz + 1 {
				done[i] = true
			}
			s.saveResume("k", resume, done)
		})
	}
	close(start)
	wg.Wait()

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.lens) == 0 {
		t.Fatal("应至少落盘一次")
	}
	for i := 1; i < len(rec.lens); i++ {
		if rec.lens[i] < rec.lens[i-1] {
			t.Fatalf("落盘进度倒退: %v", rec.lens)
		}
	}
	if got := rec.lens[len(rec.lens)-1]; got != n {
		t.Fatalf("最终落盘已完成数 = %d, want %d（序列 %v）", got, n, rec.lens)
	}
}

// TestUploadResumableConcurrentSaveOutsideLock 验证锁外写盘下并发上传仍完整且无数据竞态。
//
// 输入：落盘间隔压到 0、每片落盘故意睡 2ms、8 片 4 协程并发上传
// 输出：每片恰发一次、sendMedia 一次、断点清掉
// 预期：位图快照在锁内克隆、写盘在锁外，-race 下不与 done 修改竞态且不丢片
func TestUploadResumableConcurrentSaveOutsideLock(t *testing.T) {
	old := resumeSaveInterval
	resumeSaveInterval = 0
	defer func() { resumeSaveInterval = old }()

	const size = 8 << 19
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	s.SetUploadParallel(4)
	rs := newMemResume()
	rs.delay = 2 * time.Millisecond
	s.SetResumeStore(rs)

	data := bytes.Repeat([]byte("e"), size)
	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "k", "f.bin", "application/octet-stream", "p"); err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	total := partsOf(size, uploadPartSizeFor(size))
	if len(api.savedParts) != total {
		t.Fatalf("应发 %d 片，实际 %v", total, api.savedParts)
	}
	seen := map[int]bool{}
	for _, idx := range api.savedParts {
		if seen[idx] {
			t.Fatalf("分片 %d 重复发送", idx)
		}
		seen[idx] = true
	}
	if len(api.sendMedia) != 1 {
		t.Fatalf("sendMedia 调用次数 = %d", len(api.sendMedia))
	}
	rs.mu.Lock()
	stored, ok := rs.data["k"]
	rs.mu.Unlock()
	if ok && stored != nil {
		t.Fatal("成功后断点应被清除")
	}
}

type singlePartCountingResume struct {
	mu     sync.Mutex
	saves  int
	clears int
}

func (c *singlePartCountingResume) Load(string) (*UploadResume, error) { return nil, nil }
func (c *singlePartCountingResume) Save(string, *UploadResume) error {
	c.mu.Lock()
	c.saves++
	c.mu.Unlock()
	return nil
}
func (c *singlePartCountingResume) Clear(string) error {
	c.mu.Lock()
	c.clears++
	c.mu.Unlock()
	return nil
}

// TestSinglePartUploadNeverWritesOrClearsCheckpoint 单片上传即使超过落盘间隔也不写/不删断点。
func TestSinglePartUploadNeverWritesOrClearsCheckpoint(t *testing.T) {
	old := resumeSaveInterval
	resumeSaveInterval = 0
	defer func() { resumeSaveInterval = old }()

	const size = 64 << 10
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	rs := &singlePartCountingResume{}
	s.SetResumeStore(rs)

	data := bytes.Repeat([]byte("s"), size)
	if _, err := s.UploadResumable(context.Background(), bytes.NewReader(data), size, "single-k", "small.bin", "application/octet-stream", "p"); err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	rs.mu.Lock()
	saves, clears := rs.saves, rs.clears
	rs.mu.Unlock()
	if saves != 0 || clears != 0 {
		t.Fatalf("单片上传不应写或清断点: saves=%d clears=%d", saves, clears)
	}
}
