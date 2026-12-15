package app_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

type fakeBotWriter struct {
	mu       sync.Mutex
	sends    int
	buttons  [][]engine.OutButton
	edited   [][]engine.OutButton
	editText string
	edits    []string // the texts of all edits
	deleted  []int
	lastBot  engine.Account
	lastChat string
	lastText string
	commands []engine.BotCommand
	after    func() // runs after each message
	// fail, when set, is asked what comes of the n-th message.
	fail func(n int, id int64, text string) error
	// editErr is what each edit answers.
	editErr error
}

func (f *fakeBotWriter) SendTo(_ context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.after != nil {
		defer f.after()
	}
	f.sends++
	if f.fail != nil {
		if err := f.fail(f.sends, id, text); err != nil {
			return 0, err
		}
	}
	f.buttons, f.lastBot, f.lastChat, f.lastText = o.Buttons, a, chat, text
	return 900 + f.sends, nil
}

// sent is how many sends there were, and the last text.
func (f *fakeBotWriter) sent() (int, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sends, f.lastText
}
func (f *fakeBotWriter) EditMessage(context.Context, engine.Account, string, int, string) error {
	return nil
}
func (f *fakeBotWriter) BotEdit(_ context.Context, _ engine.Account, _ string, _ int, text string, _ []format.Entity, b [][]engine.OutButton) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edited, f.editText = b, text
	f.edits = append(f.edits, text)
	return f.editErr
}
func (f *fakeBotWriter) DeleteMessages(_ context.Context, _ engine.Account, _ string, ids []int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, ids...)
	return nil
}
func (f *fakeBotWriter) React(context.Context, engine.Account, string, int, string) error { return nil }
func (f *fakeBotWriter) SetCommands(_ context.Context, _ engine.Account, c []engine.BotCommand) error {
	f.commands = c
	return nil
}
func (f *fakeBotWriter) BotUsername(engine.Account) string { return "helper_demo_bot" }
func (f *fakeBotWriter) BotChat(engine.Account) string     { return "user:8000" }

var botAgent = policy.Grant{Name: "botagent", Tenant: "T1", Accounts: []string{"U1"},
	Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend}, ReadChats: []string{"user:42"}, SendTo: []string{"user:42"}}

func botWriterWorld(t *testing.T) (*world, *fakeBotWriter) {
	t.Helper()
	w := newWorld(t)
	u1 := engine.Account{Tenant: "T1", User: "U1"}
	f := &fakeBotWriter{}
	w.svc.Chats = w.eng
	w.svc.Actions = journal.NewStore(w.db, w.clk.Now)
	w.svc.Audit = audit.New(w.db, w.clk.Now)
	w.svc.Bots, w.svc.BotStore, w.svc.BotWriter = map[engine.Account]bool{u1: true}, botstore.New(w.db, w.clk.Now), f
	return w, f
}

