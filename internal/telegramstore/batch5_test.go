package telegramstore

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

// batch5API 包装 fakeAPI，用于测试 singleflight 阻塞、full.Chats 回填和并发计数。
type batch5API struct {
	*fakeAPI
	fullChats        []tg.ChatClass
	channelCallsAtom atomic.Int32
	fullCallsAtom    atomic.Int32
	msgCallsAtom     atomic.Int32

	channelGate chan struct{}
	channelHit  chan struct{}
	fullGate    chan struct{}
	msgGate     chan struct{}
}

func (a *batch5API) ChannelsGetChannels(ctx context.Context, id []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	a.channelCallsAtom.Add(1)
	if a.channelHit != nil {
		select {
		case a.channelHit <- struct{}{}:
		default:
		}
	}
	if a.channelGate != nil {
		select {
		case <-a.channelGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a.fakeAPI.ChannelsGetChannels(ctx, id)
}

func (a *batch5API) ChannelsGetFullChannel(ctx context.Context, ch tg.InputChannelClass) (*tg.MessagesChatFull, error) {
	a.fullCallsAtom.Add(1)
	if a.fullGate != nil {
		select {
		case <-a.fullGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	a.fakeAPI.mu.Lock()
	photo := a.fakeAPI.fullPhoto
	err := a.fakeAPI.fullErr
	a.fakeAPI.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &tg.MessagesChatFull{
		FullChat: &tg.ChannelFull{ChatPhoto: photo},
		Chats:    a.fullChats,
	}, nil
}

func (a *batch5API) ChannelsGetMessages(ctx context.Context, req *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error) {
	a.msgCallsAtom.Add(1)
	if a.msgGate != nil {
		select {
		case <-a.msgGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a.fakeAPI.ChannelsGetMessages(ctx, req)
}

// memChannelCache 简单的内存 ChannelCache 替身。
type memChannelCache struct {
	mu     sync.Mutex
	hashes map[int64]int64
}

func (c *memChannelCache) LoadAccessHash(_ context.Context, chatID int64) (int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.hashes[chatID]
	return v, ok, nil
}

func (c *memChannelCache) SaveAccessHash(_ context.Context, chatID, accessHash int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hashes == nil {
		c.hashes = map[int64]int64{}
	}
	c.hashes[chatID] = accessHash
	return nil
}

func (c *memChannelCache) DropAccessHash(_ context.Context, chatID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.hashes, chatID)
	return nil
}

// TestCoverPhotoBackfillsTitleZeroGetChannels 验证 coverPhoto 解析 full.Chats 时回填 Title，
// 后续调用 Title 零次 ChannelsGetChannels。
func TestCoverPhotoBackfillsTitleZeroGetChannels(t *testing.T) {
	base := newFakeAPI()
	base.fullPhoto = photoFixture(888, &tg.PhotoSize{Type: "a", W: 1, H: 1, Size: 4})
	api := &batch5API{
		fakeAPI: base,
		fullChats: []tg.ChatClass{
			&tg.Channel{ID: 42, AccessHash: 9999, Title: "主网盘"},
		},
	}
	st := New(api, 42)
	cache := &memChannelCache{hashes: map[int64]int64{42: 777}}
	st.SetChannelCache(cache)

	ver, err := st.CoverVersion(t.Context())
	if err != nil || ver != "888" {
		t.Fatalf("CoverVersion = %q, %v; want 888", ver, err)
	}
	title, err := st.Title(t.Context())
	if err != nil || title != "主网盘" {
		t.Fatalf("Title = %q, %v; want 主网盘", title, err)
	}
	if got := api.channelCallsAtom.Load(); got != 0 {
		t.Fatalf("ChannelsGetChannels 调用 %d 次，期望 0 次", got)
	}
	if got := api.fullCallsAtom.Load(); got != 1 {
		t.Fatalf("ChannelsGetFullChannel 调用 %d 次，期望 1 次", got)
	}
	if h, ok, _ := cache.LoadAccessHash(t.Context(), 42); !ok || h != 9999 {
		t.Fatalf("ChannelCache 未更新回填后的 AccessHash: %d ok=%v", h, ok)
	}
}

// TestSingleflightLoadChannelCancelIsolation 验证 loadChannel 并发只发 1 次 RPC，
// 且首个调用方取消不连累搭便车请求。
func TestSingleflightLoadChannelCancelIsolation(t *testing.T) {
	base := newFakeAPI()
	base.channelTitle = "并发频道"
	api := &batch5API{
		fakeAPI:     base,
		channelGate: make(chan struct{}),
		channelHit:  make(chan struct{}, 1),
	}
	st := New(api, 42)

	ctx1, cancel1 := context.WithCancel(t.Context())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := st.Title(ctx1)
		errCh1 <- err
	}()

	// 等待首个请求真正进入 RPC
	select {
	case <-api.channelHit:
	case <-time.After(2 * time.Second):
		t.Fatal("首个请求未进入 ChannelsGetChannels")
	}

	const followers = 4
	results := make(chan string, followers)
	errs := make(chan error, followers)
	var wg sync.WaitGroup
	for range followers {
		wg.Go(func() {
			title, err := st.Title(t.Context())
			if err != nil {
				errs <- err
				return
			}
			results <- title
		})
	}

	// 给搭便车协程一点时间挂到 singleflight 上，然后取消首个调用方
	time.Sleep(30 * time.Millisecond)
	cancel1()
	if err := <-errCh1; !errors.Is(err, context.Canceled) {
		t.Fatalf("首个调用方应返回 context.Canceled，实际 %v", err)
	}

	// 放行底层 RPC：搭便车调用方应全部成功，且只发 1 次 RPC
	close(api.channelGate)
	wg.Wait()
	close(errs)
	close(results)

	for err := range errs {
		t.Fatalf("搭便车调用方不该受首个取消影响: %v", err)
	}
	count := 0
	for got := range results {
		count++
		if got != "并发频道" {
			t.Fatalf("Title = %q，期望 并发频道", got)
		}
	}
	if count != followers {
		t.Fatalf("成功数 = %d，期望 %d", count, followers)
	}
	if got := api.channelCallsAtom.Load(); got != 1 {
		t.Fatalf("ChannelsGetChannels 调用 %d 次，期望 1 次", got)
	}
}

// TestSingleflightCoverPhotoDedup 验证并发 CoverVersion 只发 1 次 ChannelsGetFullChannel。
func TestSingleflightCoverPhotoDedup(t *testing.T) {
	base := newFakeAPI()
	base.fullPhoto = photoFixture(321, &tg.PhotoSize{Type: "a", W: 1, H: 1, Size: 4})
	api := &batch5API{
		fakeAPI:  base,
		fullGate: make(chan struct{}),
	}
	st := New(api, 42)
	st.SetChannelCache(&memChannelCache{hashes: map[int64]int64{42: 777}})

	const n = 5
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			v, err := st.CoverVersion(t.Context())
			if err != nil {
				errs <- err
				return
			}
			if v != "321" {
				errs <- errors.New("unexpected version: " + v)
			}
		})
	}
	time.Sleep(30 * time.Millisecond)
	close(api.fullGate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := api.fullCallsAtom.Load(); got != 1 {
		t.Fatalf("ChannelsGetFullChannel 调用 %d 次，期望 1 次", got)
	}
}

// TestSingleflightRefreshAndThumbBackfill 验证并发 Refresh 只发 1 次 RPC，并回填 Thumb。
func TestSingleflightRefreshAndThumbBackfill(t *testing.T) {
	base := newFakeAPI()
	// Telegram stripped 缩略图格式：\x01 + w + h + 有效载荷
	stripped := []byte{0x01, 0x08, 0x08, 0x00, 0x01, 0x02}
	base.getMessagesRes = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{
		&tg.Message{ID: 55, Media: &tg.MessageMediaDocument{Document: &tg.Document{
			ID: 900, AccessHash: 123, FileReference: []byte{7, 8}, Size: 42,
			Thumbs: []tg.PhotoSizeClass{&tg.PhotoStrippedSize{Type: "i", Bytes: stripped}},
		}}},
	}}
	api := &batch5API{
		fakeAPI: base,
		msgGate: make(chan struct{}),
	}
	st := New(api, 42)
	st.SetChannelCache(&memChannelCache{hashes: map[int64]int64{42: 777}})

	const n = 5
	var wg sync.WaitGroup
	parts := make(chan *Part, n)
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			p, err := st.Refresh(t.Context(), 55)
			if err != nil {
				errs <- err
				return
			}
			parts <- p
		})
	}
	time.Sleep(30 * time.Millisecond)
	close(api.msgGate)
	wg.Wait()
	close(errs)
	close(parts)

	for err := range errs {
		t.Fatal(err)
	}
	for p := range parts {
		if len(p.Thumb) < 2 || p.Thumb[0] != 0xFF || p.Thumb[1] != 0xD8 {
			t.Fatalf("Refresh 未回填有效 JPEG Thumb: len=%d", len(p.Thumb))
		}
	}
	if got := api.msgCallsAtom.Load(); got != 1 {
		t.Fatalf("ChannelsGetMessages 调用 %d 次，期望 1 次", got)
	}
}

