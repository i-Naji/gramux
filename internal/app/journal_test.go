package app_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/maintain"
	"github.com/i-Naji/gramux/internal/policy"
)

// timeline lets a test step into the engine's calls. n counts them from 1.
type timeline struct {
	*fake.Engine
	mu    sync.Mutex
	n     int
	out   []string // the first letter of each text that arrived
	send  func(n int, next func() (int, error)) (int, error)
	read  func() ([]engine.ChatMessage, error)
	press func() (engine.CallbackAnswer, error)
}

func (h *timeline) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	h.mu.Lock()
	h.n++
	n := h.n
	h.mu.Unlock()
	next := func() (int, error) {
		m, err := h.Engine.SendTo(ctx, a, chat, id, text, o)
		if err == nil {
			h.mu.Lock()
			h.out = append(h.out, text[:1])
			h.mu.Unlock()
		}
		return m, err
	}
	if h.send == nil {
		return next()
	}
	return h.send(n, next)
}

// arrived are the first letters of the texts that arrived, in order.
func (h *timeline) arrived() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.out, "")
}

func (h *timeline) BotMessages(ctx context.Context, a engine.Account, bot string, after, limit int) ([]engine.ChatMessage, error) {
	if h.read != nil {
		return h.read()
	}
	return h.Engine.BotMessages(ctx, a, bot, after, limit)
}

func (h *timeline) WatchBot(context.Context, engine.Account, string) (<-chan struct{}, func(), error) {
	return make(chan struct{}), func() {}, nil
}

func (h *timeline) PressButton(ctx context.Context, a engine.Account, bot string, msg, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	if h.press != nil {
		return h.press()
	}
	return h.Engine.PressButton(ctx, a, bot, msg, row, col, expect, digest)
}

// step puts the steps of a test into the engine of a world.
func step(w *world, send func(n int, next func() (int, error)) (int, error)) *timeline {
	h := &timeline{Engine: w.eng, send: send}
	w.svc.Chats = h
	return h
}

// restart is the service as a new process finds it: the same database and the
// same Telegram, and nothing in memory.
func (w *world) restart() {
	old := w.svc
	w.svc = &app.Service{Jobs: old.Jobs, Accounts: old.Accounts, Limits: old.Limits, Now: old.Now, Chats: old.Chats, Authority: old.Authority,
		Actions: journal.NewStore(w.db, w.clk.Now), BotWriter: old.BotWriter, BotStore: old.BotStore, OwnerBots: old.OwnerBots,
		ApprovalBots: old.ApprovalBots, ApprovalWindow: old.ApprovalWindow, Audit: old.Audit, Identities: old.Identities,
		FilesDir: old.FilesDir, Files: old.Files, AccountCaps: old.AccountCaps, Pause: old.Pause, Work: app.NewWork(nil)}
	if old.Approvals != nil {
		w.svc.Approvals = approval.New(w.db, w.clk.Now)
	}
	if old.Caps != nil {
		w.svc.Caps = caps.New(w.db, w.clk.Now)
	}
}

// letters is a text of n messages, which begin with A, B, C and so on.
func letters(n int) string {
	text := ""
	for i := range n {
		text += strings.Repeat(string(rune('A'+i)), 4096)
	}
	return text
}

var errReset = errors.New("connection reset")

func sendLetters(w *world, n int) (app.ActionResult, error) {
	return w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", app.ChatSendRequest{Text: letters(n), IdempotencyKey: "k"})
}

func TestALostAnswerDoesNotDropTheRestOfAMessage(t *testing.T) {
	for lost := 1; lost <= 3; lost++ {
		w := sendWorld(t)
		h := step(w, func(n int, next func() (int, error)) (int, error) {
			id, err := next()
			if n == lost {
				return 0, errReset
			}
			return id, err
		})
		res, err := sendLetters(w, 3)
		if err != nil || res.State != app.ActionDone || len(res.MessageIDs) != 3 || h.arrived() != "ABC" {
			t.Errorf("answer %d lost: %+v %v, arrived %s", lost, res, err, h.arrived())
		}
	}
}

func TestAPartlySentMessageSaysSoAndItsKeyFinishesIt(t *testing.T) {
	w := sendWorld(t)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 {
			return 0, engine.FloodWait{Wait: time.Minute}
		}
		return next()
	})
	res, err := sendLetters(w, 3)
	var part *app.PartlySent
	if !errors.As(err, &part) || len(part.Sent) != 1 || part.Sent[0] == 0 || part.Total != 3 || res.State != app.ActionPartly {
		t.Fatalf("%+v %v", res, err)
	}
	if p := app.Explain(err); p.Code != "partly_sent" || p.RetryAfter != 60 || !strings.Contains(p.Message, "1 of 3") || !strings.Contains(p.Action, "same idempotency_key") {
		t.Errorf("told: %+v", p)
	}
	again, err := sendLetters(w, 3)
	if err != nil || again.State != app.ActionDone || len(again.MessageIDs) != 3 || again.MessageIDs[0] != part.Sent[0] || h.arrived() != "ABC" {
		t.Errorf("the key again: %+v %v, arrived %s", again, err, h.arrived())
	}
	third, err := sendLetters(w, 3)
	if err != nil || !third.Repeated || h.arrived() != "ABC" {
		t.Errorf("a third time: %+v %v, arrived %s", third, err, h.arrived())
	}
	if n := rows(t, w, `SELECT count(*) FROM action_part WHERE body <> ''`); n != 0 {
		t.Errorf("%d bodies are kept after the end", n)
	}
}

