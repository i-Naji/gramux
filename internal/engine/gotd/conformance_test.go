package gotd_test

import (
	"errors"
	"github.com/i-Naji/gramux/internal/engine/botscript"
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/enginetest"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/fixture"
)

// The adapter talks to a scripted server through gotd's generated client, so
// every request and reply crosses the real TL encoding.
func TestGotdAdapterSatisfiesTheEngineContract(t *testing.T) {
	enginetest.Run(t, "../../../testdata/fixture.json", func(t *testing.T, f *fixture.Fixture) engine.Research {
		lane, err := script.Open(f, filepath.Join(t.TempDir(), "svc.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(lane.Close)
		return lane.Engine
	})
}

func TestGotdAdapterTalksToTheScriptedBot(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	t2 := engine.Account{Tenant: "T2", User: "U2"}
	enginetest.RunBotChat(t, l.Engine, t1, t2)
	// Telegram limits how often a name may be resolved: once is enough.
	if n := l.Servers[t1].Calls()["resolve_bot"]; n != 1 {
		t.Errorf("the bot's name was resolved %d times, want 1", n)
	}
}

// A press reaches the bot even when the bot does not answer in time. That is
// not a failure and must not invite a second press.
func TestAPressTheBotDoesNotAnswerIsReportedAsDelivered(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	const bot = "@shop_bot"
	if _, err := l.Engine.StartBot(ctx, t1, bot, 1, ""); err != nil {
		t.Fatal(err)
	}
	ms, err := l.Engine.BotMessages(ctx, t1, bot, 0, 10)
	if err != nil || len(ms) != 2 {
		t.Fatalf("messages: %+v %v", ms, err)
	}
	if _, err := l.Engine.PressButton(ctx, t1, bot, ms[1].ID, 0, 0, "Plans", ""); err != nil {
		t.Fatal(err)
	}
	l.Servers[t1].SilenceNextCallback()
	ans, err := l.Engine.PressButton(ctx, t1, bot, ms[1].ID, 0, 0, "1 month", "")
	if err != nil || !ans.NoAnswer {
		t.Fatalf("a press with no answer: %+v %v, want delivered with no answer", ans, err)
	}
	if n := l.Servers[t1].Bot().Orders(); n != 1 {
		t.Errorf("the bot took %d orders, want 1", n)
	}
}

// Buttons that would do more than send a callback are shown as "other" and
// cannot be pressed.
func TestButtonsThatAreNotPlainCallbacksCannotBePressed(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	const bot = "@shop_bot"
	id := l.Servers[t1].BotSays("Pay or log in:", "buy", "login", "password", "webapp")
	if _, err := l.Engine.ResolveBot(ctx, t1, bot); err != nil {
		t.Fatal(err)
	}
	ms, err := l.Engine.BotMessages(ctx, t1, bot, 0, 10)
	if err != nil || len(ms) != 1 || len(ms[0].Buttons) != 1 || len(ms[0].Buttons[0]) != 4 {
		t.Fatalf("messages: %+v %v", ms, err)
	}
	for col, b := range ms[0].Buttons[0] {
		if b.Kind != engine.ButtonOther {
			t.Errorf("button %q is %q, want other", b.Text, b.Kind)
		}
		if _, err := l.Engine.PressButton(ctx, t1, bot, id, 0, col, b.Text, ""); !errors.Is(err, engine.ErrRejected) {
			t.Errorf("pressing %q: %v, want ErrRejected", b.Text, err)
		}
	}
	if n := l.Servers[t1].Calls()["bot_callback"]; n != 0 {
		t.Errorf("%d callbacks reached Telegram", n)
	}
}

// Message IDs are shared across an account's private chats. Naming a bot
// must not let a caller press a button in some other chat.
func TestAMessageOfAnotherChatCannotBePressedThroughABot(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	id := l.Servers[t1].PersonSays("Confirm the transfer?", "Yes")
	if _, err := l.Engine.PressButton(ctx, t1, "@shop_bot", id, 0, 0, "Yes", ""); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("pressing a button in another chat: %v, want ErrNotFound", err)
	}
	if n := l.Servers[t1].Calls()["bot_callback"]; n != 0 {
		t.Errorf("%d callbacks reached Telegram", n)
	}
}

// A failure while the button is looked at again is before the press: it
// says so, and nothing reached the bot.
func TestAPressThatFailsBeforeItIsSentSaysSo(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	const bot = "@shop_bot"
	if _, err := l.Engine.StartBot(ctx, t1, bot, 1, ""); err != nil {
		t.Fatal(err)
	}
	ms, _ := l.Engine.BotMessages(ctx, t1, bot, 0, 10)
	l.Servers[t1].FailNextGetMessages()
	if _, err := l.Engine.PressButton(ctx, t1, bot, ms[1].ID, 0, 0, "Plans", ""); !errors.Is(err, engine.ErrNotSent) {
		t.Errorf("a press whose check failed: %v, want ErrNotSent", err)
	}
	if n := l.Servers[t1].Calls()["bot_callback"]; n != 0 {
		t.Errorf("%d callbacks reached Telegram", n)
	}
	// A failure of the press itself promises nothing either way.
	l.Servers[t1].FailNextCallback()
	if _, err := l.Engine.PressButton(ctx, t1, bot, ms[1].ID, 0, 0, "Plans", ""); err == nil || errors.Is(err, engine.ErrNotSent) || errors.Is(err, engine.ErrRejected) {
		t.Errorf("a press Telegram failed to answer: %v, want an error that is neither not-sent nor rejected", err)
	}
}

// Telegram limits how often names may be looked up. A name that is not a
// bot's is not asked about again at once.
func TestANameThatIsNotABotIsNotLookedUpAgainAtOnce(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	for i := 0; i < 3; i++ {
		if _, err := l.Engine.ResolveBot(ctx, t1, "@nobody_bot"); !errors.Is(err, engine.ErrNotFound) {
			t.Fatalf("lookup %d of a free name: %v", i+1, err)
		}
		if _, err := l.Engine.BotMessages(ctx, t1, "@"+botscript.Person, 0, 5); !errors.Is(err, engine.ErrNotFound) {
			t.Fatalf("lookup %d of a person: %v", i+1, err)
		}
	}
	calls := l.Servers[t1].Calls()
	if calls["resolve_unknown"] != 1 || calls["resolve_person"] != 1 {
		t.Errorf("lookups: %d of the free name, %d of the person, want 1 each", calls["resolve_unknown"], calls["resolve_person"])
	}
	// Another account has its own view.
	t2 := engine.Account{Tenant: "T2", User: "U2"}
	if _, err := l.Engine.ResolveBot(ctx, t2, "@nobody_bot"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	if n := l.Servers[t2].Calls()["resolve_unknown"]; n != 1 {
		t.Errorf("the second account looked the name up %d times, want 1", n)
	}
}

// The service's own cards are answered by a person. Which bot shows the button
// does not matter: what it carries does.
func TestAButtonOfAnApprovalCardIsNotPressed(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	id := srv.BotSays("Approval needed", "approve", "login")
	if info, err := l.Engine.ResolveBot(ctx, t1, "@shop_bot"); err != nil || info.ID != "user:7777" {
		t.Errorf("the bot: %+v %v", info, err)
	}
	if _, err := l.Engine.PressButton(ctx, t1, "@shop_bot", id, 0, 0, "✅ Approve", ""); !errors.Is(err, engine.ErrReserved) {
		t.Errorf("the press: %v", err)
	}
	if n := srv.Calls()["bot_callback"]; n != 0 {
		t.Errorf("%d presses reached the bot", n)
	}
}

func TestHistoryConformance(t *testing.T) {
	l, srv := listedLane(t)
	srv.GiveHistory(501, 8)
	enginetest.RunHistory(t, l.Engine, t1, "user:501")
}
