package sync

import (
	"bytes"
	"context"
	"testing"

	"github.com/gotd/td/tg"

	"mytgfs/internal/dirent"
	"mytgfs/internal/telegramstore"
)

type countingNodes struct {
	*fakeNodes
	fetchCalls int
	lastBatch  []int
}

func (c *countingNodes) FetchNodes(ctx context.Context, ids []int) (map[int]telegramstore.NodeInfo, error) {
	c.fetchCalls++
	c.lastBatch = append([]int(nil), ids...)
	return c.fakeNodes.FetchNodes(ctx, ids)
}

type fakeChannelDiffAPI struct {
	diff tg.UpdatesChannelDifferenceClass
}

func (f *fakeChannelDiffAPI) ChannelsGetChannels(_ context.Context, _ []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	return &tg.MessagesChats{
		Chats: []tg.ChatClass{&tg.Channel{ID: 88, AccessHash: 123}},
	}, nil
}

func (f *fakeChannelDiffAPI) UpdatesGetChannelDifference(_ context.Context, _ *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, error) {
	return f.diff, nil
}

// TestSyncChannelPreparsedNodesZeroRPCAndThumb 验证 TelegramChannelDiffer 解析出的节点直接复用，
// 零 FetchNodes RPC 且完整保留 Thumb。
func TestSyncChannelPreparsedNodesZeroRPCAndThumb(t *testing.T) {
	ctx := t.Context()
	idx := newTestIndex(t)
	thumb := []byte{0x01, 0x05, 0x06, 0x07}
	bodyNew, _ := dirent.Encode(dirent.Node{Name: "pic.jpg", Sha: "s1"})
	bodyEdit, _ := dirent.Encode(dirent.Node{Name: "edit_dir", Dir: true})

	api := &fakeChannelDiffAPI{
		diff: &tg.UpdatesChannelDifference{
			Pts:   12,
			Final: true,
			NewMessages: []tg.MessageClass{
				&tg.Message{
					ID:      10,
					Message: bodyNew,
					Media: &tg.MessageMediaDocument{
						Document: &tg.Document{
							ID:         1001,
							AccessHash: 2002,
							Size:       55,
							Thumbs: []tg.PhotoSizeClass{
								&tg.PhotoStrippedSize{Bytes: thumb},
							},
						},
					},
				},
			},
			OtherUpdates: []tg.UpdateClass{
				&tg.UpdateEditChannelMessage{
					Message: &tg.Message{
						ID:      11,
						Message: bodyEdit,
					},
				},
			},
		},
	}

	differ := &TelegramChannelDiffer{API: api, ChannelID: 88}
	st := &countingNodes{fakeNodes: newFakeNodes()}

	res, err := SyncChannel(ctx, idx, differ, st, 100)
	if err != nil {
		t.Fatalf("SyncChannel: %v", err)
	}
	if res.Pulled != 2 {
		t.Fatalf("Pulled = %d, want 2", res.Pulled)
	}
	if st.fetchCalls != 0 {
		t.Fatalf("FetchNodes calls = %d, want 0 when Difference.Nodes is populated", st.fetchCalls)
	}
	n, ok, err := idx.NodeByID(ctx, 10)
	if err != nil || !ok {
		t.Fatalf("NodeByID(10) = %v, %v", ok, err)
	}
	if len(n.Thumb) == 0 {
		t.Fatal("expected Thumb to be persisted for node 10")
	}
}

// TestSyncChannelBatchFetchEliminates2NRPC 验证 Difference.Nodes 为空时，
// N 条变更只发 1 次批量 FetchNodes，而非 2N 次单 ID RPC。
func TestSyncChannelBatchFetchEliminates2NRPC(t *testing.T) {
	ctx := t.Context()
	idx := newTestIndex(t)
	st := &countingNodes{fakeNodes: newFakeNodes()}
	for id := 2; id <= 6; id++ {
		st.put(id, "f"+string(rune('0'+id))+".txt", 0, false, int64(id), "sha")
	}
	d := &fakeDiffer{diffs: []Difference{{Pts: 20, Final: true, Changed: []int{2, 3, 4, 5, 6}}}}

	res, err := SyncChannel(ctx, idx, d, st, 100)
	if err != nil {
		t.Fatalf("SyncChannel: %v", err)
	}
	if res.Pulled != 5 {
		t.Fatalf("Pulled = %d, want 5", res.Pulled)
	}
	if st.fetchCalls != 1 {
		t.Fatalf("FetchNodes calls = %d, want 1 batch call", st.fetchCalls)
	}
	if len(st.lastBatch) != 5 {
		t.Fatalf("batch size = %d, want 5", len(st.lastBatch))
	}
}

// TestRefreshNodePreservesThumb 验证 RefreshNode 在新增与更新节点时都保留 Thumb。
func TestRefreshNodePreservesThumb(t *testing.T) {
	ctx := t.Context()
	idx := newTestIndex(t)
	st := newFakeNodes()
	thumb1 := []byte{0xFF, 0xD8, 0x01}
	thumb2 := []byte{0xFF, 0xD8, 0x02}
	st.nodes[20] = telegramstore.NodeInfo{
		MessageID: 20, Name: "v.mp4", Size: 10, Sha: "s1", Thumb: thumb1,
	}

	if _, ok, err := RefreshNode(ctx, idx, st, 20); err != nil || !ok {
		t.Fatalf("RefreshNode insert: ok=%v err=%v", ok, err)
	}
	got, ok, _ := idx.NodeByID(ctx, 20)
	if !ok || !bytes.Equal(got.Thumb, thumb1) {
		t.Fatalf("inserted Thumb = %x, want %x", got.Thumb, thumb1)
	}

	st.nodes[20] = telegramstore.NodeInfo{
		MessageID: 20, Name: "v.mp4", Size: 20, Sha: "s2", Thumb: thumb2,
	}
	if _, ok, err := RefreshNode(ctx, idx, st, 20); err != nil || !ok {
		t.Fatalf("RefreshNode update: ok=%v err=%v", ok, err)
	}
	got, ok, _ = idx.NodeByID(ctx, 20)
	if !ok || !bytes.Equal(got.Thumb, thumb2) {
		t.Fatalf("updated Thumb = %x, want %x", got.Thumb, thumb2)
	}
}
