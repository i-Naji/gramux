package app_test

// Tests for waiting on a bot: late messages, deletions and presses without an answer.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// A bot can answer a press with a notice and then send a message: a notice
// does not mean that it is finished.
func TestANoticeDoesNotEndTheWaitForWhatTheBotSendsNext(t *testing.T) {
	w, pauses := botWorld(t)
	buy := plans(t, w, "")
	w.eng.BotChat(u1).Lag = 2
	*pauses = 0
	res, err := w.svc.BotPress(ctx, talker, "U1", shop, buy)
	if err != nil || res.Answer == nil || res.Answer.Text != "Order created" {
		t.Fatalf("press: %+v %v", res, err)
	}
	if len(res.Messages) == 0 || !strings.HasPrefix(res.Messages[len(res.Messages)-1].Text, "Order #1") {
		t.Errorf("the message that followed the notice is missing: %+v after %d pauses", res.Messages, *pauses)
	}
	// A caller that wants only the answer says so.
	help, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "/start", WaitSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	m, b := find(t, help.Messages, "Help")
	*pauses = 0
	res, err = w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Help", WaitSeconds: -1})
	if err != nil || res.Answer == nil || res.Answer.Text == "" || *pauses != 0 {
		t.Errorf("a press that does not wait: %+v %v after %d pauses", res, err, *pauses)
	}
}

// hooked runs after once, right after the next press reached the bot.
type hooked struct {
	inner
	after func()
}

func (h *hooked) PressButton(ctx context.Context, a engine.Account, bot string, msg, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	ans, err := h.inner.PressButton(ctx, a, bot, msg, row, col, expect, digest)
	if run := h.after; run != nil {
		h.after = nil
		run()
	}
	return ans, err
}

// A bot can delete its earlier messages when a press takes effect. A caller
// holding their IDs has to be told.
func TestMessagesTheBotDeletedAreNamed(t *testing.T) {
	w, _ := botWorld(t)
	chat := w.eng.BotChat(u1)
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "/start"})
	if err != nil || len(again.Deleted) != 0 {
		t.Fatalf("second menu: %+v %v", again, err)
	}
	old, menu := first.Messages[0], again.Messages[0]
	// The press on the newer menu makes the bot delete the older one and
	// the menu itself.
	h := &hooked{inner: w.eng, after: func() { chat.Delete(old.ID); chat.Delete(menu.ID) }}
	w.svc.Chats = h
	res := press(t, w, again.Messages, "Help")
	if len(res.Deleted) != 2 || res.Deleted[0] != old.ID || res.Deleted[1] != menu.ID {
		t.Errorf("deleted %v, want [%d %d]", res.Deleted, old.ID, menu.ID)
	}
	for _, m := range res.Messages {
		if m.ID == old.ID || m.ID == menu.ID {
			t.Errorf("a deleted message is listed as changed: %+v", m)
		}
	}
	// A press that deletes nothing names nothing.
	third, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "/start"})
	if err != nil {
		t.Fatal(err)
	}
	if res := press(t, w, third.Messages, "Plans"); len(res.Deleted) != 0 {
		t.Errorf("nothing was deleted, yet %v is named", res.Deleted)
	}

	// A send is told as well: the scripted bot removes an order's message
	// when the order is cancelled.
	plansMenu, _ := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{})
	order := press(t, w, plansMenu.Messages, "1 month")
	orderMsg := order.Messages[len(order.Messages)-1]
	sent, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "Cancel order"})
	if err != nil || len(sent.Deleted) != 1 || sent.Deleted[0] != orderMsg.ID {
		t.Errorf("after cancelling: deleted %v %v, want [%d]", sent.Deleted, err, orderMsg.ID)
	}
	if len(sent.Messages) != 1 || sent.Messages[0].Text != "Order cancelled." {
		t.Errorf("after cancelling: messages %+v", sent.Messages)
	}
}

