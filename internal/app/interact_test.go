package app_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/botscript"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

const shop = botscript.Username

// talker may talk to the shop bot on U1.
var talker = policy.Grant{Name: "talker", Tenant: "T1", Accounts: []string{"U1"},
	Scopes: []string{policy.ScopeInteract}, Bots: []string{shop}}

// botWorld is a world whose service can talk to bots. pauses counts the
// waits the service asked for; no real time passes.
// inner is the engine a test double wraps.
type inner = engine.Chats

func botWorld(t *testing.T) (w *world, pauses *int) {
	t.Helper()
	w = newWorld(t)
	pauses = new(int)
	w.svc.Chats = w.eng
	w.svc.Actions = journal.NewStore(w.db, w.clk.Now)
	w.svc.Pause = func(context.Context, time.Duration) error { *pauses++; return nil }
	return w, pauses
}

func find(t *testing.T, ms []app.ChatMessage, text string) (msg app.ChatMessage, b app.Button) {
	t.Helper()
	for _, m := range ms {
		for _, row := range m.Buttons {
			for _, btn := range row {
				if btn.Text == text {
					return m, btn
				}
			}
		}
	}
	t.Fatalf("no button %q in %+v", text, ms)
	return
}

func press(t *testing.T, w *world, ms []app.ChatMessage, text string) app.ActionResult {
	t.Helper()
	m, b := find(t, ms, text)
	res, err := w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: text})
	if err != nil {
		t.Fatalf("press %q: %v", text, err)
	}
	return res
}

func TestAnAccountHoldsAConversationWithABot(t *testing.T) {
	w, _ := botWorld(t)
	started, err := w.svc.BotSend(ctx, talker, "U1", "Shop_Bot", app.BotSend{Start: true})
	if err != nil || started.State != app.ActionDone || started.MessageID == 0 || started.ActionID == "" {
		t.Fatalf("start: %+v %v", started, err)
	}
	if len(started.Messages) != 1 || started.Messages[0].Out || !strings.HasPrefix(started.Messages[0].Text, "Welcome") {
		t.Fatalf("the bot's reply to /start: %+v", started.Messages)
	}
	_, plans := find(t, started.Messages, "Plans")
	_, site := find(t, started.Messages, "Website")
	if !plans.Pressable || plans.Row != 0 || plans.Column != 0 || site.Pressable || site.Row != 1 || site.URL == "" {
		t.Errorf("buttons: plans %+v website %+v", plans, site)
	}

	menu := press(t, w, started.Messages, "Plans")
	if len(menu.Messages) != 1 || menu.Messages[0].Text != "Plans:" {
		t.Fatalf("after Plans: %+v", menu)
	}
	order := press(t, w, menu.Messages, "1 month")
	if order.Answer == nil || order.Answer.Text != "Order created" || !order.Answer.Alert {
		t.Fatalf("order answer: %+v", order.Answer)
	}
	last := order.Messages[len(order.Messages)-1]
	if !strings.HasPrefix(last.Text, "Order #1") || len(last.Keyboard) != 1 {
		t.Fatalf("after the order: %+v", order.Messages)
	}
	sent, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: last.Keyboard[0][0]})
	if err != nil || len(sent.Messages) != 1 || sent.Messages[0].Text != "Order cancelled." {
		t.Fatalf("send: %+v %v", sent, err)
	}

	// The bot removed the order's message when the order was cancelled.
	if len(sent.Deleted) != 1 || sent.Deleted[0] != last.ID {
		t.Errorf("deleted with the cancellation: %v, want [%d]", sent.Deleted, last.ID)
	}
	view, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{})
	if err != nil || view.Bot.Username != shop || len(view.Messages) != 4 || view.LastID != view.Messages[3].ID {
		t.Fatalf("read: %+v %v", view, err)
	}
	if later, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{AfterID: view.LastID}); err != nil || len(later.Messages) != 0 || later.LastID != view.LastID {
		t.Errorf("read after the last message: %+v %v", later, err)
	}
}

