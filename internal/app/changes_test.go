package app_test

import (
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestChangesShowOnlyReadableChats(t *testing.T) {
	w := sendWorld(t)
	g := policy.Grant{Name: "watcher", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"user:501"}}
	start, err := w.svc.Changes(ctx, g, "U1", app.ChangesQuery{})
	if err != nil || start.Cursor == "" {
		t.Fatalf("start: %+v %v", start, err)
	}
	w.eng.Log.Add(
		engine.Change{Kind: engine.ChangeNew, Chat: "user:501", ChatTitle: "Alice", Message: &engine.ChatMessage{ID: 30, Text: "hi", From: "Alice"}},
		engine.Change{Kind: engine.ChangeNew, Chat: "user:502", Message: &engine.ChatMessage{ID: 31, Text: "secret"}},
		engine.Change{Kind: engine.ChangeEdit, Chat: "user:501", Message: &engine.ChatMessage{ID: 30, Text: "hi!"}},
		engine.Change{Kind: engine.ChangeDelete, IDs: []int{31}},
		engine.Change{Kind: engine.ChangeGap, Chat: "channel:7", Reason: "update_gap"},
		engine.Change{Kind: engine.ChangeGap, Reason: "too_long"},
	)
	v, err := w.svc.Changes(ctx, g, "U1", app.ChangesQuery{Cursor: start.Cursor, WaitSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range v.Changes {
		kinds = append(kinds, c.Kind+" "+c.Chat)
	}
	if len(kinds) != 3 || kinds[0] != "new user:501" || kinds[1] != "edit user:501" || kinds[2] != "gap " || v.Changes[1].Message.Text != "hi!" {
		t.Errorf("changes seen by a reader of Alice only: %q", kinds)
	}
	if again, _ := w.svc.Changes(ctx, g, "U1", app.ChangesQuery{Cursor: v.Cursor}); len(again.Changes) != 0 {
		t.Errorf("after the cursor: %+v", again)
	}
	noRead := g
	noRead.ReadChats = nil
	if _, err := w.svc.Changes(ctx, noRead, "U1", app.ChangesQuery{}); err == nil {
		t.Error("a grant reading no chats got the feed")
	}
	if _, err := w.svc.Changes(ctx, g, "U1", app.ChangesQuery{WaitSeconds: 51}); err == nil {
		t.Error("a wait over the limit accepted")
	}
}

func TestACapStopsASendAndTheSameKeyWorksLater(t *testing.T) {
	w := sendWorld(t)
	clk := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	w.svc.Caps = caps.New(w.db, func() time.Time { return clk })
	w.svc.AccountCaps = map[engine.Account]caps.Limits{{Tenant: "T1", User: "U1"}: {PerHour: 1}}
	g := policy.Grant{Name: "sender", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeSend}, SendTo: []string{"user:501"}}
	if _, err := w.svc.ChatSend(ctx, g, "U1", "user:501", app.ChatSendRequest{Text: "one", IdempotencyKey: "c1"}); err != nil {
		t.Fatal(err)
	}
	// A repeat of a key that was sent answers from the journal, uncounted.
	if again, err := w.svc.ChatSend(ctx, g, "U1", "user:501", app.ChatSendRequest{Text: "one", IdempotencyKey: "c1"}); err != nil || !again.Repeated {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	_, err := w.svc.ChatSend(ctx, g, "U1", "user:501", app.ChatSendRequest{Text: "two", IdempotencyKey: "c2"})
	p := app.Explain(err)
	if p.Code != "cap_reached" || p.RetryAfter <= 0 || !strings.Contains(p.Message, "messages_per_hour") {
		t.Fatalf("over the cap: %+v", p)
	}
	if n := w.eng.SentTo("user:501"); n != 1 {
		t.Errorf("%d sent", n)
	}
	clk = clk.Add(61 * time.Minute)
	if res, err := w.svc.ChatSend(ctx, g, "U1", "user:501", app.ChatSendRequest{Text: "two", IdempotencyKey: "c2"}); err != nil || res.MessageID == 0 {
		t.Errorf("the same key after the hour: %+v %v", res, err)
	}
	u, err := w.svc.Usage(ctx, g, "U1")
	if err != nil || len(u.Caps) != 1 || u.Caps[0].Used != 1 || u.Caps[0].Left != 0 {
		t.Errorf("usage: %+v %v", u, err)
	}
}