// A long chat is read a page at a time. A message that a new one pushed off
// the page is still there.
func TestAMessagePushedOutOfViewIsNotCalledDeleted(t *testing.T) {
	w, _ := botWorld(t)
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	for range 30 {
		if _, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "hello"}); err != nil {
			t.Fatal(err)
		}
	}
	// The menu is far above the newest page by now.
	m, b := find(t, first.Messages, "Plans")
	if _, err := w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Plans"}); err != nil {
		t.Fatal(err)
	}
	order, err := w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: 0, Column: 0, Expect: "1 month"})
	if err != nil || len(order.Messages) == 0 || !strings.HasPrefix(order.Messages[len(order.Messages)-1].Text, "Order #1") {
		t.Fatalf("the order: %+v %v", order, err)
	}
	if len(order.Deleted) != 0 {
		t.Errorf("nothing was deleted, yet %v is named", order.Deleted)
	}
}

// silent is Telegram while a bot does not answer a press: the press reaches
// the bot at once, and the call does not return until Telegram gives up.
type silent struct {
	inner
	release chan struct{}
	// outcome is what Telegram says in the end.
	outcome func(engine.CallbackAnswer) (engine.CallbackAnswer, error)
	ended   chan struct{}
	once    sync.Once
}

func newSilent(t *testing.T, inner engine.Chats) *silent {
	s := &silent{inner: inner, release: make(chan struct{}), ended: make(chan struct{})}
	t.Cleanup(s.giveUp)
	return s
}

// giveUp is Telegram ending its wait for the bot.
func (s *silent) giveUp() { s.once.Do(func() { close(s.release) }) }

func (s *silent) PressButton(ctx context.Context, a engine.Account, bot string, msg, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	defer close(s.ended)
	ans, err := s.inner.PressButton(ctx, a, bot, msg, row, col, expect, digest)
	if err != nil {
		return ans, err
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		return engine.CallbackAnswer{}, ctx.Err()
	}
	if s.outcome != nil {
		return s.outcome(ans)
	}
	return engine.CallbackAnswer{NoAnswer: true}, nil
}

// within fails the test if run takes longer than a slow bot's silence
// would.
func within(t *testing.T, d time.Duration, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); run() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still waiting after %v", d)
	}
}

