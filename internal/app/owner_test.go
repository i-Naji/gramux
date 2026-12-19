package app_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/testkit"
)

var ownerBot = engine.Account{Tenant: "T1", User: "mybot"}

var agentWithOwner = policy.Grant{Name: "helper", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeOwner}}

func ownerWorld(t *testing.T) (*world, *fakeBotWriter) {
	t.Helper()
	w := sendWorld(t)
	f := &fakeBotWriter{}
	w.svc.BotWriter, w.svc.BotStore, w.svc.OwnerBots = f, botstore.New(w.db, w.clk.Now), map[string]engine.Account{"T1": ownerBot}
	if _, err := w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T1', 'mybot', 42, 1)`); err != nil {
		t.Fatal(err)
	}
	w.svc.Identities = identity.New(w.db)
	w.isUser(ownerBot, 800)
	return w, f
}

// owner writes to the bot or presses one of its buttons.
func ownerSays(t *testing.T, w *world, id int, text string) {
	t.Helper()
	if err := w.svc.BotStore.Keep(ctx, ownerBot, []botstore.Incoming{{Chat: "user:42", Kind: "user",
		Msg: engine.ChatMessage{ID: id, Date: w.clk.Now(), Text: text, FromID: "user:42"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestNotifyTheOwnerOnce(t *testing.T) {
	w, f := ownerWorld(t)
	res, err := w.svc.NotifyOwner(ctx, agentWithOwner, app.OwnerMessage{Text: "**Digest ready**", Format: "markdown", IdempotencyKey: "n1"})
	if err != nil || res.MessageID == 0 || f.lastChat != "user:42" || f.lastText != "Digest ready" {
		t.Fatalf("notify: %+v %v %q", res, err, f.lastText)
	}
	if again, _ := w.svc.NotifyOwner(ctx, agentWithOwner, app.OwnerMessage{Text: "**Digest ready**", Format: "markdown", IdempotencyKey: "n1"}); !again.Repeated || f.sends != 1 {
		t.Errorf("the same key notified twice: %+v", again)
	}
	noScope := agentWithOwner
	noScope.Scopes = []string{policy.ScopeChats}
	if _, err := w.svc.NotifyOwner(ctx, noScope, app.OwnerMessage{Text: "x", IdempotencyKey: "n2"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("without the owner scope: %v", err)
	}
	elsewhere := agentWithOwner
	elsewhere.Tenant = "T2"
	if _, err := w.svc.NotifyOwner(ctx, elsewhere, app.OwnerMessage{Text: "x", IdempotencyKey: "n3"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("another tenant: %v", err)
	}
}

func TestAskTheOwnerAndGetTheirAnswer(t *testing.T) {
	w, f := ownerWorld(t)
	ask := app.Ask{Question: "Send the digest to the team?", Options: []string{"Yes", "No"}, IdempotencyKey: "q1"}
	v, err := w.svc.AskOwner(ctx, agentWithOwner, ask)
	if err != nil || v.State != "waiting" || v.AskID == 0 || len(f.buttons) != 1 || len(f.buttons[0]) != 2 || f.buttons[0][1].Text != "No" {
		t.Fatalf("asked: %+v %v %+v", v, err, f.buttons)
	}
	// The owner presses "No"; asking again with the key collects it without
	// asking twice.
	w.svc.BotStore.KeepPress(ctx, ownerBot, botstore.Press{Chat: "user:42", Message: v.AskID, FromID: "user:42", Data: f.buttons[0][1].Data})
	select {
	case <-w.svc.BotStore.QuestionEnded:
	default:
		t.Fatal("no wake-up after the button press")
	}
	f.editErr = errors.New("disconnected")
	w.svc.SweepQuestions(ctx)
	w.svc.BotStore = botstore.New(w.db, w.clk.Now)
	f.editErr = nil
	w.svc.SweepQuestions(ctx)
	if len(f.edits) != 2 || !strings.HasPrefix(f.editText, "💬 Answered: No") || !strings.Contains(f.editText, ask.Question) || f.edited != nil {
		t.Fatal(f.edits)
	}
	again, err := w.svc.AskOwner(ctx, agentWithOwner, ask)
	if err != nil || again.State != "answered" || again.Choice != "No" || *again.Index != 1 || f.sends != 1 {
		t.Errorf("answered by a press: %+v %v, %d sends", again, err, f.sends)
	}
	// A question without options takes the owner's next message.
	free, _ := w.svc.AskOwner(ctx, agentWithOwner, app.Ask{Question: "What should I call it?", IdempotencyKey: "q2"})
	ownerSays(t, w, free.AskID+1, "Weekly brief")
	answered, err := w.svc.AskOwner(ctx, agentWithOwner, app.Ask{Question: "What should I call it?", IdempotencyKey: "q2", WaitSeconds: 1})
	if err != nil || answered.Text != "Weekly brief" {
		t.Errorf("a typed answer: %+v %v", answered, err)
	}
	if _, err := w.svc.AskOwner(ctx, agentWithOwner, app.Ask{Question: "x", IdempotencyKey: "q3", Options: make([]string, 9)}); err == nil {
		t.Error("nine options accepted")
	}
}

func TestWaitForTheOwnersMessagesOnly(t *testing.T) {
	w, _ := ownerWorld(t)
	ownerSays(t, w, 5, "/digest")
	w.svc.BotStore.KeepPress(ctx, ownerBot, botstore.Press{Chat: "user:42", Message: 3, FromID: "user:42", Data: "pick:a"})
	w.svc.BotStore.KeepPress(ctx, ownerBot, botstore.Press{Chat: "user:42", Message: 3, FromID: "user:666", Data: "pick:b"})
	v, err := w.svc.OwnerWait(ctx, agentWithOwner, 0, 0, 0)
	if err != nil || len(v.Messages) != 1 || v.Messages[0].Text != "/digest" || len(v.Presses) != 1 || v.Presses[0].Data != "pick:a" {
		t.Fatalf("owner wait: %+v %v", v, err)
	}
	if next, _ := w.svc.OwnerWait(ctx, agentWithOwner, v.NewestID, v.NextPress, 0); len(next.Messages)+len(next.Presses) != 0 {
		t.Errorf("after the cursors: %+v", next)
	}
	// Without a paired owner the channel says so.
	w.db.Exec(`DELETE FROM bot_owner`)
	start := time.Now()
	if _, err := w.svc.OwnerWait(ctx, agentWithOwner, 0, 0, 5); !errors.Is(err, app.ErrUnsupported) || time.Since(start) > time.Second {
		t.Errorf("without an owner: %v", err)
	}
}

func TestTheOwnersCommandsAndAStatusThatIsEdited(t *testing.T) {
	w, f := ownerWorld(t)
	ownerSays(t, w, 7, "/digest@helper_demo_bot last week")
	ownerSays(t, w, 8, "just a note")
	v, err := w.svc.OwnerWait(ctx, agentWithOwner, 0, 0, 0)
	if err != nil || len(v.Commands) != 1 || v.Commands[0].Command != "digest" || v.Commands[0].Args != "last week" || v.Commands[0].MessageID != 7 {
		t.Fatalf("commands: %+v %v", v.Commands, err)
	}
	first, err := w.svc.OwnerStatus(ctx, agentWithOwner, app.StatusRequest{Key: "digest", Text: "⏳ reading NAB"})
	if err != nil || first.State != "sent" || f.sends != 1 {
		t.Fatalf("first status: %+v %v", first, err)
	}
	second, err := w.svc.OwnerStatus(ctx, agentWithOwner, app.StatusRequest{Key: "digest", Text: "✅ done: 12 topics"})
	if err != nil || second.State != "edited" || second.MessageID != first.MessageID || f.sends != 1 || f.editText != "✅ done: 12 topics" {
		t.Errorf("second status: %+v %v %q", second, err, f.editText)
	}
	if _, err := w.svc.OwnerStatus(ctx, agentWithOwner, app.StatusRequest{Key: "no spaces", Text: "x"}); app.Code(err) != "invalid_request" {
		t.Errorf("a bad key: %v", err)
	}
}

func TestAlertRulesMatch(t *testing.T) {
	mention := app.AlertRule{Name: "me", Chats: []string{"*"}, Mentions: true}
	words := app.AlertRule{Name: "money", Chats: []string{"chat:5"}, Keywords: []string{"Invoice"}}
	alice := app.AlertRule{Name: "alice", Chats: []string{"*"}, From: []string{"user:501"}}
	all := app.AlertRule{Name: "all", Chats: []string{"user:9"}}
	cases := []struct {
		rule app.AlertRule
		chat string
		msg  engine.ChatMessage
		want bool
	}{
		{mention, "chat:5", engine.ChatMessage{MentionsMe: true}, true},
		{mention, "chat:5", engine.ChatMessage{}, false},
		{words, "chat:5", engine.ChatMessage{Text: "the invoice is late"}, true},
		{words, "chat:6", engine.ChatMessage{Text: "the invoice is late"}, false},
		{alice, "chat:5", engine.ChatMessage{FromID: "user:501", From: "Alice"}, true},
		{all, "user:9", engine.ChatMessage{Text: "hi"}, true},
		{all, "user:9", engine.ChatMessage{Text: "hi", Out: true}, false},
	}
	for i, c := range cases {
		if got := app.AlertMatchForTest(c.rule, c.chat, c.msg) != ""; got != c.want {
			t.Errorf("case %d: %v", i, got)
		}
	}
}

func TestAnAlertReachesTheOwner(t *testing.T) {
	w, f := ownerWorld(t)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rules := []app.AlertRule{{Name: "money", Account: engine.Account{Tenant: "T1", User: "U1"}, Chats: []string{"*"}, Keywords: []string{"invoice"}}}
	done := make(chan struct{})
	go func() { w.svc.RunAlerts(ctx, rules, slog.New(slog.DiscardHandler)); close(done) }()
	time.Sleep(100 * time.Millisecond) // the loop takes its cursor
	w.eng.Log.Add(
		engine.Change{Kind: engine.ChangeNew, Chat: "chat:601", ChatTitle: "Family", Message: &engine.ChatMessage{ID: 3, Text: "lunch?", From: "Bob"}},
		engine.Change{Kind: engine.ChangeNew, Chat: "channel:7", ChatTitle: "Shop", Message: &engine.ChatMessage{ID: 9, Text: "Your invoice is ready", From: "Shop"}},
	)
	testkit.Eventually(t, "the alert was sent", func() bool { n, _ := f.sent(); return n == 1 })
	cancel()
	<-done
	_, text := f.sent()
	if !strings.Contains(text, "money") || !strings.Contains(text, "Your invoice") || !strings.Contains(text, "https://t.me/c/7/9") || strings.Contains(text, "lunch") {
		t.Errorf("alert: %q", text)
	}
}

// The owner hears of an ended login once, through a bot that works.
func TestTheOwnerIsToldOfAnEndedLogin(t *testing.T) {
	w, f := ownerWorld(t)
	w.svc.LoginEnded(&engine.LoginEnded{Account: engine.Account{Tenant: "T1", User: "U1"}, Reason: "USER_DEACTIVATED", Source: engine.DesktopLogin})
	testkit.Eventually(t, "the owner was told", func() bool { n, _ := f.sent(); return n == 1 })
	if _, text := f.sent(); !strings.Contains(text, "U1") || !strings.Contains(text, "deleted") || !strings.Contains(text, "gramux account remove U1") {
		t.Errorf("told: %q", text)
	}
	// A tenant without a bot has nobody to tell.
	w.svc.LoginEnded(&engine.LoginEnded{Account: engine.Account{Tenant: "T9", User: "U1"}, Reason: "SESSION_REVOKED"})
	if n, _ := f.sent(); n != 1 {
		t.Errorf("%d messages", n)
	}
}

// stumbling panics on the first look at its change feed.
type stumbling struct {
	*fake.Engine
	looks atomic.Int32
}

func (s *stumbling) Changes(ctx context.Context, a engine.Account, cursor string, keep func(string) bool, wait time.Duration, limit int) (engine.ChangePage, error) {
	if s.looks.Add(1) == 1 {
		panic("odd change")
	}
	return s.Engine.Changes(ctx, a, cursor, keep, wait, limit)
}

func TestAlertsGoOnAfterAPanic(t *testing.T) {
	w, f := ownerWorld(t)
	e := &stumbling{Engine: w.eng}
	w.svc.Chats = e
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	began := time.Now()
	go func() {
		w.svc.RunAlerts(ctx, []app.AlertRule{{Name: "all", Account: engine.Account{Tenant: "T1", User: "U1"}, Chats: []string{"*"}}}, slog.New(slog.DiscardHandler))
		close(done)
	}()
	testkit.Eventually(t, "the feed was read again", func() bool { return e.looks.Load() >= 3 })
	if took := time.Since(began); took < time.Second {
		t.Errorf("read again after %s, without a pause", took)
	}
	w.eng.Log.Add(engine.Change{Kind: engine.ChangeNew, Chat: "chat:601", Message: &engine.ChatMessage{ID: 3, Text: "lunch?"}})
	testkit.Eventually(t, "the alert was sent", func() bool { n, _ := f.sent(); return n == 1 })
	cancel()
	<-done
}

// Without the number of the question nobody can tell an answer to it from what
// the owner wrote before.
func TestAQuestionThatMayNotHaveArrivedTakesNoAnswer(t *testing.T) {
	for name, errs := range map[string][]error{"no answer from Telegram": {errReset, errReset}, "a lost receipt": {errReset, engine.ErrDuplicateSend}} {
		w, f := ownerWorld(t)
		ownerSays(t, w, 5, "yes, of course")
		f.fail = func(n int, _ int64, _ string) error { return errs[min(n, len(errs))-1] }
		v, err := w.svc.AskOwner(w.as(agentWithOwner), agentWithOwner, app.Ask{Question: "Delete it all?", IdempotencyKey: "q"})
		if err != nil || v.State != "uncertain" || v.Text != "" {
			t.Errorf("%s: %+v %v", name, v, err)
		}
	}
}

// An alert that cannot be sent is tried again under the same number, and what
// the queue cannot hold is told once.
func TestAlertsAreTriedAgainAndLossesAreTold(t *testing.T) {
	w, f := ownerWorld(t)
	var mu sync.Mutex
	var ids []int64
	var texts []string
	f.fail = func(n int, id int64, text string) error {
		mu.Lock()
		defer mu.Unlock()
		ids, texts = append(ids, id), append(texts, text)
		if n == 1 {
			return errReset
		}
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		w.svc.RunAlerts(ctx, []app.AlertRule{{Name: "all", Account: u1, Chats: []string{"*"}}}, slog.New(slog.DiscardHandler))
		close(done)
	}()
	time.Sleep(100 * time.Millisecond) // the loop takes its cursor
	w.eng.Log.Add(engine.Change{Kind: engine.ChangeNew, Chat: "chat:601", Message: &engine.ChatMessage{ID: 3, Text: "lunch?"}},
		engine.Change{Kind: engine.ChangeGap, Reason: "too_long"}, engine.Change{Kind: engine.ChangeGap, Reason: "too_long"})
	testkit.Eventually(t, "the second try", func() bool { n, _ := f.sent(); return n >= 2 })
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if ids[0] != ids[1] || texts[0] != texts[1] {
		t.Errorf("tried under %v", ids)
	}
	if all := strings.Join(texts[1:], "\n"); strings.Count(all, "may be missing") > 1 {
		t.Errorf("told more than once: %q", all)
	}
}

func TestAnAnswerIsFoundBehindManyPresses(t *testing.T) {
	w, f := ownerWorld(t)
	for range 101 {
		w.svc.BotStore.KeepPress(ctx, ownerBot, botstore.Press{Chat: "user:42", Message: 3, FromID: "user:42", Data: "pick:a"})
	}
	in := app.Ask{Question: "Go?", Options: []string{"yes", "no"}, IdempotencyKey: "q"}
	v, err := w.svc.AskOwner(ctx, agentWithOwner, in)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.BotStore.KeepPress(ctx, ownerBot, botstore.Press{Chat: "user:42", Message: v.AskID, FromID: "user:42", Data: f.buttons[0][0].Data})
	if v, err = w.svc.AskOwner(ctx, agentWithOwner, in); err != nil || v.Choice != "yes" {
		t.Errorf("%+v %v", v, err)
	}
}

func TestOwnerQuestionIsolationAndClosure(t *testing.T) {
	w, f := ownerWorld(t)
	grant := agentWithOwner
	grant.Scopes = []string{policy.ScopeAsk}
	ask := func(key string, buttons bool) app.AskView {
		v, err := w.svc.AskOwner(ctx, grant, app.Ask{Question: "Proceed?", Options: []string{"Yes", "No"}, IdempotencyKey: key, ExpiresSeconds: 20, ButtonsOnly: buttons})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	a, b := ask("a", false), ask("b", false)
	ownerSays(t, w, 907, "ambiguous")
	reply := func(id, to int, text string) {
		if err := w.svc.BotStore.Keep(ctx, ownerBot, []botstore.Incoming{{Chat: "user:42", Msg: engine.ChatMessage{ID: id, FromID: "user:42", Date: w.clk.Now(), ReplyTo: to, Text: text}}}); err != nil {
			t.Fatal(err)
		}
	}
	reply(908, b.AskID, "second")
	ownerSays(t, w, 907, "ambiguous")
	if ask("a", false).State != "waiting" {
		t.Fatal("an ambiguous answer was reused")
	}
	reply(909, a.AskID, "first")
	if ask("a", false).Text != "first" || ask("b", false).Text != "second" {
		t.Fatal("answers crossed")
	}
	q := ask("c", true)
	reply(910, q.AskID, "Yes")
	if ask("c", true).State != "waiting" {
		t.Fatal("typed permission counted")
	}
	if err := w.svc.CancelAsk(ctx, grant, "c"); err != nil || ask("c", true).State != "cancelled" {
		t.Fatal("cancel", err)
	}
	expiring := ask("d", true)
	button := f.buttons[0][0].Data
	w.svc.BotStore = botstore.New(w.db, w.clk.Now)
	w.clk.Add(21 * time.Second)
	p := &botstore.Press{Chat: "user:42", FromID: "user:42", Message: expiring.AskID, Data: button}
	if err := w.svc.BotStore.Apply(ctx, ownerBot, []botstore.Item{{Press: p}}); err != nil || !p.Closed {
		t.Fatal("late press", err)
	}
	w.svc.SweepQuestions(ctx)
	if ask("d", true).State != "expired" || len(f.edited) != 0 || len(f.edits) != 4 || !strings.HasPrefix(f.editText, "⌛ Not answered") {
		t.Fatalf("expired cards: %v", f.edits)
	}
	w.svc.SweepQuestions(ctx)
	if len(f.edits) != 4 {
		t.Fatal("closed twice")
	}
	if _, err := w.svc.OwnerWait(ctx, grant, 0, 0, 0); !errors.Is(err, policy.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := w.svc.NotifyOwner(ctx, grant, app.OwnerMessage{}); !errors.Is(err, policy.ErrForbidden) {
		t.Fatal(err)
	}
}
