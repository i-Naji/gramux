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

// A search for a hashtag reaches channels the account is not in. It never
// offers to pay for one.
func TestPublicPostsAreFoundByHashtag(t *testing.T) {
	l, srv := listedLane(t)
	var asked []*tg.ChannelsSearchPostsRequest
	script.Answer(srv, func(req *tg.ChannelsSearchPostsRequest) (*tg.MessagesMessagesSlice, error) {
		asked = append(asked, req)
		p := &tg.Message{ID: 40, PeerID: &tg.PeerChannel{ChannelID: 796}, Message: "#vpn works", Date: 1500, Post: true}
		q := &tg.Message{ID: 41, PeerID: &tg.PeerChannel{ChannelID: 797}, Message: "#vpn too", Date: 1400, Post: true}
		res := &tg.MessagesMessagesSlice{Count: 90, Messages: []tg.MessageClass{p, q},
			Chats: []tg.ChatClass{channel(796, "Open", "open_net", true), channel(797, "Nameless", "", true)}}
		res.SetNextRate(1399)
		return res, nil
	})
	page, err := l.Engine.SearchPosts(ctx, t1, "vpn", "", 2)
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("posts: %+v %v", page, err)
	}
	first := page.Messages[0]
	if first.Chat != "channel:796" || first.ChatTitle != "Open" || first.Link != "https://t.me/open_net/40" || first.Text != "#vpn works" {
		t.Errorf("a post: %+v", first)
	}
	if page.Messages[1].Link != "" {
		t.Errorf("a channel without a username has no public link: %+v", page.Messages[1])
	}
	if page, err = l.Engine.SearchPosts(ctx, t1, "vpn", page.Next, 2); err != nil || page.Next == "" {
		t.Fatalf("the next page: %+v %v", page, err)
	}
	for i, req := range asked {
		tag, _ := req.GetHashtag()
		if _, pays := req.GetAllowPaidStars(); pays || tag != "vpn" || req.Limit != 2 {
			t.Errorf("request %d: %+v", i, req)
		}
	}
	// The hash of a channel met in a search is known from then on.
	if in, ok := asked[1].OffsetPeer.(*tg.InputPeerChannel); !ok || in.ChannelID != 797 || in.AccessHash != 797*7+3 ||
		asked[1].OffsetRate != 1399 || asked[1].OffsetID != 41 {
		t.Errorf("the second page was asked for from %+v", asked[1])
	}
	if _, err := l.Engine.SearchPosts(ctx, t1, "vpn", "nonsense", 2); !errors.Is(err, engine.ErrUnknownCursor) {
		t.Errorf("a cursor it did not give: %v", err)
	}
}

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
