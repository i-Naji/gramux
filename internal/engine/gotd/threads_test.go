package gotd_test

import (
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func channel(id int64, title, username string, broadcast bool) *tg.Channel {
	ch := &tg.Channel{ID: id, Title: title, Broadcast: broadcast, Megagroup: !broadcast, Photo: &tg.ChatPhotoEmpty{}}
	ch.SetAccessHash(id*7 + 3)
	if username != "" {
		ch.SetUsername(username)
	}
	return ch
}

func person(id int64, name string) *tg.User {
	u := &tg.User{ID: id, FirstName: name}
	u.SetAccessHash(id*7 + 3)
	return u
}

func post(channelID int64, id int, from int64, text string) *tg.Message {
	m := &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: channelID}, Message: text, Date: 1000 + id}
	m.SetFromID(&tg.PeerUser{UserID: from})
	return m
}

// The comments under a channel's post are in its discussion group, and the
// answer says so: that is where one would reply.
func TestTheCommentsUnderAPostAreRead(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(req *tg.MessagesGetRepliesRequest) (*tg.MessagesChannelMessages, error) {
		if in, ok := req.Peer.(*tg.InputPeerChannel); !ok || in.ChannelID != 702 || req.MsgID != 11 ||
			req.OffsetID != 60 || req.MinID != 40 || req.Limit != 30 {
			t.Errorf("asked for %+v", req)
		}
		return &tg.MessagesChannelMessages{Count: 12, Messages: []tg.MessageClass{post(790, 52, 501, "agreed"), post(790, 51, 502, "nice")},
			Chats: []tg.ChatClass{channel(790, "Old news chat", "", false)}, Users: []tg.UserClass{person(501, "Alice"), person(502, "Bob")}}, nil
	})
	got, err := l.Engine.Thread(ctx, t1, "channel:702", 11, engine.HistoryQuery{BeforeID: 60, AfterID: 40, Limit: 30})
	if err != nil {
		t.Fatal(err)
	}
	if got.Chat != "channel:790" || got.Count != 12 || len(got.Messages) != 2 || got.Messages[0].ID != 51 ||
		got.Messages[0].From != "Bob" || got.Messages[1].Text != "agreed" {
		t.Errorf("comments: %+v", got)
	}
	// Nothing said yet.
	script.Answer(srv, func(*tg.MessagesGetRepliesRequest) (*tg.MessagesChannelMessages, error) {
		return &tg.MessagesChannelMessages{}, nil
	})
	if got, err := l.Engine.Thread(ctx, t1, "channel:702", 11, engine.HistoryQuery{}); err != nil || got.Chat != "channel:702" || got.Messages == nil || len(got.Messages) != 0 {
		t.Errorf("a post without comments: %+v %v", got, err)
	}
	script.Answer(srv, func(*tg.MessagesGetRepliesRequest) (*tg.MessagesChannelMessages, error) {
		return nil, script.Refusal(400, "MSG_ID_INVALID")
	})
	// Telegram says the same of a post that takes no comments and of one that
	// is not there.
	if got, err := l.Engine.Thread(ctx, t1, "channel:702", 11, engine.HistoryQuery{}); err != nil || got.Messages == nil || len(got.Messages) != 0 {
		t.Errorf("a post that takes no comments: %+v %v", got, err)
	}
	if _, err := l.Engine.Thread(ctx, t1, "channel:702", 999, engine.HistoryQuery{}); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a post that is not there: %v", err)
	}
}