// countingResume 统计 Save / Clear 次数，用于验证小文件正常上传不落断点。
type countingResume struct {
	*memResume
	saveCalls  atomic.Int32
	clearCalls atomic.Int32
}

func (c *countingResume) Save(key string, r *UploadResume) error {
	c.saveCalls.Add(1)
	return c.memResume.Save(key, r)
}

func (c *countingResume) Clear(key string) error {
	c.clearCalls.Add(1)
	return c.memResume.Clear(key)
}

// TestSinglePartUploadSkipsResumeSave 单分片正常上传不生成断点文件也不做无意义删除。
func TestSinglePartUploadSkipsResumeSave(t *testing.T) {
	const size = 64 << 10 // 单分片（< 512 KiB）
	api := newFakeAPI()
	api.uploadSize = size
	s := New(api, 42)
	s.SetInterval(0)
	rs := &countingResume{memResume: newMemResume()}
	s.SetResumeStore(rs)

	data := bytes.Repeat([]byte("x"), size)
	if _, err := s.UploadResumable(t.Context(), bytes.NewReader(data), size, "small-key", "a.bin", "application/octet-stream", "cap"); err != nil {
		t.Fatalf("UploadResumable: %v", err)
	}
	if got := rs.saveCalls.Load(); got != 0 {
		t.Fatalf("单分片正常上传不应落断点，实际 Save %d 次", got)
	}
	if got := rs.clearCalls.Load(); got != 0 {
		t.Fatalf("未落断点不应调 Clear，实际 Clear %d 次", got)
	}
}

