package app

import (
	"context"
	"testing"

	"github.com/gotd/td/tg"

	"mytgfs/internal/index"
	"mytgfs/internal/telegramstore"
)

type thumbHookAPI struct {
	*thumbFakeAPI
	onGetMessages func()
}

func (f *thumbHookAPI) ChannelsGetMessages(ctx context.Context, req *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error) {
	if f.onGetMessages != nil {
		f.onGetMessages()
	}
	return f.thumbFakeAPI.ChannelsGetMessages(ctx, req)
}

// TestVideoThumbDoesNotOverwriteConcurrentRename verifies VideoThumb reloads NodeByID before PutNode.
func TestVideoThumbDoesNotOverwriteConcurrentRename(t *testing.T) {
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	if err := idx.PutNode(t.Context(), index.Node{
		ID: 7, ParentID: 0, Name: "v.mp4", Path: "/v.mp4", Size: 1024,
	}); err != nil {
		t.Fatalf("PutNode: %v", err)
	}

	api := &thumbHookAPI{
		thumbFakeAPI: &thumbFakeAPI{stripped: []byte{0x01, 0x0a, 0x0a, 0x00, 0x01}},
		onGetMessages: func() {
			_, _, _ = idx.MoveNode(t.Context(), 7, 0, "renamed.mp4")
		},
	}
	v := &VolumeFS{Index: idx, Store: telegramstore.New(api, 42)}
	data, _, err := v.VideoThumb(t.Context(), "/v.mp4")
	if err != nil || len(data) == 0 {
		t.Fatalf("VideoThumb: data=%d err=%v", len(data), err)
	}
	got, ok, err := idx.NodeByID(t.Context(), 7)
	if err != nil || !ok {
		t.Fatalf("NodeByID: ok=%v err=%v", ok, err)
	}
	if got.Path != "/renamed.mp4" || got.Name != "renamed.mp4" {
		t.Fatalf("concurrent rename was overwritten: got name=%q path=%q", got.Name, got.Path)
	}
	if len(got.Thumb) == 0 {
		t.Fatal("expected thumb to be persisted on renamed node")
	}
}

// TestVideoThumbDoesNotResurrectDeletedNode verifies VideoThumb does not re-insert a concurrently deleted node.
func TestVideoThumbDoesNotResurrectDeletedNode(t *testing.T) {
	idx, err := index.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	if err := idx.PutNode(t.Context(), index.Node{
		ID: 7, ParentID: 0, Name: "v.mp4", Path: "/v.mp4", Size: 1024,
	}); err != nil {
		t.Fatalf("PutNode: %v", err)
	}

	api := &thumbHookAPI{
		thumbFakeAPI: &thumbFakeAPI{stripped: []byte{0x01, 0x0a, 0x0a, 0x00, 0x01}},
		onGetMessages: func() {
			_ = idx.DeleteNode(t.Context(), 7)
		},
	}
	v := &VolumeFS{Index: idx, Store: telegramstore.New(api, 42)}
	_, _, err = v.VideoThumb(t.Context(), "/v.mp4")
	if err != nil {
		t.Fatalf("VideoThumb: %v", err)
	}
	if _, ok, err := idx.NodeByID(t.Context(), 7); err != nil || ok {
		t.Fatalf("deleted node was resurrected: ok=%v err=%v", ok, err)
	}
}