// Some bots never answer their menu buttons, and Telegram makes each press
// wait about 15 seconds for an answer that does not come, although the menu
// has long changed.
func TestAPressTheBotLeavesUnansweredReturnsOnceTheChatChanged(t *testing.T) {
	w, _ := botWorld(t)
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	quiet := newSilent(t, w.eng)
	w.svc.Chats, w.svc.AnswerGrace = quiet, 5*time.Millisecond
	m, b := find(t, first.Messages, "Plans")
	in := app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Plans", IdempotencyKey: "open-plans"}
	var res app.ActionResult
	within(t, 5*time.Second, func() { res, err = w.svc.BotPress(ctx, talker, "U1", shop, in) })
	if err != nil || res.State != app.ActionUncertain || res.Answer == nil || !res.Answer.NoAnswer {
		t.Fatalf("press: %+v %v, want what changed, with no answer yet", res, err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Text != "Plans:" {
		t.Errorf("the changed menu: %+v", res.Messages)
	}
	// It is done once Telegram says so. The same key returns that, and nothing
	// is pressed again.
	quiet.giveUp()
	again, err := w.svc.BotPress(ctx, talker, "U1", shop, in)
	if err != nil || !again.Repeated || again.State != app.ActionDone {
		t.Errorf("the same press again: %+v %v", again, err)
	}
}

// With nothing changed in the chat there is no sign the bot acted, so the
// call waits for Telegram's word as before.
func TestAPressWithNoAnswerAndNoChangeWaitsForTelegram(t *testing.T) {
	w, pauses := botWorld(t)
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	quiet := newSilent(t, w.eng)
	quiet.outcome = func(ans engine.CallbackAnswer) (engine.CallbackAnswer, error) { return ans, nil }
	w.svc.Chats, w.svc.AnswerGrace = quiet, time.Millisecond
	// Help changes nothing in the chat. Telegram answers on the fourth look.
	*pauses = 0
	w.svc.Pause = func(context.Context, time.Duration) error {
		if *pauses++; *pauses == 4 {
			quiet.giveUp()
			<-quiet.ended
		}
		return nil
	}
	m, b := find(t, first.Messages, "Help")
	var res app.ActionResult
	within(t, 5*time.Second, func() {
		res, err = w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Help", WaitSeconds: 2})
	})
	if err != nil || res.State != app.ActionDone || res.Answer == nil || res.Answer.Text != "Send /start to begin" {
		t.Fatalf("press: %+v %v, want the answer Telegram gave in the end", res, err)
	}
	if *pauses < 4 {
		t.Errorf("returned after %d looks, before Telegram answered", *pauses)
	}
}

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func logged(w *world) *logBuffer {
	buf := &logBuffer{}
	w.svc.Log = slog.New(slog.NewTextHandler(buf, nil))
	return buf
}

// A press reported on the chat's evidence may still fail at Telegram.
// That has to be on record.
func TestAFailureAfterAnEarlyAnswerIsLogged(t *testing.T) {
	w, _ := botWorld(t)
	log := logged(w)
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	quiet := newSilent(t, w.eng)
	quiet.outcome = func(engine.CallbackAnswer) (engine.CallbackAnswer, error) {
		return engine.CallbackAnswer{}, errors.New("rpc error code 500: INTERNAL")
	}
	w.svc.Chats, w.svc.AnswerGrace = quiet, time.Millisecond
	m, b := find(t, first.Messages, "Plans")
	var res app.ActionResult
	within(t, 5*time.Second, func() {
		res, err = w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Plans"})
	})
	if err != nil || res.State != app.ActionUncertain {
		t.Fatalf("press: %+v %v", res, err)
	}
	quiet.giveUp()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(log.String(), "after it was reported uncertain") {
		if time.Now().After(deadline) {
			t.Fatalf("the late failure is not in the log:\n%s", log.String())
		}
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(log.String(), res.ActionID) {
		t.Errorf("the log line does not name the action:\n%s", log.String())
	}
}

// Each call leaves one line, without what was written.
func TestEveryCallOnABotLeavesALogLine(t *testing.T) {
	w, _ := botWorld(t)
	log := logged(w)
	started, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true, IdempotencyKey: "start-1"})
	if err != nil {
		t.Fatal(err)
	}
	pressed := press(t, w, started.Messages, "Plans")
	if _, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Text: "my secret words"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.BotSend(ctx, talker, "U1", "@other_bot", app.BotSend{Start: true}); !errors.Is(err, policy.ErrForbidden) {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("%d log lines, want one per call:\n%s", len(lines), log.String())
	}
	for i, want := range [][]string{
		{"bot start", "caller=talker", "account=T1/U1", "bot=@shop_bot", "outcome=done", "action=" + started.ActionID, "ms="},
		{"bot press", "caller=talker", "bot=@shop_bot", "outcome=done", "action=" + pressed.ActionID, "message=", "row=0", "column=0"},
		{"bot send", "caller=talker", "outcome=done"},
		{"bot read", "caller=talker", "outcome=ok", "messages="},
		{"bot start", "caller=talker", "bot=@other_bot", "outcome=forbidden"},
	} {
		for _, part := range want {
			if !strings.Contains(lines[i], part) {
				t.Errorf("line %d lacks %q: %s", i+1, part, lines[i])
			}
		}
	}
	// What was written to the bot and what it said stay out of the log.
	for _, private := range []string{"my secret words", "You said", "Welcome", "start-1"} {
		if strings.Contains(log.String(), private) {
			t.Errorf("the log holds %q", private)
		}
	}
}

// Some bots do not go on until the account has joined their channel.
func TestAnAccountJoinsAChannelWhenAsked(t *testing.T) {
	w := newWorld(t)
	w.svc.Research = w.eng
	log := logged(w)
	joiner := policy.Grant{Name: "joiner", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeJoin}}
	for _, c := range []struct{ source, want, state string }{
		{"https://t.me/a_channel", "@a_channel", "joined"},
		{"@a_channel", "@a_channel", "already_member"},
		{"+invB", "+invB", "already_member"},
		{"+invC", "+invC", "requested"},
		{"+invC", "+invC", "pending"},
	} {
		res, err := w.svc.Join(ctx, joiner, "U1", c.source, false)
		if err != nil || res.Source != c.want || res.State != c.state {
			t.Errorf("join %s: %+v %v, want %s %s", c.source, res, err, c.want, c.state)
		}
	}
	// One request to join per channel: a second call asks Telegram nothing
	// that changes anything.
	if a, c := w.eng.Calls["join:A"], w.eng.Calls["join:C"]; a != 1 || c != 1 || w.eng.Calls["join:B"] != 0 {
		t.Errorf("joins sent: A %d, C %d, want one each and none for B: %v", a, c, w.eng.Calls)
	}
	if !strings.Contains(log.String(), "join") || !strings.Contains(log.String(), "source=@a_channel") || !strings.Contains(log.String(), "outcome=joined") {
		t.Errorf("the join is not in the log:\n%s", log.String())
	}
	if _, err := w.svc.Join(ctx, joiner, "U1", "@no_such_channel", false); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a channel that does not exist: %v", err)
	}
	var input *app.InputError
	if _, err := w.svc.Join(ctx, joiner, "U1", "not a channel", false); !errors.As(err, &input) || input.Field != "source" {
		t.Errorf("a source that is no reference: %v", err)
	}
}

