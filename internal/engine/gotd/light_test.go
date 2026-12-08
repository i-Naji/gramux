package gotd_test

import (
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
)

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