func rows(t *testing.T, w *world, query string) (n int) {
	t.Helper()
	if err := w.db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A fault of the database in the middle is no reason to lose the rest, nor to
// send anything twice.
func TestAFaultBetweenPartsIsNotTheEnd(t *testing.T) {
	for _, table := range []string{"action_part", "bot_action"} {
		w := sendWorld(t)
		h := step(w, func(n int, next func() (int, error)) (int, error) {
			id, err := next()
			if n == 2 {
				if _, err := w.db.Exec(`CREATE TRIGGER broken BEFORE UPDATE ON ` + table + ` BEGIN SELECT RAISE(FAIL, 'disk full'); END`); err != nil {
					t.Fatal(err)
				}
			}
			return id, err
		})
		first, firstErr := sendLetters(w, 3)
		if _, err := w.db.Exec(`DROP TRIGGER broken`); err != nil {
			t.Fatal(err)
		}
		if firstErr == nil && first.State == app.ActionDone && h.arrived() != "ABC" {
			t.Errorf("%s: it says done with %s", table, h.arrived())
		}
		if res, err := sendLetters(w, 3); err != nil || res.State != app.ActionDone || h.arrived() != "ABC" {
			t.Errorf("%s: the key again: %+v %v, arrived %s", table, res, err, h.arrived())
		}
	}
}

func TestARestartBetweenPartsResumes(t *testing.T) {
	for name, arrives := range map[string]bool{"the part under way arrived": true, "it did not": false} {
		t.Run(name, func(t *testing.T) {
			w := sendWorld(t)
			reached, end := make(chan struct{}), make(chan struct{})
			done := make(chan struct{})
			h := step(w, func(n int, next func() (int, error)) (int, error) {
				if n == 2 {
					if arrives {
						_, _ = next()
					}
					close(reached)
					<-end // the process dies here
					return 0, errReset
				}
				return next()
			})
			old := w.svc
			caller := w.as(sender)
			go func() {
				defer close(done)
				dead, cancel := context.WithCancel(caller)
				go func() { <-reached; cancel() }()
				_, _ = old.ChatSend(dead, sender, "U1", "user:502", app.ChatSendRequest{Text: letters(4), IdempotencyKey: "k"})
			}()
			<-reached
			w.restart()
			res, err := sendLetters(w, 4)
			if err != nil || res.State != app.ActionDone || len(res.MessageIDs) != 4 || h.arrived() != "ABCD" {
				t.Errorf("%+v %v, arrived %s", res, err, h.arrived())
			}
			close(end)
			<-done
			if h.arrived() != "ABCD" {
				t.Errorf("afterwards: %s", h.arrived())
			}
		})
	}
}

// Telegram knows an identifier for a time. After that nobody can tell a repeat
// from a new message.
func TestAnAnswerAfterADayStaysUncertain(t *testing.T) {
	w := sendWorld(t)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 || n == 3 {
			return 0, errReset
		}
		return next()
	})
	res, err := sendLetters(w, 3)
	if err != nil || res.State != app.ActionUncertain || len(res.MessageIDs) != 1 || res.Parts != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	w.clk.Add(24 * time.Hour)
	for range 2 {
		res, err = sendLetters(w, 3)
		if err != nil || res.State != app.ActionUncertain || len(res.MessageIDs) != 1 || h.arrived() != "A" {
			t.Errorf("a day later: %+v %v, arrived %s", res, err, h.arrived())
		}
	}
	// Within the day the key settles it.
	w = sendWorld(t)
	w.eng.LoseSendAnswers(2)
	in := app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}
	if res, _ := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", in); res.State != app.ActionUncertain {
		t.Fatalf("%+v", res)
	}
	w.clk.Add(24*time.Hour - time.Second)
	if res, err := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", in); err != nil || res.State != app.ActionDone || w.eng.SentTo("user:502") != 1 {
		t.Errorf("just before: %+v %v", res, err)
	}
}

func TestAnUnansweredKeyIsNeverNewAgain(t *testing.T) {
	for name, c := range map[string]struct {
		fail func(n int) error
		want string
		out  string
	}{
		"no answer":   {func(n int) error { return map[bool]error{true: errReset}[n == 2 || n == 3] }, app.ActionUncertain, "A"},
		"partly sent": {func(n int) error { return map[bool]error{true: engine.FloodWait{Wait: time.Second}}[n == 2] }, app.ActionDone, "AB"},
	} {
		t.Run(name, func(t *testing.T) {
			w := sendWorld(t)
			h := step(w, func(n int, next func() (int, error)) (int, error) {
				if err := c.fail(n); err != nil {
					return 0, err
				}
				return next()
			})
			_, _ = sendLetters(w, 2)
			w.later(31 * 24 * time.Hour)
			if _, err := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "other"}); err != nil {
				t.Fatal(err)
			}
			res, err := sendLetters(w, 2)
			if got := strings.ReplaceAll(h.arrived(), "x", ""); err != nil || res.State != c.want || got != c.out {
				t.Errorf("%+v %v, arrived %s", res, err, got)
			}
		})
	}
}