func TestABotSendsThroughTheJournalWithButtons(t *testing.T) {
	w, f := botWriterWorld(t)
	buttons := [][]engine.OutButton{{{Text: "Yes", Data: "y"}, {Text: "Docs", URL: "https://example.org"}}}
	req := app.ChatSendRequest{Text: "approve?", IdempotencyKey: "b1", Buttons: buttons}
	res, err := w.svc.ChatSend(ctx, botAgent, "U1", "user:42", req)
	if err != nil || res.MessageID != 901 || len(f.buttons) != 1 || f.buttons[0][1].URL == "" {
		t.Fatalf("send: %+v %v %+v", res, err, f.buttons)
	}
	if again, _ := w.svc.ChatSend(ctx, botAgent, "U1", "user:42", req); !again.Repeated || f.sends != 1 {
		t.Errorf("the same key sent twice: %+v, %d sends", again, f.sends)
	}
	var input *app.InputError
	for name, b := range map[string][][]engine.OutButton{
		"no text":   {{{Data: "x"}}},
		"both":      {{{Text: "a", Data: "x", URL: "https://x.org"}}},
		"neither":   {{{Text: "a"}}},
		"long data": {{{Text: "a", Data: string(make([]byte, 65))}}},
		"bad url":   {{{Text: "a", URL: "javascript:alert(1)"}}},
		"empty row": {{}},
		"approval":  {{{Text: "✅ Approve", Data: "apv:y:abc:def"}}}, // only Gramux makes those
	} {
		if _, err := w.svc.ChatSend(ctx, botAgent, "U1", "user:42", app.ChatSendRequest{Text: "x", IdempotencyKey: "k-" + name, Buttons: b}); !errors.As(err, &input) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := w.svc.ChatSend(ctx, botAgent, "U1", "user:42", app.ChatSendRequest{Text: "x", IdempotencyKey: "later", SendAt: w.clk.Now().Add(time.Hour)}); !errors.As(err, &input) {
		t.Errorf("a bot scheduling: %v", err)
	}
	// Edits carry buttons too; an empty list removes them.
	if _, err := w.svc.ChatEdit(ctx, botAgent, "U1", "user:42", 901, app.EditRequest{Text: "approved", Buttons: [][]engine.OutButton{}}); err != nil || f.edited == nil {
		t.Errorf("edit: %v %v", err, f.edited)
	}
	if v := w.svc.Access(botAgent); v.Accounts[0].Link != "https://t.me/helper_demo_bot" {
		t.Errorf("link: %+v", v.Accounts)
	}
}

func TestAPersonsAccountSendsNoButtons(t *testing.T) {
	w := sendWorld(t)
	_, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "p1", Buttons: [][]engine.OutButton{{{Text: "a", Data: "b"}}}})
	var input *app.InputError
	if !errors.As(err, &input) || input.Field != "buttons" {
		t.Errorf("buttons from a person: %v", err)
	}
}

func TestTheBotsCommandMenuAndPresses(t *testing.T) {
	w, f := botWriterWorld(t)
	cmds := []engine.BotCommand{{Command: "digest", Description: "Summarize my groups"}}
	if _, err := w.svc.BotCommandsSet(ctx, botAgent, "U1", cmds); err != nil || len(f.commands) != 1 {
		t.Fatalf("commands: %v %+v", err, f.commands)
	}
	var input *app.InputError
	for _, bad := range [][]engine.BotCommand{{{Command: "/digest", Description: "x"}}, {{Command: "Digest", Description: "x"}}, {{Command: "ok", Description: ""}}} {
		if _, err := w.svc.BotCommandsSet(ctx, botAgent, "U1", bad); !errors.As(err, &input) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	reader := botAgent
	reader.Scopes = []string{policy.ScopeChats, policy.ScopeRead}
	reader.SendTo = nil
	if _, err := w.svc.BotCommandsSet(ctx, reader, "U1", cmds); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a read-only token set commands: %v", err)
	}
	if entries, _ := w.svc.AuditOwn(ctx, botAgent, app.AuditQuery{}); len(entries.Entries) == 0 || entries.Entries[0].Action != "commands set" {
		t.Errorf("audit: %+v", entries.Entries)
	}
	u1 := engine.Account{Tenant: "T1", User: "U1"}
	w.svc.BotStore.KeepPress(ctx, u1, botstore.Press{Chat: "user:42", Message: 901, FromID: "user:42", Data: "y"})
	v, err := w.svc.BotPresses(ctx, botAgent, "U1", "user:42", 0, 0)
	if err != nil || len(v.Presses) != 1 || v.Presses[0].Data != "y" || v.Next != v.Presses[0].ID {
		t.Fatalf("presses: %+v %v", v, err)
	}
	if v, _ := w.svc.BotPresses(ctx, botAgent, "U1", "user:42", v.Next, 0); len(v.Presses) != 0 {
		t.Errorf("after next: %+v", v)
	}
	if _, err := w.svc.BotPresses(ctx, botAgent, "U1", "user:7", 0, 0); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("presses in a chat outside the grant: %v", err)
	}
}