func TestTalkingToABotNeedsTheScopeAndTheBotOnTheList(t *testing.T) {
	w, _ := botWorld(t)
	try := func(g policy.Grant, account, bot string) error {
		_, err := w.svc.BotSend(ctx, g, account, bot, app.BotSend{Start: true})
		if err == nil {
			return nil
		}
		if _, rerr := w.svc.BotRead(ctx, g, account, bot, app.BotReadOptions{}); !errors.Is(rerr, err) {
			t.Errorf("read and send disagree: %v vs %v", rerr, err)
		}
		if _, perr := w.svc.BotPress(ctx, g, account, bot, app.BotPress{MessageID: 1, Expect: "x"}); !errors.Is(perr, err) {
			t.Errorf("press and send disagree: %v vs %v", perr, err)
		}
		return err
	}
	// Each refusal differs from the grant that works in one thing only.
	noScope := talker
	noScope.Scopes = []string{policy.ScopeResearch, policy.ScopeJoin, policy.ScopeDeliver, policy.ScopeEvidence, policy.ScopeAccounts}
	if err := try(noScope, "U1", shop); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a grant without the interact scope: %v", err)
	}
	// U9 is an account of the same tenant that the grant does not list.
	w.svc.Accounts[engine.Account{Tenant: "T1", User: "U9"}] = true
	if err := try(talker, "U9", shop); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("an account of the tenant that the grant does not list: %v", err)
	}
	unlisted := talker
	unlisted.Bots = []string{"@other_bot"}
	if err := try(unlisted, "U1", shop); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a bot that is not on the grant's list: %v", err)
	}
	none := talker
	none.Bots = nil
	if err := try(none, "U1", shop); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a grant that lists no bots: %v", err)
	}
	if err := try(talker, "U2", shop); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("an account outside the grant: %v", err)
	}
	other := talker
	other.Tenant = "T2"
	if err := try(other, "U1", shop); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("another tenant on this tenant's account: %v", err)
	}
	any := talker
	any.Bots = []string{"*"}
	if err := try(any, "U1", shop); err != nil {
		t.Errorf("a grant for any bot: %v", err)
	}
	if n := len(w.eng.BotChat(u1).Messages()); n != 2 {
		t.Errorf("refused calls reached the bot: %d messages, want the one start and its reply", n)
	}
	if n := len(w.eng.BotChat(u2).Messages()); n != 0 {
		t.Errorf("U2's chat has %d messages", n)
	}
}

func TestARepeatedActionIsNotDoneTwice(t *testing.T) {
	w, _ := botWorld(t)
	start := app.BotSend{Start: true, IdempotencyKey: "open"}
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, start)
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.svc.BotSend(ctx, talker, "U1", shop, start)
	if err != nil || !again.Repeated || again.ActionID != first.ActionID || again.MessageID != first.MessageID {
		t.Fatalf("the same start again: %+v %v", again, err)
	}
	if n := len(w.eng.BotChat(u1).Messages()); n != 2 {
		t.Errorf("the chat has %d messages after a repeated start, want 2", n)
	}
	if _, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "hello", IdempotencyKey: "open"}); !errors.Is(err, jobs.ErrKeyReused) {
		t.Errorf("the key reused for another action: %v", err)
	}

	press(t, w, first.Messages, "Plans")
	view, _ := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{})
	m, b := find(t, view.Messages, "1 month")
	buy := app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "1 month", IdempotencyKey: "buy"}
	for i := 0; i < 3; i++ {
		res, err := w.svc.BotPress(ctx, talker, "U1", shop, buy)
		if err != nil || (i == 0 && (res.Answer == nil || res.Answer.Text != "Order created")) || (i > 0 && (res.Answer != nil || len(res.Messages) > 0)) || res.Repeated != (i > 0) {
			t.Fatalf("press %d: %+v %v", i+1, res, err)
		}
	}
	if n := w.eng.BotChat(u1).Orders(); n != 1 {
		t.Errorf("the bot took %d orders, want 1", n)
	}
	// Without a key every call is its own action.
	w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "hi"})
	w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "hi"})
	count := 0
	for _, msg := range w.eng.BotChat(u1).Messages() {
		if msg.Out && msg.Text == "hi" {
			count++
		}
	}
	if count != 2 {
		t.Errorf("two sends without a key left %d messages", count)
	}
}

// losing drops the answers of the engine's mutating calls after they were
// applied, as when the connection dies in between. lose counts the answers
// still to drop.
type losing struct {
	inner
	lose int
	// before, when set, runs once inside the next read of the chat.
	before func()
	// notSent makes the next press fail before anything reaches Telegram.
	notSent bool
}

func (l *losing) BotMessages(ctx context.Context, a engine.Account, bot string, after, limit int) ([]engine.ChatMessage, error) {
	if run := l.before; run != nil {
		l.before = nil
		run()
	}
	return l.inner.BotMessages(ctx, a, bot, after, limit)
}