func TestASecondCallWithAKeySeesTheOutcomeOfTheFirst(t *testing.T) {
	w := sendWorld(t)
	w.svc.Caps = caps.New(w.db, w.clk.Now)
	g := sender
	g.Caps = caps.Limits{PerHour: 1}
	in := app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}
	caller := w.as(g)
	type outcome struct {
		res app.ActionResult
		err error
	}
	second := make(chan outcome, 1)
	step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 1 {
			go func() {
				res, err := w.svc.ChatSend(caller, g, "U1", "user:502", in)
				second <- outcome{res, err}
			}()
			// One that does not want to wait changes nothing.
			short, cancel := context.WithTimeout(caller, 30*time.Millisecond)
			defer cancel()
			if res, err := w.svc.ChatSend(short, g, "U1", "user:502", in); err == nil {
				t.Errorf("a call that gave up: %+v", res)
			}
		}
		return next()
	})
	first, err := w.svc.ChatSend(caller, g, "U1", "user:502", in)
	if err != nil || first.State != app.ActionDone {
		t.Fatalf("the first: %+v %v", first, err)
	}
	if got := <-second; got.err != nil || !got.res.Repeated || got.res.MessageID != first.MessageID {
		t.Errorf("the second: %+v %v", got.res, got.err)
	}
	w.clk.Add(2 * time.Hour)
	if res, err := w.svc.ChatSend(caller, g, "U1", "user:502", in); err != nil || !res.Repeated || w.eng.SentTo("user:502") != 1 {
		t.Errorf("later: %+v %v, %d sent", res, err, w.eng.SentTo("user:502"))
	}
}

func TestARefusalAfterALostAnswerIsNotARefusal(t *testing.T) {
	w := sendWorld(t)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		switch n {
		case 1:
			_, _ = next()
			return 0, errReset
		case 2:
			return 0, engine.FloodWait{Wait: time.Minute}
		}
		return next()
	})
	res, err := sendLetters(w, 1)
	if err != nil || res.State != app.ActionUncertain || res.RetryAfter != 60 {
		t.Errorf("the first: %+v %v", res, err)
	}
	res, err = sendLetters(w, 1)
	if err != nil || res.State != app.ActionDone || h.arrived() != "A" {
		t.Errorf("the key again: %+v %v, arrived %s", res, err, h.arrived())
	}
}

// Resuming costs nothing, and what did not go out costs nothing.
func TestAnActionIsCountedOnce(t *testing.T) {
	w := sendWorld(t)
	w.svc.Caps = caps.New(w.db, w.clk.Now)
	g := sender
	g.Caps = caps.Limits{PerDay: 2, NewPerDay: 1}
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n <= 2 || n == 4 {
			return 0, engine.FloodWait{Wait: time.Second}
		}
		return next()
	})
	in := app.ChatSendRequest{Text: letters(3), IdempotencyKey: "k"}
	for i := range 4 {
		_, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", in)
		if (err == nil) != (i == 3) {
			t.Errorf("try %d: %v", i+1, err)
		}
	}
	if n := rows(t, w, `SELECT coalesce(sum(n), 0) FROM cap_use`); n != 1 || h.arrived() != "ABC" {
		t.Errorf("counted %d times, arrived %s", n, h.arrived())
	}
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "second"}); err != nil {
		t.Errorf("a second message: %v", err)
	}
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "third"}); app.Code(err) != "cap_reached" {
		t.Errorf("a third: %v", err)
	}
}

func TestAnOwnerMessageFollowsTheSameRules(t *testing.T) {
	w, f := ownerWorld(t)
	texts := map[string]bool{}
	f.fail = func(n int, id int64, text string) error {
		switch n {
		case 1: // it arrived, and nobody said so
			texts[text[:1]] = true
			return errReset
		case 2:
			return engine.ErrDuplicateSend
		case 3:
			return engine.FloodWait{Wait: time.Minute}
		}
		if texts[text[:1]] {
			t.Errorf("%s was sent twice", text[:1])
		}
		texts[text[:1]] = true
		return nil
	}
	send := func() (app.ActionResult, error) {
		return w.svc.NotifyOwner(w.as(agentWithOwner), agentWithOwner, app.OwnerMessage{Text: letters(3), IdempotencyKey: "k"})
	}
	_, err := send()
	var part *app.PartlySent
	if !errors.As(err, &part) || len(part.Sent) != 1 || app.Explain(err).RetryAfter != 60 {
		t.Fatalf("%v", err)
	}
	if res, err := send(); err != nil || res.State != app.ActionDone || len(texts) != 3 {
		t.Errorf("the key again: %+v %v, arrived %v", res, err, texts)
	}
}

func payPress(wait int) app.BotPress {
	return app.BotPress{MessageID: 5, Expect: "Pay", WaitSeconds: wait, IdempotencyKey: "pay"}
}

func TestOneKeyPressesAButtonOnce(t *testing.T) {
	w, _ := botWorld(t)
	w.svc.Pause = nil
	var mu sync.Mutex
	presses, reads := 0, 0
	entered, release := make(chan struct{}), make(chan struct{})
	h := &timeline{Engine: w.eng}
	h.press = func() (engine.CallbackAnswer, error) {
		mu.Lock()
		defer mu.Unlock()
		presses++
		return engine.CallbackAnswer{Text: "paid"}, nil
	}
	h.read = func() ([]engine.ChatMessage, error) {
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		if n == 1 { // the first caller's look fails while a second one waits
			close(entered)
			<-release
			return nil, engine.ErrUnavailable
		}
		return nil, nil
	}
	w.svc.Chats = h
	caller := w.as(talker)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := w.svc.BotPress(caller, talker, "U1", shop, payPress(-1)); first <- err }()
	<-entered
	go func() { _, err := w.svc.BotPress(caller, talker, "U1", shop, payPress(-1)); second <- err }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	if err := <-first; app.Code(err) != "not_sent" {
		t.Errorf("the first: %v", err)
	}
	if err := <-second; err != nil {
		t.Errorf("the second: %v", err)
	}
	res, err := w.svc.BotPress(caller, talker, "U1", shop, payPress(-1))
	if err != nil || res.State != app.ActionDone || !res.Repeated || presses != 1 {
		t.Errorf("a third time: %+v %v, %d presses", res, err, presses)
	}
}

