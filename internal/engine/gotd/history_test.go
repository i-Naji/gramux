package gotd_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

// A chat of the list is read from Telegram when asked, page by page, and
// nothing of it is kept.
func TestAChatOfTheListIsReadOnDemand(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	srv.GiveHistory(501, 30) // Alice: 30 messages, with a photo and a voice note
	page, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 10}))
	if err != nil || len(page) != 10 {
		t.Fatalf("newest ten: %d %v", len(page), err)
	}
	if page[0].ID >= page[9].ID {
		t.Errorf("not oldest first: %d .. %d", page[0].ID, page[9].ID)
	}
	older, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{BeforeID: page[0].ID, Limit: 10}))
	if err != nil || len(older) != 10 || older[9].ID >= page[0].ID {
		t.Fatalf("the ten before: %d %v", len(older), err)
	}
	kinds := map[string]bool{}
	from := map[string]bool{}
	for _, m := range append(older, page...) {
		kinds[m.Media] = true
		if !m.Out {
			from[m.From] = true
		}
	}
	if !kinds["photo"] || !kinds["voice"] {
		t.Errorf("media named: %v", kinds)
	}
	if !from["Alice"] {
		t.Errorf("senders named: %v", from)
	}
	// Reading marks nothing as read.
	if n := srv.Calls()["read_history"]; n != 0 {
		t.Errorf("reading sent %d read receipts", n)
	}
	// A group names each sender.
	srv.GiveHistory(601, 4)
	group, err := shown(l.Engine.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{}))
	if err != nil || len(group) != 4 || group[0].From == "" {
		t.Errorf("the group: %+v %v", group, err)
	}
}

func TestAChatNotInTheListIsNotRead(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"user:999", "channel:5", "chat:999", "nonsense", "user:-1"} {
		if _, err := shown(l.Engine.ChatHistory(ctx, t1, id, engine.HistoryQuery{})); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestForwardBurst(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "burst.db"))
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	l.Servers[t1].GiveHistory(501, 250)
	after := 1
	for _, want := range []int{100, 100, 50, 0} {
		page, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{AfterID: after, Limit: 100}))
		if err != nil || len(page) != want {
			t.Fatalf("after %d got %d want %d: %v", after, len(page), want, err)
		}
		for _, msg := range page {
			if msg.ID <= after {
				t.Fatal(msg.ID)
			}
			after = msg.ID
		}
	}
}

// A page names senders by id as well as by name, previews the messages it
// answers that are not on it, and marks the ones that mention the account.
func TestAPageCarriesWhatASummaryNeeds(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	srv.GiveHistory(601, 4)
	srv.GiveReplies(601, 3)
	page, err := shown(l.Engine.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{Limit: 3}))
	if err != nil || len(page) != 3 {
		t.Fatalf("page: %d %v", len(page), err)
	}
	for _, m := range page {
		if m.FromID != "user:502" || m.ReplyPreview != "message 0" {
			t.Errorf("message %d: from_id %q preview %q", m.ID, m.FromID, m.ReplyPreview)
		}
	}
	if !page[2].MentionsMe || page[0].MentionsMe {
		t.Errorf("mentions: %v %v", page[0].MentionsMe, page[2].MentionsMe)
	}
	// The whole history has the replied-to message on the page: no preview.
	all, err := shown(l.Engine.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{Limit: 20}))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.ReplyPreview != "" {
			t.Errorf("message %d previews a message on the page", m.ID)
		}
	}
	// A failed lookup leaves the page without previews rather than failing it.
	srv.FailNextGetMessages()
	again, err := shown(l.Engine.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{Limit: 3}))
	if err != nil || len(again) != 3 {
		t.Fatalf("page with a failed preview lookup: %d %v", len(again), err)
	}
}

// A reply can quote a message of another chat. Its number means another message
// here, and the other chat may be one that the caller is not to read.
func TestAReplyToAnotherChatIsNotPreviewed(t *testing.T) {
	l, srv := listedLane(t)
	say := func(id int, chat tg.PeerClass, text string) *tg.Message {
		return &tg.Message{ID: id, PeerID: chat, Message: text, Date: 1000 + id}
	}
	alice, group := &tg.PeerUser{UserID: 501}, &tg.PeerChat{ChatID: 601}
	quotes := say(21, alice, "look at this")
	quotes.SetReplyTo(func() *tg.MessageReplyHeader {
		h := &tg.MessageReplyHeader{ReplyToMsgID: 9}
		h.SetReplyToPeerID(&tg.PeerChannel{ChannelID: 702})
		return h
	}())
	answers := say(22, alice, "yes")
	answers.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: 10})
	strays := say(23, alice, "no")
	strays.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: 11})
	script.Answer(srv, func(*tg.MessagesGetHistoryRequest) (*tg.MessagesMessages, error) {
		return &tg.MessagesMessages{Messages: []tg.MessageClass{strays, answers, quotes}}, nil
	})
	script.Answer(srv, func(req *tg.MessagesGetMessagesRequest) (*tg.MessagesMessages, error) {
		return &tg.MessagesMessages{Messages: []tg.MessageClass{say(9, group, "a secret"), say(10, alice, "are you in?"), say(11, group, "another secret")}}, nil
	})
	page, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 3}))
	if err != nil || len(page) != 3 {
		t.Fatalf("page: %+v %v", page, err)
	}
	for i, want := range []engine.ChatMessage{{}, {ReplyTo: 10, ReplyPreview: "are you in?"}, {ReplyTo: 11}} {
		if page[i].ReplyTo != want.ReplyTo || page[i].ReplyPreview != want.ReplyPreview {
			t.Errorf("message %d: answers %d %q, want %d %q", page[i].ID, page[i].ReplyTo, page[i].ReplyPreview, want.ReplyTo, want.ReplyPreview)
		}
	}
}

// shown are the messages of a page.
func shown(p engine.HistoryPage, err error) ([]engine.ChatMessage, error) { return p.Messages, err }