func (l *losing) PressButton(ctx context.Context, a engine.Account, bot string, msg, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	if l.notSent {
		l.notSent = false
		return engine.CallbackAnswer{}, fmt.Errorf("%w: connection reset", engine.ErrNotSent)
	}
	ans, err := l.inner.PressButton(ctx, a, bot, msg, row, col, expect, digest)
	if l.lose > 0 && err == nil {
		l.lose--
		return engine.CallbackAnswer{}, errors.New("connection reset")
	}
	return ans, err
}

func (l *losing) SendToBot(ctx context.Context, a engine.Account, bot string, id int64, text string) (int, error) {
	msg, err := l.inner.SendToBot(ctx, a, bot, id, text)
	// Whatever Telegram answered, also to a repeat, does not arrive.
	if l.lose > 0 {
		l.lose--
		return 0, errors.New("connection reset")
	}
	return msg, err
}

// plans opens the shop's menu of plans and returns a press of "1 month".
func plans(t *testing.T, w *world, key string) app.BotPress {
	t.Helper()
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	menu := press(t, w, first.Messages, "Plans")
	m, b := find(t, menu.Messages, "1 month")
	return app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "1 month", IdempotencyKey: key}
}

// A press Telegram may or may not have passed on is reported as uncertain
// at once, so a caller without a key is not invited to try again.
func TestAPressWithAnUnknownOutcomeIsUncertainAndNotRepeated(t *testing.T) {
	w, _ := botWorld(t)
	lossy := &losing{inner: w.eng}
	w.svc.Chats = lossy
	buy := plans(t, w, "buy")
	lossy.lose = 1
	for i := 0; i < 2; i++ {
		res, err := w.svc.BotPress(ctx, talker, "U1", shop, buy)
		if err != nil || res.State != app.ActionUncertain || res.Answer != nil {
			t.Fatalf("press %d: %+v %v, want uncertain", i+1, res, err)
		}
		// The caller is shown the chat so it can see what happened.
		if len(res.Messages) == 0 || !strings.HasPrefix(res.Messages[len(res.Messages)-1].Text, "Order #1") {
			t.Errorf("messages with the uncertain result: %+v", res.Messages)
		}
	}
	if n := w.eng.BotChat(u1).Orders(); n != 1 {
		t.Errorf("the bot took %d orders, want 1", n)
	}
}

// Two calls with one key that overlap: whatever the interleaving, the
// button is pressed once.
func TestTwoPressesAtOnceUnderOneKeyPressOnce(t *testing.T) {
	w, _ := botWorld(t)
	lossy := &losing{inner: w.eng}
	w.svc.Chats = lossy
	buy := plans(t, w, "buy")
	var inner app.ActionResult
	var innerErr error
	done := make(chan struct{})
	lossy.before = func() {
		go func() { defer close(done); inner, innerErr = w.svc.BotPress(ctx, talker, "U1", shop, buy) }()
		time.Sleep(20 * time.Millisecond) // it waits for this one by then
	}
	outer, err := w.svc.BotPress(ctx, talker, "U1", shop, buy)
	<-done
	if err != nil || innerErr != nil {
		t.Fatalf("the two presses: %v, %v", err, innerErr)
	}
	if n := w.eng.BotChat(u1).Orders(); n != 1 {
		t.Errorf("the bot took %d orders, want 1 (states %s and %s)", n, outer.State, inner.State)
	}
	if outer.State == app.ActionDone && inner.State == app.ActionDone && !outer.Repeated && !inner.Repeated {
		t.Error("both calls report a press of their own")
	}
}

func TestAPressThatNeverLeftCanBeMadeAgainUnderItsKey(t *testing.T) {
	w, _ := botWorld(t)
	lossy := &losing{inner: w.eng}
	w.svc.Chats = lossy
	buy := plans(t, w, "buy")
	lossy.notSent = true
	if _, err := w.svc.BotPress(ctx, talker, "U1", shop, buy); !errors.Is(err, engine.ErrNotSent) {
		t.Fatalf("a press that failed before it was sent: %v, want ErrNotSent", err)
	}
	res, err := w.svc.BotPress(ctx, talker, "U1", shop, buy)
	if err != nil || res.State != app.ActionDone || res.Answer == nil || w.eng.BotChat(u1).Orders() != 1 {
		t.Fatalf("the same press again: %+v %v", res, err)
	}
}

