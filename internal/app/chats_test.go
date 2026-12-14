package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

var lister = policy.Grant{Name: "lister", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats}}

func chatWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	return w
}

func TestTheChatListIsCountedAndListed(t *testing.T) {
	w := chatWorld(t)
	log := logged(w)
	page, err := w.svc.ChatList(ctx, lister, "U1", app.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Counts["user"] != 2 || page.Counts["all"] != 5 || page.Counts["unread"] != 2 {
		t.Errorf("counts: %v", page.Counts)
	}
	// The archive is left out unless asked for; pinned chats come first.
	if len(page.Chats) != 4 || page.Chats[0].Title != "Family" {
		t.Errorf("chats: %+v", page.Chats)
	}
	people, err := w.svc.ChatList(ctx, lister, "U1", app.ChatQuery{Kind: "user", Limit: 1})
	if err != nil || len(people.Chats) != 1 || people.Chats[0].Kind != "user" || people.Counts["all"] != 5 {
		t.Errorf("one person: %+v %v", people, err)
	}
	if !strings.Contains(log.String(), "chat list") || !strings.Contains(log.String(), "chats=4") || !strings.Contains(log.String(), "caller=lister") {
		t.Errorf("the log:\n%s", log.String())
	}
	for _, private := range []string{"Alice", "Family"} {
		if strings.Contains(log.String(), private) {
			t.Errorf("the log names %q", private)
		}
	}
}

func TestTheChatListNeedsItsScopeAndTheAccount(t *testing.T) {
	w := chatWorld(t)
	w.svc.Accounts[engine.Account{Tenant: "T1", User: "U3"}] = true
	g := lister
	g.Accounts = []string{"U1", "U9"}
	noScope := g
	noScope.Scopes = []string{policy.ScopeResearch, policy.ScopeJoin, policy.ScopeDeliver, policy.ScopeEvidence, policy.ScopeAccounts, policy.ScopeInteract}
	for name, c := range map[string]struct {
		g       policy.Grant
		account string
	}{
		"no chats scope": {noScope, "U1"}, "an account not listed": {g, "U3"}, "an unknown account": {g, "U9"},
	} {
		if _, err := w.svc.ChatList(ctx, c.g, c.account, app.ChatQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := w.eng.Calls["chats"]; n != 0 {
		t.Errorf("refused requests reached the engine %d times", n)
	}
	var input *app.InputError
	if _, err := w.svc.ChatList(ctx, g, "U1", app.ChatQuery{Kind: "friends"}); !errors.As(err, &input) || input.Field != "kind" {
		t.Errorf("an unknown kind: %v", err)
	}
	if _, err := w.svc.ChatList(ctx, g, "U1", app.ChatQuery{Limit: -1}); !errors.As(err, &input) || input.Field != "limit" {
		t.Errorf("a negative limit: %v", err)
	}
	w.svc.Chats = nil
	if _, err := w.svc.ChatList(ctx, g, "U1", app.ChatQuery{}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("an instance without a chat list: %v", err)
	}
}

func TestALargeLimitIsCapped(t *testing.T) {
	w := chatWorld(t)
	if _, err := w.svc.ChatList(ctx, lister, "U1", app.ChatQuery{Limit: 100000}); err != nil {
		t.Fatal(err)
	}
	if got := w.eng.LastChatQuery.Limit; got != app.MaxChatPage {
		t.Errorf("asked the engine for %d chats, want %d", got, app.MaxChatPage)
	}
	if _, err := w.svc.ChatList(ctx, lister, "U1", app.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	if got := w.eng.LastChatQuery.Limit; got != app.ChatPage {
		t.Errorf("the default asked for %d chats, want %d", got, app.ChatPage)
	}
}