func TestJoiningNeedsTheScopeTheAccountAndTheSource(t *testing.T) {
	w := newWorld(t)
	w.svc.Research = w.eng
	// U3 is an account of the tenant that this grant does not list; U9 is
	// listed and is no account of the service.
	w.svc.Accounts[engine.Account{Tenant: "T1", User: "U3"}] = true
	joiner := policy.Grant{Name: "joiner", Tenant: "T1", Accounts: []string{"U1", "U9"}, Scopes: []string{policy.ScopeJoin}}
	// Each refusal differs from the grant that works in one thing only.
	noScope := joiner
	noScope.Scopes = []string{policy.ScopeResearch, policy.ScopeDeliver, policy.ScopeEvidence, policy.ScopeAccounts, policy.ScopeInteract}
	listed := joiner
	listed.Sources = []string{"+invB"}
	for name, c := range map[string]struct {
		g       policy.Grant
		account string
	}{
		"no join scope":         {noScope, "U1"},
		"an account not listed": {joiner, "U3"},
		"an unknown account":    {joiner, "U9"},
		"a source not listed":   {listed, "U1"},
	} {
		if _, err := w.svc.Join(ctx, c.g, c.account, "@a_channel", false); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v, want forbidden", name, err)
		}
	}
	if len(w.eng.Calls) != 0 {
		t.Errorf("calls reached the engine for refused requests: %v", w.eng.Calls)
	}
	if _, err := w.svc.Join(ctx, listed, "U1", "+invB", false); err != nil {
		t.Errorf("a listed source: %v", err)
	}
	w.svc.Research = nil
	if _, err := w.svc.Join(ctx, joiner, "U1", "@a_channel", false); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("an instance without an engine: %v", err)
	}
}

// With the account's updates to go by, a wait ends soon after the bot acts
// and the chat is read when something happened, not every second.
func TestAWaitForABotGoesByItsChanges(t *testing.T) {
	w, _ := botWorld(t)
	w.svc.Pause = nil // real time
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	a := engine.Account{Tenant: "T1", User: "U1"}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		w.eng.BotChat(a).Send(424242, "hello") // the bot answers this one
		w.eng.BotChanged()
	}()
	reads := w.eng.Calls["bot_messages:"+shop]
	began := time.Now()
	view, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{AfterID: first.LastID, WaitSeconds: 8})
	if err != nil || len(view.Messages) == 0 {
		t.Fatalf("wait: %+v %v", view, err)
	}
	if took := time.Since(began); took < 1500*time.Millisecond || took > 3*time.Second {
		t.Errorf("the wait took %s, the bot acted after 1.5 s", took)
	}
	if n := w.eng.Calls["bot_messages:"+shop] - reads; n != 2 {
		t.Errorf("the chat was read %d times, want before the wait and after the change", n)
	}
}