// What changes in the chat can be anyone's doing. It is returned at once, and
// the press is done when Telegram says so.
func TestAPressIsDoneOnlyWhenTelegramSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"answered":  {nil, app.ActionDone},
		"no answer": {errReset, app.ActionUncertain},
		"refused":   {&engine.Refusal{Kind: engine.ErrRejected, Reason: "DATA_INVALID"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := botWorld(t)
			w.svc.Pause, w.svc.AnswerGrace = nil, time.Millisecond
			answer := make(chan struct{})
			var mu sync.Mutex
			presses, reads := 0, 0
			h := &timeline{Engine: w.eng}
			h.press = func() (engine.CallbackAnswer, error) {
				mu.Lock()
				presses++
				again := presses > 1
				mu.Unlock()
				if again {
					return engine.CallbackAnswer{}, nil
				}
				<-answer
				return engine.CallbackAnswer{}, c.err
			}
			h.read = func() ([]engine.ChatMessage, error) {
				mu.Lock()
				defer mu.Unlock()
				if reads++; reads > 1 {
					return []engine.ChatMessage{{ID: 6, Text: "news"}}, nil
				}
				return nil, nil
			}
			w.svc.Chats = h
			caller := w.as(talker)
			res, err := w.svc.BotPress(caller, talker, "U1", shop, payPress(5))
			if err != nil || res.State != app.ActionUncertain || len(res.Messages) != 1 {
				t.Fatalf("the chat changed: %+v %v", res, err)
			}
			// Telegram has not said anything, so the key is still held.
			short, cancel := context.WithTimeout(caller, 30*time.Millisecond)
			defer cancel()
			if res, err := w.svc.BotPress(short, talker, "U1", shop, payPress(5)); err == nil {
				t.Errorf("while it is under way: %+v", res)
			}
			close(answer)
			res, err = w.svc.BotPress(caller, talker, "U1", shop, payPress(-1))
			want, times := c.want, 1
			if want == "" {
				want, times = app.ActionDone, 2 // nothing had happened: it is pressed now
			}
			if err != nil || res.State != want || presses != times {
				t.Errorf("the key again: %+v %v, %d presses", res, err, presses)
			}
		})
	}
}

// Every field that makes a difference makes another request of it.
func TestAChangedRequestUnderAKeyIsRefused(t *testing.T) {
	data := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	later := func(w *world) time.Time { return w.clk.Now().Add(time.Hour) }
	reader := sender
	reader.Scopes, reader.ReadChats, reader.SendTo = []string{policy.ScopeSend, policy.ScopeRead}, []string{"user:501", "user:502"}, []string{"user:502", "user:501"}
	forward := func(w *world, in app.ForwardRequest) error {
		in.IdempotencyKey = "k"
		_, err := w.svc.ChatForward(w.as(reader), reader, "U1", "user:502", in)
		return err
	}
	text := func(w *world, chat string, in app.ChatSendRequest) error {
		in.IdempotencyKey = "k"
		_, err := w.svc.ChatSend(w.as(reader), reader, "U1", chat, in)
		return err
	}
	file := func(w *world, in app.FileSendRequest) error {
		in.IdempotencyKey = "k"
		_, err := w.svc.ChatSendFile(w.as(reader), reader, "U1", "user:502", in)
		return err
	}
	poll := func(w *world, in app.PollRequest) error {
		in.IdempotencyKey = "k"
		_, err := w.svc.PollSend(w.as(reader), reader, "U1", "user:502", in)
		return err
	}
	for name, c := range map[string]struct {
		first func(w *world) error
		then  map[string]func(w *world) error
	}{
		"a text": {func(w *world) error { return text(w, "user:502", app.ChatSendRequest{Text: "x"}) }, map[string]func(w *world) error{
			"text":     func(w *world) error { return text(w, "user:502", app.ChatSendRequest{Text: "y"}) },
			"chat":     func(w *world) error { return text(w, "user:501", app.ChatSendRequest{Text: "x"}) },
			"reply_to": func(w *world) error { return text(w, "user:502", app.ChatSendRequest{Text: "x", ReplyTo: 1}) },
			"send_at":  func(w *world) error { return text(w, "user:502", app.ChatSendRequest{Text: "x", SendAt: later(w)}) },
			"format":   func(w *world) error { return text(w, "user:502", app.ChatSendRequest{Text: "x", Format: "markdown"}) },
			"send_as":  func(w *world) error { return text(w, "user:502", app.ChatSendRequest{Text: "x", SendAs: "channel:9"}) },
			"another kind of write": func(w *world) error {
				return file(w, app.FileSendRequest{Name: "x", Data: data("x")})
			},
		}},
		"a forward": {func(w *world) error { return forward(w, app.ForwardRequest{From: "user:501", IDs: []int{1}}) }, map[string]func(w *world) error{
			"ids":  func(w *world) error { return forward(w, app.ForwardRequest{From: "user:501", IDs: []int{2}}) },
			"from": func(w *world) error { return forward(w, app.ForwardRequest{From: "user:502", IDs: []int{1}}) },
			"copy": func(w *world) error {
				return forward(w, app.ForwardRequest{From: "user:501", IDs: []int{1}, Copy: true})
			},
		}},
		"a file": {func(w *world) error { return file(w, app.FileSendRequest{Name: "a.txt", Data: data("one")}) }, map[string]func(w *world) error{
			"content": func(w *world) error { return file(w, app.FileSendRequest{Name: "a.txt", Data: data("two")}) },
			"name":    func(w *world) error { return file(w, app.FileSendRequest{Name: "b.txt", Data: data("one")}) },
			"caption": func(w *world) error {
				return file(w, app.FileSendRequest{Name: "a.txt", Data: data("one"), Caption: "c"})
			},
			"reply_to": func(w *world) error {
				return file(w, app.FileSendRequest{Name: "a.txt", Data: data("one"), ReplyTo: 3})
			},
		}},
		"a poll": {func(w *world) error { return poll(w, app.PollRequest{Question: "q", Options: []string{"a", "b"}}) }, map[string]func(w *world) error{
			"options": func(w *world) error { return poll(w, app.PollRequest{Question: "q", Options: []string{"a", "c"}}) },
			"public": func(w *world) error {
				return poll(w, app.PollRequest{Question: "q", Options: []string{"a", "b"}, Public: true})
			},
			"multiple": func(w *world) error {
				return poll(w, app.PollRequest{Question: "q", Options: []string{"a", "b"}, Multiple: true})
			},
		}},
	} {
		for field, then := range c.then {
			w := sendWorld(t)
			if err := c.first(w); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if err := c.first(w); err != nil {
				t.Errorf("%s, the same again: %v", name, err)
			}
			if err := then(w); app.Code(err) != "key_reused" {
				t.Errorf("%s with another %s: %v", name, field, err)
			}
		}
	}
	// A question with other buttons is another question.
	w, _ := ownerWorld(t)
	ask := func(options ...string) error {
		_, err := w.svc.AskOwner(w.as(agentWithOwner), agentWithOwner, app.Ask{Question: "q", Options: options, IdempotencyKey: "k"})
		return err
	}
	if err := ask("yes", "no"); err != nil {
		t.Fatal(err)
	}
	if err := ask("yes", "never"); app.Code(err) != "key_reused" {
		t.Errorf("a question with other buttons: %v", err)
	}
}