// TestSendUploadedFailureSavesResumeForRetry sendUploaded 失败时由 uploadOnce 补落盘断点，
// 下次重试跳过已上传分片直接发消息。
func TestSendUploadedFailureSavesResumeForRetry(t *testing.T) {
	const size = 64 << 10
	api := newFakeAPI()
	api.uploadSize = size
	api.sendErrs = []error{errors.New("temporary network glitch")}
	s := New(api, 42)
	s.SetInterval(0)
	rs := &countingResume{memResume: newMemResume()}
	s.SetResumeStore(rs)

	data := bytes.Repeat([]byte("y"), size)
	if _, err := s.UploadResumable(t.Context(), bytes.NewReader(data), size, "retry-key", "b.bin", "application/octet-stream", "cap"); err == nil {
		t.Fatal("第一次 sendUploaded 应失败")
	}
	if got := rs.saveCalls.Load(); got != 1 {
		t.Fatalf("sendUploaded 失败应补落盘 1 次，实际 %d 次", got)
	}

	// 第二次重试：应命中断点，不再重传分片
	api.savedParts = nil
	if _, err := s.UploadResumable(t.Context(), bytes.NewReader(data), size, "retry-key", "b.bin", "application/octet-stream", "cap"); err != nil {
		t.Fatalf("第二次重试应成功: %v", err)
	}
	if len(api.savedParts) != 0 {
		t.Fatalf("重试应跳过已完成分片，实际重传了 %v", api.savedParts)
	}
}
