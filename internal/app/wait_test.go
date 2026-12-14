package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestAWaitReturnsWhatCameAfterTheGivenMessage(t *testing.T) {
	w := newWorld(t)
	w.svc.Chats = w.eng
	view, err := w.svc.ChatWait(ctx, reader, "U1", "user:501", app.WaitQuery{AfterID: 10})
	if err != nil || len(view.Messages) != 2 || view.NewestID != 12 || view.TimedOut || view.Chat != "user:501" {
		t.Fatalf("wait: %+v %v", view, err)
	}
	if w.eng.LastWait != app.DefaultChatWait*time.Second {
		t.Errorf("waited %s by default, want %ds", w.eng.LastWait, app.DefaultChatWait)
	}
	quiet, err := w.svc.ChatWait(ctx, reader, "U1", "user:501", app.WaitQuery{AfterID: 12, WaitSeconds: 5000})
	if err != nil || len(quiet.Messages) != 0 || !quiet.TimedOut || quiet.NewestID != 12 {
		t.Fatalf("a quiet chat: %+v %v", quiet, err)
	}
	if w.eng.LastWait != app.MaxChatWait*time.Second {
		t.Errorf("waited %s, want the cap of %ds", w.eng.LastWait, app.MaxChatWait)
	}
}

func TestWaitingNeedsTheReadScopeAndTheChatOnTheList(t *testing.T) {
	w := newWorld(t)
	w.svc.Chats = w.eng
	noScope := reader
	noScope.Scopes = []string{policy.ScopeChats, policy.ScopeSend}
	for name, c := range map[string]struct {
		g    policy.Grant
		chat string
	}{"no read scope": {noScope, "user:501"}, "a chat not listed": {reader, "user:502"}} {
		if _, err := w.svc.ChatWait(ctx, c.g, "U1", c.chat, app.WaitQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var input *app.InputError
	for field, q := range map[string]app.WaitQuery{"after_id": {AfterID: -1}, "wait_seconds": {WaitSeconds: -1}} {
		if _, err := w.svc.ChatWait(ctx, reader, "U1", "user:501", q); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	w.svc.Chats = nil
	if _, err := w.svc.ChatWait(ctx, reader, "U1", "user:501", app.WaitQuery{}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without a waiter: %v", err)
	}
}

// slowReads lets something happen while a call waits for news.
type slowReads struct {
	*fake.Engine
	during func()
}

func (s slowReads) WaitMessages(context.Context, engine.Account, string, int, time.Duration) ([]engine.ChatMessage, int, error) {
	s.during()
	return []engine.ChatMessage{{ID: 9, Text: "written after the revocation"}}, 9, nil
}

func (s slowReads) WaitAny(context.Context, engine.Account, func(string) bool, time.Duration) ([]engine.FoundMessage, error) {
	s.during()
	return []engine.FoundMessage{{Chat: "user:501", ChatMessage: engine.ChatMessage{ID: 9, Text: "written after the revocation"}}}, nil
}

func (s slowReads) Changes(context.Context, engine.Account, string, func(string) bool, time.Duration, int) (engine.ChangePage, error) {
	s.during()
	return engine.ChangePage{Changes: []engine.Change{{Kind: engine.ChangeNew, Chat: "user:501", Message: &engine.ChatMessage{ID: 9, Text: "written after the revocation"}}}}, nil
}

// A wait that began while the access stood brings nothing once it is gone.
func TestAWaitEndsWithItsAccess(t *testing.T) {
	g := policy.Grant{Name: "spy", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeOwner}, ReadChats: []string{"user:501"}}
	for name, wait := range map[string]func(w *world, ctx context.Context) (any, error){
		"chat wait": func(w *world, ctx context.Context) (any, error) {
			return w.svc.ChatWait(ctx, g, "U1", "user:501", app.WaitQuery{WaitSeconds: 5})
		},
		"wait all": func(w *world, ctx context.Context) (any, error) {
			return w.svc.WaitAll(ctx, g, "U1", app.WaitAllQuery{WaitSeconds: 5})
		},
		"changes": func(w *world, ctx context.Context) (any, error) {
			return w.svc.Changes(ctx, g, "U1", app.ChangesQuery{Cursor: "c", WaitSeconds: 5})
		},
		"owner wait": func(w *world, ctx context.Context) (any, error) { return w.svc.OwnerWait(ctx, g, 0, 0, 5) },
	} {
		for _, revoked := range []bool{false, true} {
			w, _ := ownerWorld(t)
			caller := w.login("spy", g)
			ownerSays(t, w, 5, "written after the revocation")
			end := func() {
				if revoked {
					w.auth.revoke("t:spy")
				}
			}
			w.svc.Chats = slowReads{w.eng, end}
			if name == "owner wait" {
				end()
			}
			v, err := wait(w, caller)
			raw, _ := json.Marshal(v)
			if told := strings.Contains(string(raw), "after the revocation"); told == revoked || (err != nil) != revoked {
				t.Errorf("%s, revoked %v: %s %v", name, revoked, raw, err)
			}
		}
	}
}