// approvedText makes a text of n messages wait, and returns its approval.
func approvedText(t *testing.T, w *world, g policy.Grant, n int) string {
	t.Helper()
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: letters(n), IdempotencyKey: "k"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatalf("%+v %v", res, err)
	}
	return res.ApprovalID
}

// The card says what approval_status says, and neither says done before all
// of it is.
func TestTheCardOfAMessageInPartsSaysHowFarItCame(t *testing.T) {
	for name, c := range map[string]struct {
		send  func(n int, next func() (int, error)) (int, error)
		state string
		card  []string
	}{
		"a flood wait at part 2": {func(n int, next func() (int, error)) (int, error) {
			if n == 2 {
				return 0, engine.FloodWait{Wait: 90 * time.Second}
			}
			return next()
		}, approval.PartlySent, []string{"partly sent", "1 of 4", "90 s"}},
		"no answer to part 3": {func(n int, next func() (int, error)) (int, error) {
			if n >= 3 {
				return 0, errReset
			}
			return next()
		}, approval.Uncertain, []string{"uncertain", "2 of 4"}},
		"no answer to anything": {func(int, func() (int, error)) (int, error) { return 0, errReset }, approval.Uncertain, []string{"uncertain"}},
		"a lost receipt": {func(n int, next func() (int, error)) (int, error) {
			id, err := next()
			if n == 2 {
				return 0, errReset
			}
			return id, err
		}, approval.Done, []string{"and done"}},
		"a flood wait at once": {func(int, func() (int, error)) (int, error) { return 0, engine.FloodWait{Wait: time.Minute} }, approval.Failed, []string{"60 s", "Nothing was sent"}},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, g := approvalWorld(t)
			step(w, c.send)
			id := approvedText(t, w, g, 4)
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
			st, err := w.svc.ApprovalStatus(w.as(g), g, id, 0)
			if err != nil || st.State != c.state {
				t.Errorf("state %s %v, want %s", st.State, err, c.state)
			}
			for _, want := range c.card {
				if !strings.Contains(f.editText, want) {
					t.Errorf("the card lacks %q: %q", want, f.editText)
				}
			}
			if says := strings.Contains(f.editText, "and done"); says != (c.state == approval.Done) {
				t.Errorf("the card: %q", f.editText)
			}
			if r, _ := w.svc.Approvals.Get(ctx, id); r.Payload != "" {
				t.Error("what was asked is still kept")
			}
		})
	}
}

// The rest of an approved message needs an approval of its own, and then only
// the rest goes out.
func TestTheRestOfAnApprovedMessageIsAskedForAgain(t *testing.T) {
	w, f, g := approvalWorld(t)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 {
			return 0, engine.FloodWait{Wait: time.Second}
		}
		return next()
	})
	first := approvedText(t, w, g, 3)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if second := approvedText(t, w, g, 3); second == first || h.arrived() != "A" {
		t.Fatalf("approval %s again, arrived %s", second, h.arrived())
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if h.arrived() != "ABC" || !strings.Contains(f.editText, "and done") {
		t.Errorf("arrived %s, the card %q", h.arrived(), f.editText)
	}
}

