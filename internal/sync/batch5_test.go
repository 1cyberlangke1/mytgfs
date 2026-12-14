package sync

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"mytgfs/internal/dirent"
	"mytgfs/internal/index"
)

func openBatch5Index(t *testing.T) *index.Index {
	t.Helper()
	idx, err := index.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

// memDiffCache 内存 ChannelCache 替身，供 TelegramChannelDiffer 测试验证。
type memDiffCache struct {
	mu      sync.Mutex
	hashes  map[int64]int64
	dropped int
}

func (c *memDiffCache) LoadAccessHash(_ context.Context, chatID int64) (int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.hashes[chatID]
	return v, ok, nil
}

func (c *memDiffCache) SaveAccessHash(_ context.Context, chatID, accessHash int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hashes == nil {
		c.hashes = map[int64]int64{}
	}
	c.hashes[chatID] = accessHash
	return nil
}

func (c *memDiffCache) DropAccessHash(_ context.Context, chatID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropped++
	delete(c.hashes, chatID)
	return nil
}

// fakeDiffAPI 记录 ChannelsGetChannels 与 UpdatesGetChannelDifference 调用。
type fakeDiffAPI struct {
	channelCalls int
	channelHash  int64
	diffErrs     []error
	diffRes      tg.UpdatesChannelDifferenceClass
	seenHashes   []int64
}

func (f *fakeDiffAPI) ChannelsGetChannels(context.Context, []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	f.channelCalls++
	hash := f.channelHash
	if hash == 0 {
		hash = 777
	}
	return &tg.MessagesChats{Chats: []tg.ChatClass{
		&tg.Channel{ID: 88, AccessHash: hash},
	}}, nil
}

func (f *fakeDiffAPI) UpdatesGetChannelDifference(_ context.Context, req *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, error) {
	if ic, ok := req.Channel.(*tg.InputChannel); ok {
		f.seenHashes = append(f.seenHashes, ic.AccessHash)
	}
	if len(f.diffErrs) > 0 {
		err := f.diffErrs[0]
		f.diffErrs = f.diffErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	return f.diffRes, nil
}

// TestSyncChannelMetaChangedPrecision 验证普通文件写入不置 MetaChanged，
// 改头像/删头像/改标题/TooLong 置 MetaChanged=true，Empty 透传 Timeout。
func TestSyncChannelMetaChangedPrecision(t *testing.T) {
	ctx := t.Context()
	cap1, _ := dirent.Encode(dirent.Node{Name: "doc.txt"})

	// 1. 普通文件消息推进 pts：PtsMoved=true 但 MetaChanged=false
	idx := openBatch5Index(t)
	api := &fakeDiffAPI{
		diffRes: &tg.UpdatesChannelDifference{
			Pts:   12,
			Final: true,
			NewMessages: []tg.MessageClass{
				&tg.Message{
					ID:      101,
					Message: cap1,
					Media: &tg.MessageMediaDocument{Document: &tg.Document{
						ID: 500, AccessHash: 600, FileReference: []byte{1}, Size: 10,
					}},
				},
			},
		},
	}
	differ := &TelegramChannelDiffer{API: api, ChannelID: 88}
	res, err := SyncChannel(ctx, idx, differ, newFakeNodes(), 100)
	if err != nil {
		t.Fatalf("SyncChannel: %v", err)
	}
	if !res.PtsMoved {
		t.Fatal("普通文件写入应推进 pts")
	}
	if res.MetaChanged {
		t.Fatal("普通文件写入不应置 MetaChanged=true")
	}

	// 2. 改头像 / 删头像 / 改标题均应置 MetaChanged=true
	actions := []struct {
		name   string
		action tg.MessageActionClass
	}{
		{"EditPhoto", &tg.MessageActionChatEditPhoto{Photo: &tg.PhotoEmpty{}}},
		{"DeletePhoto", &tg.MessageActionChatDeletePhoto{}},
		{"EditTitle", &tg.MessageActionChatEditTitle{Title: "新标题"}},
	}
	for _, tc := range actions {
		t.Run(tc.name, func(t *testing.T) {
			idx := openBatch5Index(t)
			api := &fakeDiffAPI{
				diffRes: &tg.UpdatesChannelDifference{
					Pts:   20,
					Final: true,
					NewMessages: []tg.MessageClass{
						&tg.MessageService{ID: 200, Action: tc.action},
					},
				},
			}
			d := &TelegramChannelDiffer{API: api, ChannelID: 88}
			r, err := SyncChannel(ctx, idx, d, newFakeNodes(), 100)
			if err != nil {
				t.Fatalf("SyncChannel: %v", err)
			}
			if !r.MetaChanged {
				t.Fatalf("%s 应置 MetaChanged=true", tc.name)
			}
		})
	}

	// 3. TooLong 应置 MetaChanged=true 且 Truncated=true
	idxTooLong := openBatch5Index(t)
	apiTooLong := &fakeDiffAPI{
		diffRes: &tg.UpdatesChannelDifferenceTooLong{
			Timeout: 30,
			Dialog:  &tg.Dialog{Pts: 99},
		},
	}
	rTL, err := SyncChannel(ctx, idxTooLong, &TelegramChannelDiffer{API: apiTooLong, ChannelID: 88}, newFakeNodes(), 100)
	if err != nil {
		t.Fatalf("SyncChannel TooLong: %v", err)
	}
	if !rTL.MetaChanged || !rTL.Truncated || rTL.Timeout != 30 {
		t.Fatalf("TooLong 结果不符: %+v", rTL)
	}

	// 4. Empty 透传 Timeout 且 MetaChanged=false
	idxEmpty := openBatch5Index(t)
	apiEmpty := &fakeDiffAPI{
		diffRes: &tg.UpdatesChannelDifferenceEmpty{Pts: 1, Timeout: 45},
	}
	rEmpty, err := SyncChannel(ctx, idxEmpty, &TelegramChannelDiffer{API: apiEmpty, ChannelID: 88}, newFakeNodes(), 100)
	if err != nil {
		t.Fatalf("SyncChannel Empty: %v", err)
	}
	if rEmpty.MetaChanged || rEmpty.Timeout != 45 {
		t.Fatalf("Empty 结果不符: %+v", rEmpty)
	}
}

// TestTelegramChannelDifferCacheHitAndStaleRecovery 验证注入 ChannelCache 命中时 0 次 ChannelsGetChannels，
// 遇到 channel.IsStale 错误时清盘缓存重解析并成功重试。
func TestTelegramChannelDifferCacheHitAndStaleRecovery(t *testing.T) {
	cache := &memDiffCache{hashes: map[int64]int64{88: 1111}}
	api := &fakeDiffAPI{
		channelHash: 2222,
		diffRes:     &tg.UpdatesChannelDifferenceEmpty{Pts: 5},
	}
	d := &TelegramChannelDiffer{API: api, ChannelID: 88, Cache: cache}

	if _, err := d.ChannelDifference(t.Context(), 1, 100); err != nil {
		t.Fatalf("ChannelDifference: %v", err)
	}
	if api.channelCalls != 0 {
		t.Fatalf("命中 ChannelCache 时 ChannelsGetChannels 应为 0 次，实际 %d 次", api.channelCalls)
	}
	if len(api.seenHashes) != 1 || api.seenHashes[0] != 1111 {
		t.Fatalf("应使用缓存的 access_hash=1111，实际 %v", api.seenHashes)
	}

	// 注入过期的 CHANNEL_INVALID 错误：应清盘缓存重解析为 2222 并重试成功
	api.diffErrs = []error{tgerr.New(400, "CHANNEL_INVALID")}
	if _, err := d.ChannelDifference(t.Context(), 5, 100); err != nil {
		t.Fatalf("stale 重试应成功: %v", err)
	}
	if api.channelCalls != 1 {
		t.Fatalf("stale 恢复应只调 1 次 ChannelsGetChannels，实际 %d 次", api.channelCalls)
	}
	if cache.dropped != 1 {
		t.Fatalf("应调用 DropAccessHash 1 次，实际 %d 次", cache.dropped)
	}
	if h, ok, _ := cache.LoadAccessHash(t.Context(), 88); !ok || h != 2222 {
		t.Fatalf("重解析后新 access_hash 应回写缓存，实际 %d ok=%v", h, ok)
	}
}

// fakeHistoryCountAPI 统计 ChannelsGetChannels 次数并记录 MessagesGetHistory 的 AccessHash。
type fakeHistoryCountAPI struct {
	channelCalls int
	seenHashes   []int64
}

func (f *fakeHistoryCountAPI) ChannelsGetChannels(context.Context, []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	f.channelCalls++
	return &tg.MessagesChats{Chats: []tg.ChatClass{&tg.Channel{ID: 88, AccessHash: 1234}}}, nil
}

func (f *fakeHistoryCountAPI) MessagesGetHistory(_ context.Context, req *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	if p, ok := req.Peer.(*tg.InputPeerChannel); ok {
		f.seenHashes = append(f.seenHashes, p.AccessHash)
	}
	return &tg.MessagesChannelMessages{}, nil
}

// TestTelegramHistoryPreResolvedAccessHashZeroGetChannels 验证传入 AccessHash 时 0 次额外频道解析。
func TestTelegramHistoryPreResolvedAccessHashZeroGetChannels(t *testing.T) {
	api := &fakeHistoryCountAPI{}
	h := &TelegramHistory{API: api, ChannelID: 88, AccessHash: 98765}
	if _, err := h.AllNodes(t.Context()); err != nil {
		t.Fatalf("AllNodes: %v", err)
	}
	if api.channelCalls != 0 {
		t.Fatalf("已传 AccessHash 不应再调 ChannelsGetChannels，实际 %d 次", api.channelCalls)
	}
	if len(api.seenHashes) != 1 || api.seenHashes[0] != 98765 {
		t.Fatalf("MessagesGetHistory 应使用 98765，实际 %v", api.seenHashes)
	}
}