// A forum's topics come page by page. Telegram goes on from the date, the
// message and the topic a page ended with; a page that ends where it began
// is the last.
func TestAForumsTopicsAreListed(t *testing.T) {
	l, srv := listedLane(t)
	topic := func(id, top, unread int, title string) *tg.ForumTopic {
		return &tg.ForumTopic{ID: id, TopMessage: top, Title: title, UnreadCount: unread, ReadInboxMaxID: top - unread,
			Peer: &tg.PeerChannel{ChannelID: 701}, FromID: &tg.PeerUser{UserID: 501}}
	}
	var asked []*tg.MessagesGetForumTopicsRequest
	script.Answer(srv, func(req *tg.MessagesGetForumTopicsRequest) (*tg.MessagesForumTopics, error) {
		asked = append(asked, req)
		res := &tg.MessagesForumTopics{Count: 3}
		switch req.OffsetTopic {
		case 0:
			first := topic(9, 80, 2, "Plans")
			first.Pinned, first.UnreadMentionsCount = true, 1
			res.Topics = []tg.ForumTopicClass{first, topic(5, 70, 0, "Help")}
			res.Messages = []tg.MessageClass{post(701, 80, 501, "new plan"), post(701, 70, 502, "help me")}
		case 5:
			general := topic(1, 60, 0, "General")
			general.Closed = true
			res.Topics = []tg.ForumTopicClass{&tg.ForumTopicDeleted{ID: 4}, general}
			res.Messages = []tg.MessageClass{post(701, 60, 501, "hi")}
		default:
			res.Topics = []tg.ForumTopicClass{topic(1, 60, 0, "General")}
			res.Messages = []tg.MessageClass{post(701, 60, 501, "hi")}
		}
		return res, nil
	})
	page, err := l.Engine.Topics(ctx, t1, "channel:701", "", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := engine.Topic{ID: 9, Title: "Plans", Unread: 2, Mentions: 1, LastMessageID: 80, LastReadID: 78, LastDate: time.Unix(1080, 0).UTC(), Pinned: true}
	if len(page.Topics) != 2 || page.Topics[0] != want || page.Count != 3 || page.Next == "" {
		t.Fatalf("first page: %+v", page)
	}
	page, err = l.Engine.Topics(ctx, t1, "channel:701", "", page.Next, 2)
	if err != nil || len(page.Topics) != 1 || page.Topics[0].Title != "General" || !page.Topics[0].Closed || page.Next == "" {
		t.Fatalf("second page, with a deleted topic: %+v %v", page, err)
	}
	if req := asked[1]; req.OffsetDate != 1070 || req.OffsetID != 70 || req.OffsetTopic != 5 || req.Limit != 2 {
		t.Errorf("the second page was asked for from %+v", req)
	}
	if page, err = l.Engine.Topics(ctx, t1, "channel:701", "", page.Next, 2); err != nil || page.Next != "" {
		t.Errorf("a page that ends where it began: %+v %v", page, err)
	}
	if _, err := l.Engine.Topics(ctx, t1, "channel:701", "pla", "", 2); err != nil || asked[3].Q != "pla" {
		t.Errorf("a search by title: %+v %v", asked[len(asked)-1], err)
	}
	for _, cursor := range []string{"x", "1/2", "0/1/2", "1/x/2", "1/2/3/4"} {
		if _, err := l.Engine.Topics(ctx, t1, "channel:701", "", cursor, 2); !errors.Is(err, engine.ErrUnknownCursor) {
			t.Errorf("cursor %q: %v", cursor, err)
		}
	}
	// What Telegram answers for a group without topics, and for a channel.
	for _, refused := range []string{"CHANNEL_FORUM_MISSING", "CHANNEL_INVALID"} {
		script.Answer(srv, func(*tg.MessagesGetForumTopicsRequest) (*tg.MessagesForumTopics, error) {
			return nil, script.Refusal(400, refused)
		})
		if _, err := l.Engine.Topics(ctx, t1, "channel:701", "", "", 2); !errors.Is(err, engine.ErrRejected) {
			t.Errorf("a chat without topics, %s: %v", refused, err)
		}
	}
}

func TestATopicIsMarkedRead(t *testing.T) {
	l, srv := listedLane(t)
	marked := 0
	script.Answer(srv, func(req *tg.MessagesReadDiscussionRequest) (*tg.BoolTrue, error) {
		if in, ok := req.Peer.(*tg.InputPeerChannel); !ok || in.ChannelID != 701 || req.MsgID != 9 || req.ReadMaxID != 80 {
			t.Errorf("marked %+v", req)
		}
		marked++
		return &tg.BoolTrue{}, nil
	})
	if err := l.Engine.MarkTopicRead(ctx, t1, "channel:701", 9, 80); err != nil || marked != 1 {
		t.Errorf("marked %d times: %v", marked, err)
	}
}
