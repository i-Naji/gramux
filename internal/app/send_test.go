package app_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
)

var sender = app.Grant{Name: "sender", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeSend}, SendTo: []string{"user:502"}}

func sendWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	w.svc.Actions = actions.NewStore(w.db, w.clk.Now)
	return w
}

func TestAMessageGoesToAListedChatOnceUnderItsKey(t *testing.T) {
	w := sendWorld(t)
	log := logged(w)
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "see you at six", IdempotencyKey: "six"})
	if err != nil || res.State != app.ActionDone || res.MessageID == 0 {
		t.Fatalf("send: %+v %v", res, err)
	}
	again, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "see you at six", IdempotencyKey: "six"})
	if err != nil || !again.Repeated || again.MessageID != res.MessageID {
		t.Errorf("the same key again: %+v %v", again, err)
	}
	if n := w.eng.SentTo("user:502"); n != 1 {
		t.Errorf("Bob got %d messages, want 1", n)
	}
	if !strings.Contains(log.String(), "chat send") || strings.Contains(log.String(), "six") {
		t.Errorf("the log:\n%s", log.String())
	}
}

func TestSendingNeedsTheScopeAndTheChatOnTheList(t *testing.T) {
	w := sendWorld(t)
	noScope := sender
	noScope.Scopes = []string{app.ScopeRead, app.ScopeChats, app.ScopeInteract}
	for name, c := range map[string]struct {
		g    app.Grant
		chat string
	}{"no send scope": {noScope, "user:502"}, "a chat not listed": {sender, "user:501"}} {
		if _, err := w.svc.ChatSend(ctx, c.g, "U1", c.chat, app.ChatSendRequest{Text: "hi"}); !errors.Is(err, app.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := w.eng.SentTo("user:501") + w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("refused sends went out: %d", n)
	}
	var input *app.InputError
	for field, req := range map[string]app.ChatSendRequest{
		"text": {Text: "  "}, "idempotency_key": {Text: "hi", IdempotencyKey: strings.Repeat("k", 200)},
	} {
		if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", req); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
}

// An answer that never came: the send is asked again under the same
// identifier, which Telegram refuses as a duplicate if the first arrived.
func TestALostAnswerToASendIsSettledWithoutASecondCopy(t *testing.T) {
	w := sendWorld(t)
	w.eng.LoseNextSendAnswer()
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "once", IdempotencyKey: "once"})
	if err != nil || res.State != app.ActionDone {
		t.Fatalf("send with a lost answer: %+v %v", res, err)
	}
	if n := w.eng.SentTo("user:502"); n != 1 {
		t.Errorf("Bob got %d copies", n)
	}
	_ = engine.ErrDuplicateSend
}

// A send Telegram refused did nothing: the journal says so and holds no
// outcome, so the key is free for a corrected request.
func TestARefusedSendIsJournaledAsRefused(t *testing.T) {
	w := sendWorld(t)
	w.eng.FloodOnce("send_to", time.Minute)
	if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "hi", IdempotencyKey: "k"}); app.Code(err) != "flood_wait" {
		t.Fatalf("send: %v", err)
	}
	list, err := w.svc.Actions.Recent(ctx, "T1", "U1", 5)
	if err != nil || len(list) != 1 || list[0].State != actions.Refused || list[0].Finished.IsZero() {
		t.Fatalf("the journal: %+v %v", list, err)
	}
}

// PEER_FLOOD is an answer: nothing was sent, and it is not asked again.
func TestALimitedSendIsRefusedNotUncertain(t *testing.T) {
	w := sendWorld(t)
	w.eng.FailOnce("send_to", &engine.Refusal{Kind: engine.ErrLimited, Reason: "PEER_FLOOD"})
	_, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "hi", IdempotencyKey: "k"})
	if app.Code(err) != "limited" || w.eng.SentTo("user:502") != 0 {
		t.Fatalf("a limited send: %v, %d sent", err, w.eng.SentTo("user:502"))
	}
}

// No answer to either attempt: the send is uncertain, its journal entry
// stays open, and the same key settles it without a second copy.
func TestASendWithNoAnswerAtAllIsUncertainUntilItsKeyIsUsedAgain(t *testing.T) {
	w := sendWorld(t)
	w.eng.LoseSendAnswers(2)
	in := app.ChatSendRequest{Text: "once", IdempotencyKey: "once"}
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", in)
	if err != nil || res.State != app.ActionUncertain {
		t.Fatalf("send: %+v %v", res, err)
	}
	if list, _ := w.svc.Actions.Recent(ctx, "T1", "U1", 5); len(list) != 1 || !list[0].Finished.IsZero() {
		t.Fatalf("the journal entry was closed: %+v", list)
	}
	again, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", in)
	if err != nil || again.State != app.ActionDone || w.eng.SentTo("user:502") != 1 {
		t.Errorf("the same key again: %+v %v, %d copies", again, err, w.eng.SentTo("user:502"))
	}
}
