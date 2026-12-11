package app_test

import (
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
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
	noScope.Scopes = []string{app.ScopeChats, app.ScopeSend}
	for name, c := range map[string]struct {
		g    app.Grant
		chat string
	}{"no read scope": {noScope, "user:501"}, "a chat not listed": {reader, "user:502"}} {
		if _, err := w.svc.ChatWait(ctx, c.g, "U1", c.chat, app.WaitQuery{}); !errors.Is(err, app.ErrForbidden) {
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