// What was approved when the service stopped is settled by the next one.
func TestAnApprovalIsSettledAfterARestart(t *testing.T) {
	// dies runs an approved text until its n-th request, and stops there.
	dies := func(n int, arrives bool) func(t *testing.T, w *world, f *fakeBotWriter, h *timeline) {
		return func(t *testing.T, w *world, f *fakeBotWriter, h *timeline) {
			reached, end, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			h.send = func(at int, next func() (int, error)) (int, error) {
				if at != n {
					return next()
				}
				if arrives {
					_, _ = next()
				}
				close(reached)
				<-end
				return 0, errReset
			}
			old, press := w.svc, cardPress(t, f, true)
			dead, cancel := context.WithCancel(ctx)
			go func() { defer close(done); old.HandlePress(dead, cardBot, press) }()
			<-reached
			t.Cleanup(func() { cancel(); close(end); <-done })
		}
	}
	approves := func(t *testing.T, w *world, _ *fakeBotWriter, _ *timeline) {
		id := ""
		if err := w.db.QueryRow(`SELECT id FROM approval`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, done, err := w.svc.Approvals.Approve(ctx, id); !done || err != nil {
			t.Fatal(done, err)
		}
	}
	for name, c := range map[string]struct {
		stop    func(t *testing.T, w *world, f *fakeBotWriter, h *timeline)
		between func(w *world)
		state   string
		arrived string
	}{
		"not begun":                          {approves, nil, approval.Done, "ABC"},
		"not begun and late":                 {approves, func(w *world) { w.clk.Add(11 * time.Minute) }, approval.Expired, ""},
		"not begun and revoked":              {approves, func(w *world) { w.auth.revoke("t:agent") }, approval.Failed, ""},
		"at the first, which arrived":        {dies(1, true), nil, approval.Done, "ABC"},
		"at the first, which did not":        {dies(1, false), nil, approval.Done, "ABC"},
		"at the second, which arrived":       {dies(2, true), nil, approval.Done, "ABC"},
		"at the second, which did not, late": {dies(2, false), func(w *world) { w.clk.Add(time.Hour) }, approval.Done, "ABC"},
		"at the second, revoked":             {dies(2, false), func(w *world) { w.auth.revoke("t:agent") }, approval.Uncertain, "A"},
		"at the second, a day later":         {dies(2, true), func(w *world) { w.clk.Add(25 * time.Hour) }, approval.Uncertain, "AB"},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, g := approvalWorld(t)
			h := step(w, nil)
			res, err := w.svc.ChatSend(w.login("agent", g), g, "U1", "user:502", app.ChatSendRequest{Text: letters(3), IdempotencyKey: "k"})
			if err != nil || res.State != app.PendingApproval {
				t.Fatalf("%+v %v", res, err)
			}
			c.stop(t, w, f, h)
			w.restart()
			if c.between != nil {
				c.between(w)
			}
			w.svc.SweepApprovals(ctx)
			w.svc.SweepApprovals(ctx)
			r, err := w.svc.Approvals.Get(ctx, res.ApprovalID)
			if err != nil || r.State != c.state || r.Payload != "" || h.arrived() != c.arrived {
				t.Errorf("%s (%s) %v, arrived %q, want %s and %q; the card %q", r.State, r.Reason, err, h.arrived(), c.state, c.arrived, f.editText)
			}
			if says := strings.Contains(f.editText, "and done"); says != (c.state == approval.Done) {
				t.Errorf("the card: %q", f.editText)
			}
		})
	}
}

// A write that Telegram does not know again is not made again.
func TestAnInterruptedChangeIsUncertainAfterARestart(t *testing.T) {
	w, f, g := approvalWorld(t)
	g.Approve = []string{"edit"}
	res, err := w.svc.ChatEdit(w.as(g), g, "U1", "user:502", 1, app.EditRequest{Text: "new"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatalf("%+v %v", res, err)
	}
	if _, done, err := w.svc.Approvals.Approve(ctx, res.ApprovalID); !done || err != nil {
		t.Fatal(err)
	}
	if done, err := w.svc.Approvals.CarryOut(ctx, res.ApprovalID, ""); !done || err != nil {
		t.Fatal(err)
	}
	w.restart()
	w.svc.SweepApprovals(ctx)
	r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID)
	if r.State != approval.Uncertain || r.Payload != "" || !strings.Contains(f.editText, "uncertain") {
		t.Errorf("%s, the card %q", r.State, f.editText)
	}
}

// Whoever carries an approval out is not disturbed by the sweep.
func TestTheSweepLeavesWhatIsUnderWayAlone(t *testing.T) {
	w, f, g := approvalWorld(t)
	h := step(w, nil)
	h.send = func(n int, next func() (int, error)) (int, error) {
		if n == 1 {
			w.svc.SweepApprovals(ctx)
		}
		return next()
	}
	id := approvedText(t, w, g, 2)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r, _ := w.svc.Approvals.Get(ctx, id); r.State != approval.Done || h.arrived() != "AB" {
		t.Errorf("%s, arrived %s", r.State, h.arrived())
	}
}

// The service can stop in an orderly way in the middle of it, too.
func TestAnApprovalCutOffByAStopGoesOnAfterwards(t *testing.T) {
	w, f, g := approvalWorld(t)
	cut, end, err := w.svc.Work.Write(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 {
			go func() {
				over, done := context.WithCancel(ctx)
				done() // a stop whose time is over at once
				stopped <- w.svc.Work.Stop(over)
			}()
			<-cut.Done()
			end()
			return 0, context.Canceled
		}
		return next()
	})
	id := approvedText(t, w, g, 3)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if err := <-stopped; err != nil {
		t.Error(err)
	}
	if r, _ := w.svc.Approvals.Get(ctx, id); r.State != approval.CarryingOut || strings.Contains(f.editText, "uncertain") {
		t.Errorf("when it stopped: %s, the card %q", r.State, f.editText)
	}
	w.restart()
	w.svc.SweepApprovals(ctx)
	if r, _ := w.svc.Approvals.Get(ctx, id); r.State != approval.Done || h.arrived() != "ABC" {
		t.Errorf("afterwards: %s, arrived %s", r.State, h.arrived())
	}
}

