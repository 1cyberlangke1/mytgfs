package sync

import (
	"context"
	"testing"

	"github.com/gotd/td/tg"

	"mytgfs/internal/dirent"
)

type fakeHistoryAPI struct {
	pages map[int][]tg.MessageClass
}

func (f *fakeHistoryAPI) ChannelsGetChannels(_ context.Context, _ []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	return &tg.MessagesChats{
		Chats: []tg.ChatClass{&tg.Channel{ID: 77, AccessHash: 99}},
	}, nil
}

func (f *fakeHistoryAPI) MessagesGetHistory(_ context.Context, req *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	return &tg.MessagesChannelMessages{
		Messages: f.pages[req.OffsetID],
	}, nil
}

func TestAllNodesTrailingServiceMessageContinues(t *testing.T) {
	body1, _ := dirent.Encode(dirent.Node{Name: "dir1", Dir: true})
	body2, _ := dirent.Encode(dirent.Node{Name: "dir2", Dir: true})

	h := &TelegramHistory{
		ChannelID: 77,
		API: &fakeHistoryAPI{
			pages: map[int][]tg.MessageClass{
				0: {
					&tg.Message{ID: 100, Message: body1},
					&tg.MessageService{ID: 50},
				},
				50: {
					&tg.Message{ID: 40, Message: body2},
					&tg.MessageService{ID: 30},
					&tg.MessageEmpty{ID: 0},
				},
				30: {},
			},
		},
	}

	nodes, err := h.AllNodes(t.Context())
	if err != nil {
		t.Fatalf("AllNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2 (service message at page tail must not truncate)", len(nodes))
	}
	if nodes[0].MessageID != 100 || nodes[1].MessageID != 40 {
		t.Fatalf("unexpected nodes: %+v", nodes)
	}
}
