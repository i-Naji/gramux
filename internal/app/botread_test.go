package app_test

import (
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

var botReader = policy.Grant{Name: "botreader", Tenant: "T1", Accounts: []string{"U1"},
	Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{policy.Me, "chat:601"}}

func TestABotReadsWhatItReceivedWithItsCoverage(t *testing.T) {
	w := newWorld(t)
	w.svc.Chats = w.eng
	u1 := engine.Account{Tenant: "T1", User: "U1"}
	store := botstore.New(w.db, w.clk.Now)
	w.svc.Bots, w.svc.BotStore = map[engine.Account]bool{u1: true}, store
	now := w.clk.Now()
	if err := store.Keep(ctx, u1, []botstore.Incoming{
		{Chat: "user:42", Kind: "user", Title: "Sam", Msg: engine.ChatMessage{ID: 1, Date: now, Text: "summarize the group", FromID: "user:42"}},
		{Chat: "chat:601", Kind: "group", Title: "Family", Msg: engine.ChatMessage{ID: 7, Date: now, Text: "dinner at 8", From: "Bob"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T1', 'U1', 42, 1)`); err != nil {
		t.Fatal(err)
	}
	// me is the owner's chat with the bot.
	me, err := w.svc.ResolveChat(ctx, botReader, "U1", policy.Me)
	if err != nil || me != "user:42" {
		t.Fatalf("me: %q %v", me, err)
	}
	v, err := w.svc.ChatRead(ctx, botReader, "U1", me, app.HistoryQuery{})
	if err != nil || len(v.Messages) != 1 || v.Messages[0].Text != "summarize the group" || v.Kept == nil || !v.Kept.Since.Equal(now.Truncate(time.Second)) {
		t.Fatalf("read me: %+v %v", v, err)
	}
	if v, err := w.svc.ChatRead(ctx, botReader, "U1", "chat:601", app.HistoryQuery{Since: now.Add(-time.Hour)}); err != nil || len(v.Messages) != 1 || v.Kept == nil || !v.Window.Complete {
		t.Errorf("windowed read of the group: %+v %v", v, err)
	}
	page, err := w.svc.ChatList(ctx, botReader, "U1", app.ChatQuery{})
	if err != nil || len(page.Chats) != 2 {
		t.Errorf("chats the bot saw: %+v %v", page.Chats, err)
	}
	// Not yet for bots: a clear refusal.
	if _, err := w.svc.Inbox(ctx, botReader, "U1", app.InboxQuery{}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("inbox on a bot: %v", err)
	}
	// Without a paired owner, me says how to pair.
	w.db.Exec(`DELETE FROM bot_owner`)
	fresh := botReader
	fresh.Name = "fresh"
	if _, err := w.svc.ResolveChat(ctx, fresh, "U1", policy.Me); err == nil {
		t.Error("me without an owner")
	}
}