// Older digests cannot prove that even an identical retry is the same request.
func TestAnActionOfAnOlderBuild(t *testing.T) {
	for _, state := range []string{"uncertain", "done", "refused"} {
		w := sendWorld(t)
		result := map[string]string{"done": `{"state":"done","message_id":7}`}[state]
		if _, err := w.db.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, result, created_at, attempted_at)
			VALUES ('old', 'T1', 'U1', 'sender', 'k', 'message', 'user:502', 'v1:h', 5, ?1, ?2, ?3, ?3)`, state, result, w.clk.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"original", "original", "different"} {
			res, err := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", app.ChatSendRequest{Text: text, IdempotencyKey: "k"})
			if app.Code(err) != "key_reused" || res.State != "" || w.eng.SentTo("user:502") != 0 {
				t.Errorf("%s: %+v %v, %d sent", state, res, err, w.eng.SentTo("user:502"))
			}
		}
		// To someone else it is another request in any case.
		g := sender
		g.SendTo = []string{"user:501"}
		if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:501", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}); app.Code(err) != "key_reused" {
			t.Errorf("%s, to another chat: %v", state, err)
		}
	}
}

// The access can end between a request without an answer and the next try.
// That refuses the try, and says nothing of the request before it.
func TestAnAccessThatEndsAfterALostAnswerLeavesItOpen(t *testing.T) {
	w := sendWorld(t)
	caller := w.login("mine", sender)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 1 {
			_, _ = next()
			w.auth.revoke("t:mine")
			return 0, errReset
		}
		return next()
	})
	in := app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}
	if res, err := w.svc.ChatSend(caller, sender, "U1", "user:502", in); err != nil || res.State != app.ActionUncertain {
		t.Errorf("%+v %v", res, err)
	}
	if res, err := w.svc.ChatSend(w.login("mine", sender), sender, "U1", "user:502", in); err != nil || res.State != app.ActionDone || h.arrived() != "x" {
		t.Errorf("the key again: %+v %v, arrived %q", res, err, h.arrived())
	}
}

// Nobody can ask Telegram again about an edit or a group it made.
func TestAnApprovedChangeWithoutAnAnswerIsUncertain(t *testing.T) {
	for name, c := range map[string]struct {
		err   error
		state string
	}{"no answer": {errReset, approval.Uncertain}, "refused": {&engine.Refusal{Kind: engine.ErrRejected, Reason: "MESSAGE_ID_INVALID"}, approval.Failed}} {
		w, f, g := approvalWorld(t)
		g.Approve = []string{"edit"}
		w.svc.Chats = editFails{w.eng, c.err}
		res, err := w.svc.ChatEdit(w.as(g), g, "U1", "user:502", 1, app.EditRequest{Text: "new"})
		if err != nil {
			t.Fatal(err)
		}
		w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		if r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID); r.State != c.state || strings.Contains(f.editText, "Nothing was done") != (c.state == approval.Failed) {
			t.Errorf("%s: %s, the card %q", name, r.State, f.editText)
		}
	}
}

type editFails struct {
	*fake.Engine
	err error
}

func (e editFails) EditMessage(context.Context, engine.Account, string, int, string) error {
	return e.err
}

// An approved press is told to the owner when Telegram has answered, and one
// that the service was at when it stopped is never made again.
func TestAnApprovedPressIsMadeOnce(t *testing.T) {
	w, f, g := approvalWorld(t)
	g.Scopes, g.Bots, g.Approve = append([]string{policy.ScopeInteract}, g.Scopes...), []string{"*"}, []string{"press"}
	w.svc.AnswerGrace = time.Millisecond
	first, err := w.svc.BotSend(w.as(g), g, "U1", shop, app.BotSend{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	m, b := find(t, first.Messages, "Plans")
	presses, reads := 0, 0
	h := &timeline{Engine: w.eng}
	h.press = func() (engine.CallbackAnswer, error) {
		presses++
		time.Sleep(50 * time.Millisecond)
		return engine.CallbackAnswer{Text: "ok"}, nil
	}
	var mu sync.Mutex
	h.read = func() ([]engine.ChatMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads > 1 {
			return []engine.ChatMessage{{ID: 9999, Text: "news"}}, nil
		}
		return nil, nil
	}
	w.svc.Chats = h
	ask := func() string {
		t.Helper()
		res, err := w.svc.BotPress(w.as(g), g, "U1", shop, app.BotPress{MessageID: m.ID, Row: b.Row, Column: b.Column, Expect: "Plans"})
		if err != nil || res.State != app.PendingApproval {
			t.Fatalf("%+v %v", res, err)
		}
		return res.ApprovalID
	}
	id := ask()
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r, _ := w.svc.Approvals.Get(ctx, id); r.State != approval.Done || presses != 1 {
		t.Errorf("%s after %d presses", r.State, presses)
	}

	id = ask()
	if _, done, err := w.svc.Approvals.Approve(ctx, id); !done || err != nil {
		t.Fatal(err)
	}
	held, err := w.svc.Actions.Begin(ctx, journal.New{Tenant: "T1", Account: "U1", Caller: g.Name, Kind: "press", Bot: shop})
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.svc.Approvals.CarryOut(ctx, id, held.ID)
	if err = errors.Join(err, held.Attempt(ctx, 0)); err != nil {
		t.Fatal(err)
	}
	w.restart()
	w.svc.SweepApprovals(ctx)
	if r, _ := w.svc.Approvals.Get(ctx, id); r.State != approval.Uncertain || presses != 1 {
		t.Errorf("after a restart: %s, %d presses", r.State, presses)
	}
}

func TestARefusedSendCostsNothing(t *testing.T) {
	w := sendWorld(t)
	w.svc.Caps = caps.New(w.db, w.clk.Now)
	g := sender
	g.Caps = caps.Limits{PerDay: 1, NewPerDay: 1}
	step(w, func(int, func() (int, error)) (int, error) { return 0, engine.FloodWait{Wait: time.Second} })
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}); app.Code(err) != "flood_wait" {
		t.Fatal(err)
	}
	if n := rows(t, w, `SELECT (SELECT count(*) FROM cap_use) + (SELECT count(*) FROM cap_recipient)`); n != 0 {
		t.Errorf("%d charges are left", n)
	}
}

// A request without a key is taken up again by the action that it had.
func TestAnApprovedSendWithoutAKeyGoesOnAfterARestart(t *testing.T) {
	w, f, g := approvalWorld(t)
	stopping, stop := context.WithCancel(ctx)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 {
			_, _ = next()
			stop()
			return 0, context.Canceled
		}
		return next()
	})
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: letters(3)})
	if err != nil {
		t.Fatal(err)
	}
	w.svc.HandlePress(stopping, cardBot, cardPress(t, f, true))
	w.restart()
	w.svc.SweepApprovals(ctx)
	if r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID); r.State != approval.Done || h.arrived() != "ABC" {
		t.Errorf("%s, arrived %s", r.State, h.arrived())
	}
}

// A text is kept for a time after it was finished, however long that took.
func TestAKeyThatWasFinishedLateIsRemembered(t *testing.T) {
	w := sendWorld(t)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 {
			return 0, engine.FloodWait{Wait: time.Minute}
		}
		return next()
	})
	if _, err := sendLetters(w, 2); app.Code(err) != "partly_sent" {
		t.Fatal(err)
	}
	w.later(31 * 24 * time.Hour)
	if res, err := sendLetters(w, 2); err != nil || res.State != app.ActionDone {
		t.Fatal(res, err)
	}
	w.clk.Add(61 * time.Minute)
	if res, err := sendLetters(w, 2); err != nil || !res.Repeated || h.arrived() != "AB" {
		t.Errorf("an hour later: %+v %v, arrived %s", res, err, h.arrived())
	}
	w.later(31 * 24 * time.Hour)
	if res, err := sendLetters(w, 2); err != nil || res.Repeated {
		t.Errorf("long after its end: %+v %v", res, err)
	}
}

// A clock that was ahead makes an old request look new, or not made yet.
func TestAClockThatWasAheadDoesNotMakeAnOldRequestNew(t *testing.T) {
	for name, c := range map[string]struct {
		ahead, then time.Duration
		asks        bool
	}{
		"a month ahead, ten days later": {30 * 24 * time.Hour, 10 * 24 * time.Hour, false},
		"a minute ahead, at once":       {time.Minute, 0, true},
	} {
		w := sendWorld(t)
		h := step(w, func(int, func() (int, error)) (int, error) { return 0, errReset })
		w.clk.Add(c.ahead)
		if res, _ := sendLetters(w, 1); res.State != app.ActionUncertain {
			t.Fatal(res)
		}
		before := h.n
		w.clk.Add(c.then - c.ahead)
		if res, err := sendLetters(w, 1); err != nil || res.State != app.ActionUncertain || (h.n > before) != c.asks {
			t.Errorf("%s: %+v %v, %d more requests", name, res, err, h.n-before)
		}
	}
}

// What nobody asks about again does not keep its text for ever.
func TestTheTextOfAnUnansweredSendGoesAfterADay(t *testing.T) {
	w := sendWorld(t)
	h := step(w, func(n int, next func() (int, error)) (int, error) {
		if n == 2 || n == 3 {
			return 0, errReset
		}
		return next()
	})
	if res, _ := sendLetters(w, 3); res.State != app.ActionUncertain {
		t.Fatal(res)
	}
	partly := app.ChatSendRequest{Text: letters(2), IdempotencyKey: "partly"}
	h.send = func(_ int, next func() (int, error)) (int, error) {
		if h.n == 5 {
			return 0, engine.FloodWait{Wait: time.Second}
		}
		return next()
	}
	if _, err := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", partly); app.Code(err) != "partly_sent" {
		t.Fatal(err)
	}
	w.later(25 * time.Hour)
	if n := rows(t, w, `SELECT count(*) FROM action_part p JOIN bot_action a ON a.id = p.action_id WHERE a.idem_key = 'k' AND body <> ''`); n != 0 {
		t.Errorf("%d messages are kept", n)
	}
	// It still says how far it came, and the partly sent one can still go on.
	if res, err := sendLetters(w, 3); err != nil || res.State != app.ActionUncertain || len(res.MessageIDs) != 1 || res.Parts != 3 {
		t.Errorf("%+v %v", res, err)
	}
	if res, err := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", partly); err != nil || res.State != app.ActionDone {
		t.Errorf("the partly sent one: %+v %v", res, err)
	}
}

// later lets time pass, with the retention pass at its end.
func (w *world) later(d time.Duration) {
	w.t.Helper()
	w.clk.Add(d)
	if err := maintain.Round(ctx, w.db, maintain.Retention{Actions: 30 * 24 * time.Hour}, w.clk.Now(), slog.New(slog.DiscardHandler)); err != nil {
		w.t.Fatal(err)
	}
}
