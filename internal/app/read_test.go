package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

var reader = policy.Grant{Name: "reader", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeRead}, ReadChats: []string{"user:501"}}

func readWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	return w
}

func TestAListedChatIsRead(t *testing.T) {
	w := readWorld(t)
	log := logged(w)
	view, err := w.svc.ChatRead(ctx, reader, "U1", "user:501", app.HistoryQuery{})
	if err != nil || len(view.Messages) == 0 || view.Chat != "user:501" {
		t.Fatalf("read: %+v %v", view, err)
	}
	if view.OldestID != view.Messages[0].ID {
		t.Errorf("oldest_id %d, first message %d", view.OldestID, view.Messages[0].ID)
	}
	if !strings.Contains(log.String(), "chat read") || !strings.Contains(log.String(), "chat=user:501") {
		t.Errorf("the log:\n%s", log.String())
	}
	if strings.Contains(log.String(), view.Messages[0].Text) {
		t.Error("the log holds message text")
	}
}

func TestReadingNeedsTheScopeTheAccountAndTheChatOnTheList(t *testing.T) {
	w := readWorld(t)
	w.svc.Accounts[engine.Account{Tenant: "T1", User: "U3"}] = true
	g := reader
	g.Accounts = []string{"U1", "U9"}
	noScope := g
	noScope.Scopes = []string{policy.ScopeChats, policy.ScopeResearch, policy.ScopeEvidence, policy.ScopeInteract}
	for name, c := range map[string]struct {
		g             policy.Grant
		account, chat string
	}{
		"no read scope":         {noScope, "U1", "user:501"},
		"a chat not listed":     {g, "U1", "user:502"},
		"an account not listed": {g, "U3", "user:501"},
		"an unknown account":    {g, "U9", "user:501"},
	} {
		if _, err := w.svc.ChatRead(ctx, c.g, c.account, c.chat, app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	any := g
	any.ReadChats = []string{"*"}
	if _, err := w.svc.ChatRead(ctx, any, "U1", "user:502", app.HistoryQuery{}); err != nil {
		t.Errorf("a grant for any chat: %v", err)
	}
	var input *app.InputError
	for field, q := range map[string]app.HistoryQuery{"before_id": {BeforeID: -1}, "after_id": {AfterID: -2}, "limit": {Limit: -3}} {
		if _, err := w.svc.ChatRead(ctx, any, "U1", "user:501", q); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := w.svc.ChatRead(ctx, any, "U1", "friends", app.HistoryQuery{}); !errors.As(err, &input) || input.Field != "chat" {
		t.Errorf("a chat id that is no id: %v", err)
	}
	w.svc.Chats = nil
	if _, err := w.svc.ChatRead(ctx, any, "U1", "user:501", app.HistoryQuery{}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without a reader: %v", err)
	}
}

func TestAReadIsCappedAtOneHundredMessages(t *testing.T) {
	w := readWorld(t)
	w.eng.LongHistory(300)
	v, err := w.svc.ChatRead(ctx, reader, "U1", "user:501", app.HistoryQuery{Limit: 5000})
	if err != nil || len(v.Messages) != app.MaxHistoryPage || !v.More {
		t.Errorf("%d messages, more %v, %v", len(v.Messages), v.More, err)
	}
}
