package gotd_test

import (
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

// lightLane is an account that only runs functions: no update loop, no
// stored chat list.
func lightLane(t *testing.T) (*script.Lane, *script.Server) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Client(t1).Light = true
	return l, l.Servers[t1]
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

// The same person's normal account in the same database shares the keys to
// chats with the light one, and keeps its chat list to itself.
func TestALightAccountLeavesTheOthersListAlone(t *testing.T) {
	l, srv := listedLane(t)
	normal := l.Client(t1)
	light := &gotd.Client{Account: engine.Account{Tenant: "T1", User: "light"}, UserID: normal.UserID, API: normal.API, Store: l.Store, Chats: normal.Chats, Light: true}
	l.Engine.Add(light)
	loads := srv.Calls()["dialogs"]
	if _, err := l.Engine.ChatHistory(ctx, light.Account, "user:501", engine.HistoryQuery{}); err != nil || srv.Calls()["dialogs"] != loads {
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
