package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

var sender = policy.Grant{Name: "sender", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend}, SendTo: []string{"user:502"}}

func sendWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	w.svc.Actions = journal.NewStore(w.db, w.clk.Now)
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
	noScope.Scopes = []string{policy.ScopeRead, policy.ScopeChats, policy.ScopeInteract}
	for name, c := range map[string]struct {
		g    policy.Grant
		chat string
	}{"no send scope": {noScope, "user:502"}, "a chat not listed": {sender, "user:501"}} {
		if _, err := w.svc.ChatSend(ctx, c.g, "U1", c.chat, app.ChatSendRequest{Text: "hi"}); !errors.Is(err, policy.ErrForbidden) {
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
	if err != nil || len(list) != 1 || list[0].State != journal.Refused || list[0].Finished.IsZero() {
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

// recorded notes the options of every message it sends.
type recorded struct {
	*fake.Engine
	options []engine.SendOptions
}

func (r *recorded) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	r.options = append(r.options, o)
	return r.Engine.SendTo(ctx, a, chat, id, text, o)
}

func TestEveryPartOfAMessageGoesOutAsTheChannelAskedFor(t *testing.T) {
	w := sendWorld(t)
	r := &recorded{Engine: w.eng}
	w.svc.Chats = r
	due := w.clk.Now().Add(time.Hour)
	in := app.ChatSendRequest{Text: strings.Repeat("a long text. ", 500), SendAs: "channel:9", ReplyTo: 4, SendAt: due, IdempotencyKey: "k"}
	if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", in); err != nil {
		t.Fatal(err)
	}
	if len(r.options) != 2 {
		t.Fatalf("sent in %d parts, want 2", len(r.options))
	}
	for i, o := range r.options {
		if o.SendAs != "channel:9" || !o.At.Equal(due) {
			t.Errorf("part %d went out with %+v", i+1, o)
		}
	}
	if r.options[0].ReplyTo != 4 || r.options[1].ReplyTo != 0 {
		t.Errorf("the parts answer %d and %d, want only the first to answer 4", r.options[0].ReplyTo, r.options[1].ReplyTo)
	}
	// The same key with another sender is another request.
	in.SendAs = ""
	if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", in); app.Code(err) != "key_reused" {
		t.Errorf("the key of a send as a channel, used for one as the person: %v", err)
	}
}

// The card and a client's own question cut a long text, and what else the
// owner has to know stands before it.
func TestWhatGoesWithAMessageIsAskedAboutBeforeItsText(t *testing.T) {
	long := strings.Repeat("a long text. ", 100)
	w, f, g := approvalWorld(t)
	w.svc.ApprovalsByClient = anyone
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: long, SendAs: "channel:9", IdempotencyKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if _, card := f.sent(); !strings.Contains(card, "[as channel:9]\n│ "+long[:500]) {
		t.Errorf("the card: %q", card)
	}
	if asked, err := w.svc.ApprovalPrompt(w.as(g), g, res.ApprovalID); err != nil || !strings.Contains(asked, "[as channel:9]\n│ "+long[:500]) {
		t.Errorf("the client asks: %q %v", asked, err)
	}

	w, f, g = approvalWorld(t)
	w.svc.ApprovalsByClient, w.svc.Bots = anyone, map[engine.Account]bool{{Tenant: "T1", User: "U1"}: true}
	w.isUser(u1, 700)
	res, err = w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: long, IdempotencyKey: "k", Buttons: [][]engine.OutButton{{{Text: "Go", Data: "go"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, card := f.sent(); !strings.Contains(card, "[a button \"Go\"]\n│ "+long[:500]) {
		t.Errorf("the card: %q", card)
	}
	if asked, err := w.svc.ApprovalPrompt(w.as(g), g, res.ApprovalID); err != nil || !strings.Contains(asked, "[a button \"Go\"]\n│ "+long[:500]) {
		t.Errorf("the client asks: %q %v", asked, err)
	}
}
