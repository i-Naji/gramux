package gotd_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/testkit"
)

// lightLane is an account that only runs functions: no update loop, no
// stored chat list.
func lightLane(t *testing.T) (*script.Lane, *script.Server) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Client(t1).Light = true
	return l, l.Servers[t1]
}

// A light account finds a chat with one request, when a call first needs
// one, and needs none for the chats it has met.
func TestALightAccountLooksChatsUpWhenNeeded(t *testing.T) {
	l, srv := lightLane(t)
	srv.DialogPage = 2 // the whole list would take several pages
	asked := func() int { return srv.Calls()["dialogs"] }
	if _, err := l.Engine.SendTo(ctx, t1, "user:501", 1, "hi", engine.SendOptions{}); err != nil || asked() != 1 {
		t.Fatalf("a first send: %v after %d requests for the list", err, asked())
	}
	if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{})); err != nil || asked() != 1 {
		t.Errorf("a chat it has met: %v, %d requests", err, asked())
	}
	// A chat that is not among the newest is not looked for again and again.
	for range 3 {
		if _, err := shown(l.Engine.ChatHistory(ctx, t1, "user:999", engine.HistoryQuery{})); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("a chat it does not know: %v", err)
		}
	}
	if asked() > 2 {
		t.Errorf("%d requests for the list", asked())
	}
}

// Its chat list is one request, and says that it is not the whole list.
func TestALightAccountListsItsNewestChats(t *testing.T) {
	l, srv := lightLane(t)
	page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{})
	if err != nil || !page.Partial || len(page.Chats) < 4 || srv.Calls()["dialogs"] != 1 {
		t.Fatalf("list: %+v %v, %d requests", page, err, srv.Calls()["dialogs"])
	}
	if got := titles(page); got["Alice"].Unread != 2 || got["Old news"].ID != "" {
		t.Errorf("chats: %+v", got)
	}
	unread, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Unread: true, Kind: "user"})
	if err != nil || len(unread.Chats) != 1 || unread.Chats[0].Title != "Alice" {
		t.Errorf("people with unread messages: %+v %v", unread.Chats, err)
	}
	all, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil || !titles(all)["Old news"].Archived {
		t.Errorf("with the archive: %+v %v", all.Chats, err)
	}
	// What was listed can be marked and organised.
	if err := l.Engine.MarkRead(ctx, t1, "user:501", 0); err != nil {
		t.Errorf("marking: %v", err)
	}
}

// Without updates a wait looks at the chat by itself, often; and a wait on
// every chat, which hears only updates, is refused instead of hearing
// nothing.
func TestALightAccountWaitsByLooking(t *testing.T) {
	l, srv := lightLane(t)
	changes, stop, err := l.Engine.WatchBot(ctx, t1, "@shop_bot")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-changes:
		case <-time.After(3 * time.Second):
			t.Fatal("no look at the bot's chat within three seconds")
		}
	}
	stop()
	time.AfterFunc(500*time.Millisecond, func() { srv.Say(501, "news") })
	began := time.Now()
	ms, _, err := l.Engine.WaitMessages(ctx, t1, "user:501", 0, 8*time.Second)
	if err != nil || len(ms) != 1 || time.Since(began) > 5*time.Second {
		t.Errorf("a wait for a message: %+v %v after %s", ms, err, time.Since(began))
	}
	if _, err := l.Engine.WaitAny(ctx, t1, func(string) bool { return true }, time.Second); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a wait on every chat: %v", err)
	}
}

// Connected, a light account asks Telegram for nothing until it is used.
func TestALightConnectionStartsNothing(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	script.Answer(srv, func(*tg.UpdatesGetStateRequest) (*tg.UpdatesState, error) {
		t.Error("a light connection asked for the update state")
		return &tg.UpdatesState{Pts: 1, Date: 1}, nil
	})
	live := &gotd.Live{Store: l.Store, Mirror: l.Mirror, Engine: gotd.New(), Now: time.Now, Chats: chats.New(l.DB, time.Now), Light: map[engine.Account]bool{t1: true}}
	running, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- live.Serve(running, t1, &scriptedConn{srv: srv, signedIn: true}) }()
	testkit.Eventually(t, "the account became usable", func() bool {
		_, err := live.Engine.ResolveName(ctx, t1, "alice")
		return err == nil
	})
	// It knows itself from connecting, so its own chat needs no looking up.
	script.Answer(srv, func(req *tg.MessagesSendMessageRequest) (*tg.Updates, error) {
		if me, ok := req.Peer.(*tg.InputPeerUser); !ok || me.UserID != 1 || me.AccessHash != 77 {
			t.Errorf("sent to %+v", req.Peer)
		}
		return delivers(req.RandomID, 5), nil
	})
	if id, err := live.Engine.SendTo(ctx, t1, "user:1", 1, "hello", engine.SendOptions{}); err != nil || id != 5 {
		t.Errorf("sent to itself as %d: %v", id, err)
	}
	if n := srv.Calls()["dialogs"]; n != 0 {
		t.Errorf("%d requests for the chat list", n)
	}
	cancel()
	<-done
	// An authorization that has ended cannot be signed in here: the app it
	// belongs to has to.
	if err := live.Serve(ctx, t1, &scriptedConn{srv: srv}); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("an authorization that has ended: %v", err)
	}
}

// The same person's normal account in the same database shares the keys to
// chats with the light one, and keeps its chat list to itself.
func TestALightAccountLeavesTheOthersListAlone(t *testing.T) {
	l, srv := listedLane(t)
	normal := l.Client(t1)
	light := &gotd.Client{Account: engine.Account{Tenant: "T1", User: "light"}, UserID: normal.UserID, API: normal.API, Store: l.Store, Chats: normal.Chats, Light: true}
	l.Engine.Add(light)
	loads := srv.Calls()["dialogs"]
	if _, err := shown(l.Engine.ChatHistory(ctx, light.Account, "user:501", engine.HistoryQuery{})); err != nil || srv.Calls()["dialogs"] != loads {
		t.Errorf("a chat the normal account knows: %v, %d more looks at the list", err, srv.Calls()["dialogs"]-loads)
	}
	before, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	said := srv.Say(502, "new, and not yet told by an update")
	if page, err := l.Engine.Chats(ctx, light.Account, engine.ChatQuery{}); err != nil || titles(page)["Bob"].LastMessageID != said {
		t.Fatalf("the light account's list: %+v %v", titles(page)["Bob"], err)
	}
	after, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
	if err != nil || titles(after)["Bob"] != titles(before)["Bob"] {
		t.Errorf("the normal account's list went from %+v to %+v: %v", titles(before)["Bob"], titles(after)["Bob"], err)
	}
}
