package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
)

var finder = policy.Grant{Name: "finder", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeContacts}}

func TestContactsNeedTheContactsScope(t *testing.T) {
	w := newWorld(t)
	w.svc.Chats = w.eng
	view, err := w.svc.ContactList(ctx, finder, "U1")
	if err != nil || len(view.Contacts) != 2 || view.Contacts[0].Name != "Alice" {
		t.Fatalf("contacts: %+v %v", view, err)
	}
	noScope := finder
	noScope.Scopes = []string{policy.ScopeChats, policy.ScopeRead}
	if _, err := w.svc.ContactList(ctx, noScope, "U1"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("without the contacts scope: %v", err)
	}
	w.svc.Chats = nil
	if _, err := w.svc.ContactList(ctx, finder, "U1"); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without a directory: %v", err)
	}
}

func TestChatsAreFoundAndNamesResolvedWithTheChatsScope(t *testing.T) {
	w := newWorld(t)
	w.svc.Chats = w.eng
	found, err := w.svc.FindChats(ctx, finder, "U1", app.FindQuery{Text: "a"})
	if err != nil || len(found.Chats) == 0 || w.eng.LastFind != 20 {
		t.Fatalf("find: %+v %v, limit %d", found, err, w.eng.LastFind)
	}
	if _, err := w.svc.FindChats(ctx, finder, "U1", app.FindQuery{Text: "a", Limit: 500}); err != nil || w.eng.LastFind != app.MaxFound {
		t.Errorf("a limit over the cap: %v, %d", err, w.eng.LastFind)
	}
	got, err := w.svc.ResolveName(ctx, finder, "U1", "@news_channel")
	if err != nil || got.Kind != "channel" || got.InList {
		t.Fatalf("resolve: %+v %v", got, err)
	}
	if _, err := w.svc.ResolveName(ctx, finder, "U1", "@nobody_here"); app.Code(err) != "not_found" {
		t.Errorf("a name no one has: %v", err)
	}
	var input *app.InputError
	for name, c := range map[string]struct {
		field string
		run   func() error
	}{
		"no words": {"q", func() error { _, err := w.svc.FindChats(ctx, finder, "U1", app.FindQuery{Text: " "}); return err }},
		"long words": {"q", func() error {
			_, err := w.svc.FindChats(ctx, finder, "U1", app.FindQuery{Text: strings.Repeat("a", 65)})
			return err
		}},
		"a negative limit": {"limit", func() error {
			_, err := w.svc.FindChats(ctx, finder, "U1", app.FindQuery{Text: "a", Limit: -1})
			return err
		}},
		"a bad username":   {"username", func() error { _, err := w.svc.ResolveName(ctx, finder, "U1", "@a b"); return err }},
		"a short username": {"username", func() error { _, err := w.svc.ResolveName(ctx, finder, "U1", "abc"); return err }},
	} {
		if err := c.run(); !errors.As(err, &input) || input.Field != c.field {
			t.Errorf("%s: %v", name, err)
		}
	}
	noScope := finder
	noScope.Scopes = []string{policy.ScopeContacts}
	if _, err := w.svc.FindChats(ctx, noScope, "U1", app.FindQuery{Text: "a"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("find without the chats scope: %v", err)
	}
	if _, err := w.svc.ResolveName(ctx, noScope, "U1", "alice"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("resolve without the chats scope: %v", err)
	}
}
