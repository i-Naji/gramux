package app_test

import (
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
)

func TestACapStopsASendAndTheSameKeyWorksLater(t *testing.T) {
	w := sendWorld(t)
	clk := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	w.svc.Caps = caps.New(w.db, func() time.Time { return clk })
	w.svc.AccountCaps = map[engine.Account]caps.Limits{{Tenant: "T1", User: "U1"}: {PerHour: 1}}
	g := app.Grant{Name: "sender", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeChats, app.ScopeSend}, SendTo: []string{"user:501"}}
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
