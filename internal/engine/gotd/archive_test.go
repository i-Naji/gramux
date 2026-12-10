package gotd_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

// Saved Messages is kept in parts, by the chat each was saved from.
func TestSavedMessagesAreReadByTheirOrigin(t *testing.T) {
	l, srv := listedLane(t)
	me := "user:1"
	srv.SavedForward(1, "kept")
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Refresh: true}); err != nil {
		t.Fatal(err)
	}
	saved := func(id int, text string) *tg.Message {
		return &tg.Message{ID: id, PeerID: &tg.PeerUser{UserID: 1}, Message: text, Date: 1000 + id, Out: true}
	}
	var lists []*tg.MessagesGetSavedDialogsRequest
	script.Answer(srv, func(req *tg.MessagesGetSavedDialogsRequest) (*tg.MessagesSavedDialogsSlice, error) {
		lists = append(lists, req)
		return &tg.MessagesSavedDialogsSlice{Count: 5, Dialogs: []tg.SavedDialogClass{
			&tg.SavedDialog{Pinned: true, Peer: &tg.PeerUser{UserID: 1}, TopMessage: 90},
			&tg.SavedDialog{Peer: &tg.PeerChannel{ChannelID: 798}, TopMessage: 80},
		}, Messages: []tg.MessageClass{saved(90, "note"), saved(80, "a post")},
			Users: []tg.UserClass{&tg.User{ID: 1, Self: true, FirstName: "Me"}}, Chats: []tg.ChatClass{channel(798, "Recipes", "", true)}}, nil
	})
	page, err := l.Engine.SavedChats(ctx, t1, me, "", 2)
	want := []engine.SavedChat{{ID: me, Title: "Me", LastMessageID: 90, LastDate: time.Unix(1090, 0).UTC(), Pinned: true},
		{ID: "channel:798", Title: "Recipes", LastMessageID: 80, LastDate: time.Unix(1080, 0).UTC()}}
	if err != nil || !reflect.DeepEqual(page.Chats, want) || page.Next == "" {
		t.Fatalf("saved chats: %+v %v", page, err)
	}
	if page, err = l.Engine.SavedChats(ctx, t1, me, page.Next, 2); err != nil || page.Next != "" {
		t.Errorf("a page that ends where it began: %+v %v", page, err)
	}
	if in, ok := lists[1].OffsetPeer.(*tg.InputPeerChannel); !ok || in.ChannelID != 798 || lists[1].OffsetID != 80 || lists[1].OffsetDate != 1080 {
		t.Errorf("the second page was asked for from %+v", lists[1])
	}
	script.Answer(srv, func(req *tg.MessagesGetSavedHistoryRequest) (*tg.MessagesMessagesSlice, error) {
		if in, ok := req.Peer.(*tg.InputPeerChannel); !ok || in.ChannelID != 798 || in.AccessHash != 798*7+3 || req.OffsetID != 85 || req.Limit != 20 {
			t.Errorf("read %+v", req)
		}
		return &tg.MessagesMessagesSlice{Count: 2, Messages: []tg.MessageClass{saved(80, "a post"), saved(70, "older")}}, nil
	})
	got, err := l.Engine.SavedHistory(ctx, t1, me, "channel:798", engine.HistoryQuery{BeforeID: 85, Limit: 20})
	if err != nil || len(got) != 2 || got[0].ID != 70 || got[1].Text != "a post" {
		t.Errorf("saved from a channel: %+v %v", got, err)
	}
	if _, err := l.Engine.SavedHistory(ctx, t1, me, "channel:555", engine.HistoryQuery{}); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a chat nothing was saved from: %v", err)
	}
	// Only the account's own chat has such parts.
	if _, err := l.Engine.SavedChats(ctx, t1, "user:501", "", 2); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("the parts of another chat: %v", err)
	}
	if _, err := l.Engine.SavedHistory(ctx, t1, "user:501", "channel:798", engine.HistoryQuery{}); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a part of another chat: %v", err)
	}
}