// A wait with no change ends on time, with a last look.
func TestAWaitForAQuietBotEndsOnTime(t *testing.T) {
	w, _ := botWorld(t)
	w.svc.Pause = nil
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	reads := w.eng.Calls["bot_messages:"+shop]
	began := time.Now()
	view, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{AfterID: first.LastID, WaitSeconds: 1})
	if took := time.Since(began); err != nil || len(view.Messages) != 0 || took < time.Second || took > 2*time.Second {
		t.Errorf("a quiet wait: %+v %v after %s", view, err, took)
	}
	if n := w.eng.Calls["bot_messages:"+shop] - reads; n != 2 {
		t.Errorf("the chat was read %d times, want 2", n)
	}
}

// A bot often edits one message and then sends another. The chat is read a
// moment after the first sign, so the caller gets both.
func TestAWaitLetsTheBotFinish(t *testing.T) {
	w, _ := botWorld(t)
	w.svc.Pause = nil
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	a := engine.Account{Tenant: "T1", User: "U1"}
	go func() {
		time.Sleep(100 * time.Millisecond)
		w.eng.BotChanged() // the edit; what follows brings no news of its own
		time.Sleep(50 * time.Millisecond)
		w.eng.BotChat(a).Send(424243, "hello")
	}()
	began := time.Now()
	view, err := w.svc.BotRead(ctx, talker, "U1", shop, app.BotReadOptions{AfterID: first.LastID, WaitSeconds: 6})
	if err != nil || len(view.Messages) == 0 {
		t.Fatalf("wait: %+v %v", view, err)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the message that came right after the change was seen only after %s", took)
	}
}

// Telegram's word on a press ends the wait for it at once, also when the
// chat shows no change.
func TestAPressGoesOnWhenTelegramAnswers(t *testing.T) {
	w, _ := botWorld(t)
	w.svc.Pause = nil
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	quiet := newSilent(t, w.eng)
	quiet.outcome = func(ans engine.CallbackAnswer) (engine.CallbackAnswer, error) { return ans, nil }
	w.svc.Chats, w.svc.AnswerGrace = quiet, time.Millisecond
	time.AfterFunc(200*time.Millisecond, quiet.giveUp)
	m, b := find(t, first.Messages, "Help")
	within(t, 5*time.Second, func() {
		res, err := w.svc.BotPress(ctx, talker, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Help", WaitSeconds: 1})
		if err != nil || res.Answer == nil || res.Answer.Text != "Send /start to begin" {
			t.Errorf("press: %+v %v", res, err)
		}
	})
}

// A panic while Telegram has the press leaves open whether it was made. The
// waiting call is told so, at once, and the press is not made again.
func TestAPressThatPanicsIsAnUnknownOutcome(t *testing.T) {
	w, _ := botWorld(t)
	log := logged(w)
	first, err := w.svc.BotSend(ctx, talker, "U1", shop, app.BotSend{Start: true, IdempotencyKey: "s"})
	if err != nil {
		t.Fatal(err)
	}
	quiet := newSilent(t, w.eng)
	quiet.outcome = func(engine.CallbackAnswer) (engine.CallbackAnswer, error) { panic("private words") }
	quiet.giveUp()
	w.svc.Chats = quiet
	m, b := find(t, first.Messages, "Help")
	in := app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Help", IdempotencyKey: "p"}
	within(t, 5*time.Second, func() {
		res, err := w.svc.BotPress(ctx, talker, "U1", shop, in)
		if err != nil || res.State != app.ActionUncertain {
			t.Errorf("press: %+v %v", res, err)
		}
		// newSilent would close its channel twice if it were pressed again.
		if res, err = w.svc.BotPress(ctx, talker, "U1", shop, in); err != nil || res.State != app.ActionUncertain {
			t.Errorf("the same key again: %+v %v", res, err)
		}
	})
	if !strings.Contains(log.String(), "private words") || !strings.Contains(log.String(), "botwait_test.go") {
		t.Errorf("the log has no panic with its stack:\n%s", log.String())
	}
}