func TestACorrectedPressUsesANewKey(t *testing.T) {
	w, _ := botWorld(t)
	buy := plans(t, w, "buy")
	wrong := buy
	wrong.Expect = "2 months"
	if _, err := w.svc.BotPress(ctx, talker, "U1", shop, wrong); !errors.Is(err, engine.ErrRejected) {
		t.Fatalf("a press that expects another text: %v", err)
	}
	if _, err := w.svc.BotPress(ctx, talker, "U1", shop, buy); err == nil {
		t.Fatal("changed request reused a key")
	}
	buy.IdempotencyKey = "corrected"
	res, err := w.svc.BotPress(ctx, talker, "U1", shop, buy)
	if err != nil || res.State != app.ActionDone || w.eng.BotChat(u1).Orders() != 1 {
		t.Fatalf("the corrected press with a new key: %+v %v", res, err)
	}
}

func outgoing(w *world) int {
	count := 0
	for _, msg := range w.eng.BotChat(u1).Messages() {
		if msg.Out {
			count++
		}
	}
	return count
}

// A send goes out under an identifier Telegram remembers, so the same
// request again settles whether the first one arrived.
func TestASendWhoseAnswerWasLostIsSettledByItsIdentifier(t *testing.T) {
	w, _ := botWorld(t)
	lossy := &losing{inner: w.eng, lose: 1}
	w.svc.Chats = lossy
	res, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "hello"})
	if err != nil || res.State != app.ActionDone || outgoing(w) != 1 {
		t.Fatalf("a send whose first answer was lost: %+v %v, %d messages", res, err, outgoing(w))
	}
	if len(res.Messages) == 0 || res.Messages[len(res.Messages)-1].Text != "You said: hello" {
		t.Errorf("the bot's reply: %+v", res.Messages)
	}
}

func TestASendThatStaysUnknownIsUncertainUntilItsKeyIsUsedAgain(t *testing.T) {
	w, _ := botWorld(t)
	lossy := &losing{inner: w.eng, lose: 2}
	w.svc.Chats = lossy
	hello := app.BotSend{Text: "hello", IdempotencyKey: "greet"}
	res, err := w.svc.BotSend(ctx, talker, "U1", shop, hello)
	if err != nil || res.State != app.ActionUncertain {
		t.Fatalf("a send with no answer twice: %+v %v, want uncertain", res, err)
	}
	res, err = w.svc.BotSend(ctx, talker, "U1", shop, hello)
	if err != nil || res.State != app.ActionDone || outgoing(w) != 1 {
		t.Fatalf("the same send again: %+v %v, %d messages", res, err, outgoing(w))
	}
}

func TestOneCallersKeyDoesNotBlockAnother(t *testing.T) {
	w, _ := botWorld(t)
	second := talker
	second.Name = "second"
	if _, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "one", IdempotencyKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if res, err := w.svc.BotSend(ctx, second, "U1", shop, app.BotSend{Text: "two", IdempotencyKey: "k"}); err != nil || res.Repeated {
		t.Errorf("another caller using the same key: %+v %v", res, err)
	}
}

func TestTheServiceWaitsBrieflyForTheBotToAnswer(t *testing.T) {
	w, pauses := botWorld(t)
	w.eng.BotChat(u1).Lag = 3
	quick, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true, WaitSeconds: -1})
	if err != nil || len(quick.Messages) != 0 || *pauses != 0 {
		t.Fatalf("no wait asked: %+v %v, %d pauses", quick, err, *pauses)
	}
	res, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "hello", WaitSeconds: 10})
	if err != nil || len(res.Messages) == 0 || *pauses == 0 || *pauses > 10 {
		t.Fatalf("with a wait: %+v %v after %d pauses", res.Messages, err, *pauses)
	}
	// A bot that never answers ends the wait at its limit. What it still
	// owed from before has arrived by then.
	for range 5 {
		if _, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	*pauses = 0
	w.eng.BotChat(u1).Lag = 1000
	res, err = w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "anyone?", WaitSeconds: 4})
	if err != nil || len(res.Messages) != 0 || *pauses != 4 {
		t.Errorf("a silent bot: %+v %v after %d pauses, want 4", res.Messages, err, *pauses)
	}
	if _, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{AfterID: res.MessageID, WaitSeconds: 500}); err != nil || *pauses > 4+app.MaxBotWait {
		t.Errorf("a wait above the limit: %v after %d pauses", err, *pauses)
	}
}