func (f *fakeBotWriter) Upload(_ context.Context, _ engine.Account, _ string, of engine.OutFile) (engine.Upload, error) {
	return engine.Upload{Handle: of.Name}, nil
}
func (f *fakeBotWriter) SendFile(_ context.Context, _ engine.Account, chat string, _ int64, _ engine.Upload, caption string, _ engine.SendOptions) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends++
	f.lastChat, f.lastText = chat, caption
	return 900 + f.sends, nil
}
func (f *fakeBotWriter) SendPoll(_ context.Context, _ engine.Account, chat string, _ int64, p engine.OutPoll, _ engine.SendOptions) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends++
	f.lastChat, f.lastText = chat, p.Question
	return 900 + f.sends, nil
}

func TestABotSendsPollsAsItself(t *testing.T) {
	w := sendWorld(t)
	f := &fakeBotWriter{}
	bot := engine.Account{Tenant: "T1", User: "U1"}
	w.svc.Bots = map[engine.Account]bool{bot: true}
	w.svc.BotWriter, w.svc.BotStore = f, botstore.New(w.db, w.clk.Now)
	g := policy.Grant{Name: "b", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend}, SendTo: []string{"user:502"}}
	res, err := w.svc.PollSend(ctx, g, "U1", "user:502", app.PollRequest{Question: "Lunch?", Options: []string{"yes", "no"}, IdempotencyKey: "p1"})
	if err != nil || res.MessageID == 0 || f.lastText != "Lunch?" || w.eng.SentTo("user:502") != 0 {
		t.Errorf("a bot's poll: %+v %v %q", res, err, f.lastText)
	}
}

func (f *fakeBotWriter) AnswerInline(_ context.Context, _ engine.Account, _ int64, r []engine.InlineArticle, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastText = r[0].Text
	return nil
}
func (f *fakeBotWriter) DecideJoin(_ context.Context, _ engine.Account, chat, user string, approve bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastChat = chat + " " + user
	return nil
}

func TestBotEventsFollowTheReadList(t *testing.T) {
	w := sendWorld(t)
	f := &fakeBotWriter{}
	bot := engine.Account{Tenant: "T1", User: "U1"}
	w.svc.Bots = map[engine.Account]bool{bot: true}
	w.svc.BotWriter, w.svc.BotStore = f, botstore.New(w.db, w.clk.Now)
	for _, e := range []botstore.Event{{Kind: "inline_query", FromID: "user:42", Data: "weather", QueryID: "77"},
		{Kind: "joined", Chat: "channel:700", FromID: "user:9"}, {Kind: "joined", Chat: "channel:800", FromID: "user:9"}} {
		if err := w.svc.BotStore.KeepEvent(ctx, bot, e); err != nil {
			t.Fatal(err)
		}
	}
	g := policy.Grant{Name: "b", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend},
		ReadChats: []string{"channel:700", "user:42"}, SendTo: []string{"channel:700"}}
	v, err := w.svc.BotEvents(ctx, g, "U1", 0, 0)
	if err != nil || len(v.Events) != 2 || v.Events[1].Chat != "channel:700" || v.Next != 3 {
		t.Fatalf("events: %+v %v", v, err)
	}
	if _, err := w.svc.InlineAnswer(ctx, g, "U1", "77", []engine.InlineArticle{{Title: "Sunny", Text: "☀️ 24°C"}}, 0); err != nil || f.lastText != "☀️ 24°C" {
		t.Errorf("inline answer: %v %q", err, f.lastText)
	}
	if _, err := w.svc.InlineAnswer(ctx, g, "U1", "77", nil, 0); app.Code(err) != "invalid_request" {
		t.Errorf("no results: %v", err)
	}
	if _, err := w.svc.JoinDecide(ctx, g, "U1", "channel:700", "user:9", true); err != nil || f.lastChat != "channel:700 user:9" {
		t.Errorf("join: %v %q", err, f.lastChat)
	}
	if _, err := w.svc.JoinDecide(ctx, g, "U1", "channel:800", "user:9", true); app.Code(err) != "forbidden" {
		t.Errorf("a chat off the send list: %v", err)
	}
}
