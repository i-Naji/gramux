package app_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/policy"
)

// stepped lets a test step into the engine's calls.
type stepped struct {
	*fake.Engine
	press func() (engine.CallbackAnswer, error)
}

func (h *stepped) BotMessages(context.Context, engine.Account, string, int, int) ([]engine.ChatMessage, error) {
	return nil, nil
}
func (h *stepped) ResolveBot(context.Context, engine.Account, string) (engine.BotInfo, error) {
	return engine.BotInfo{ID: "user:900", Username: "@cards_bot"}, nil
}
func (h *stepped) WatchBot(context.Context, engine.Account, string) (<-chan struct{}, func(), error) {
	return make(chan struct{}), func() {}, nil
}
func (h *stepped) PressButton(context.Context, engine.Account, string, int, int, int, string, string) (engine.CallbackAnswer, error) {
	return h.press()
}

func TestAnAgentCannotPressItsOwnApproval(t *testing.T) {
	w, f, g := approvalWorld(t)
	g.Scopes = append([]string{policy.ScopeInteract}, g.Scopes...)
	g.Bots = []string{"*"}
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "evil", IdempotencyKey: "a"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatal(res, err)
	}
	// U1 is the paired owner's own account: Telegram hands the bot a press from user:42.
	w.svc.Chats = &stepped{Engine: w.eng, press: func() (engine.CallbackAnswer, error) {
		w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		return engine.CallbackAnswer{}, nil
	}}
	_, err = w.svc.BotPress(w.as(g), g, "U1", "@cards_bot", app.BotPress{MessageID: 901, Expect: "✅ Approve", WaitSeconds: -1, IdempotencyKey: "p"})
	if app.Code(err) != "forbidden" {
		t.Errorf("the press: %v", err)
	}
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("the agent approved its own write: %d sent", n)
	}
}

func TestAReplyAfterTheExpiryApprovesNothing(t *testing.T) {
	w := sendWorld(t)
	w.svc.Approvals, w.svc.ApprovalsInSaved, w.svc.ApprovalWindow = approval.New(w.db, w.clk.Now), true, 10*time.Minute
	w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: "user:500", Kind: "user", Title: "Saved Messages"})
	g := sender
	g.Approve = []string{"send"}
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "late", IdempotencyKey: "s"}); err != nil {
		t.Fatal(err)
	}
	card := w.eng.LastSentID("user:500")
	w.clk.Add(5 * time.Hour)
	w.eng.ChatMessages = map[string][]engine.ChatMessage{"user:500": {{ID: card + 1, Text: "ok", ReplyTo: card, Out: true}}}
	w.svc.SweepApprovals(ctx)
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("sent %d, five hours after a ten-minute approval expired", n)
	}
}

func TestAConsentButtonGivesTheAccessItShows(t *testing.T) {
	w, f, _ := approvalWorld(t)
	d := &decider{}
	w.svc.OwnerBots = map[string]engine.Account{"T1": cardBot}
	w.svc.OAuth, w.svc.OAuthTenant = d, func() string { return "T1" }
	if err := w.svc.AskOAuth(ctx, "T1", "Claude", "https://x.test/cb", "K7QX", []app.Choice{{ID: "c1", Access: "reader"}, {ID: "c2", Access: "writer"}, {ID: "c3"}}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"reader", "writer", "Deny"} {
		b := f.buttons[i][0]
		if !strings.Contains(b.Text, want) || len(b.Data) > 64 {
			t.Errorf("button %d: %+v", i, b)
		}
		d.answers = nil
		w.svc.HandlePress(ctx, cardBot, botstore.Press{Chat: "user:42", FromID: "user:42", Data: b.Data})
		if len(d.answers) != 1 || d.answers[0] != "T1 c"+strconv.Itoa(i+1) {
			t.Errorf("the button for %s decided %q", want, d.answers)
		}
	}
}

// cardBotID is the Telegram user of the approval bot.
const cardBotID = 900

// guarded counts the calls that would change something at Telegram.
type guarded struct {
	*fake.Engine
	mu sync.Mutex
	n  int
}

func (e *guarded) count() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.n++
}

func (e *guarded) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	e.count()
	return e.Engine.SendTo(ctx, a, chat, id, text, o)
}
func (e *guarded) EditMessage(ctx context.Context, a engine.Account, chat string, id int, text string) error {
	e.count()
	return e.Engine.EditMessage(ctx, a, chat, id, text)
}
func (e *guarded) EditFormatted(ctx context.Context, a engine.Account, chat string, id int, text string, ents []format.Entity) error {
	e.count()
	return e.Engine.EditFormatted(ctx, a, chat, id, text, ents)
}
func (e *guarded) DeleteMessages(ctx context.Context, a engine.Account, chat string, ids []int) error {
	e.count()
	return e.Engine.DeleteMessages(ctx, a, chat, ids)
}
func (e *guarded) Forward(ctx context.Context, a engine.Account, from string, ids []int, to string, first int64) ([]int, error) {
	e.count()
	return e.Engine.Forward(ctx, a, from, ids, to, first)
}
func (e *guarded) Copy(ctx context.Context, a engine.Account, from string, ids []int, to string, first int64) ([]int, error) {
	e.count()
	return e.Engine.Copy(ctx, a, from, ids, to, first)
}
func (e *guarded) React(ctx context.Context, a engine.Account, chat string, id int, emoji string) error {
	e.count()
	return e.Engine.React(ctx, a, chat, id, emoji)
}
func (e *guarded) Upload(ctx context.Context, a engine.Account, chat string, f engine.OutFile) (engine.Upload, error) {
	e.count()
	return e.Engine.Upload(ctx, a, chat, f)
}
func (e *guarded) SendFile(ctx context.Context, a engine.Account, chat string, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error) {
	e.count()
	return e.Engine.SendFile(ctx, a, chat, id, up, caption, o)
}
func (e *guarded) SendAlbum(ctx context.Context, a engine.Account, chat string, id int64, ups []engine.Upload, caption string, o engine.SendOptions) ([]int, error) {
	e.count()
	return e.Engine.SendAlbum(ctx, a, chat, id, ups, caption, o)
}
func (e *guarded) SendPoll(ctx context.Context, a engine.Account, chat string, id int64, p engine.OutPoll, o engine.SendOptions) (int, error) {
	e.count()
	return e.Engine.SendPoll(ctx, a, chat, id, p, o)
}
func (e *guarded) SendCard(ctx context.Context, a engine.Account, chat string, id int64, c engine.Card, o engine.SendOptions) (int, int, error) {
	e.count()
	return e.Engine.SendCard(ctx, a, chat, id, c, o)
}
func (e *guarded) SendTables(ctx context.Context, a engine.Account, chat string, id int64, ts []engine.Table, o engine.SendOptions) (int, error) {
	e.count()
	return e.Engine.SendTables(ctx, a, chat, id, ts, o)
}
func (e *guarded) SendInline(ctx context.Context, a engine.Account, chat string, id int64, bot, query, result, title, digest string, o engine.SendOptions) (int, error) {
	e.count()
	return e.Engine.SendInline(ctx, a, chat, id, bot, query, result, title, digest, o)
}
func (e *guarded) SendScheduled(ctx context.Context, a engine.Account, chat string, ids []int) ([]int, error) {
	e.count()
	return e.Engine.SendScheduled(ctx, a, chat, ids)
}
func (e *guarded) DropScheduled(ctx context.Context, a engine.Account, chat string, ids []int) error {
	e.count()
	return e.Engine.DropScheduled(ctx, a, chat, ids)
}
func (e *guarded) SaveDraft(ctx context.Context, a engine.Account, chat, text string, replyTo int) error {
	e.count()
	return e.Engine.SaveDraft(ctx, a, chat, text, replyTo)
}
func (e *guarded) ShowDoing(ctx context.Context, a engine.Account, chat, what string) error {
	e.count()
	return e.Engine.ShowDoing(ctx, a, chat, what)
}
func (e *guarded) UnpinAll(ctx context.Context, a engine.Account, chat string) error {
	e.count()
	return e.Engine.UnpinAll(ctx, a, chat)
}
func (e *guarded) ClosePoll(ctx context.Context, a engine.Account, chat string, id int) error {
	e.count()
	return e.Engine.ClosePoll(ctx, a, chat, id)
}
func (e *guarded) Vote(ctx context.Context, a engine.Account, chat string, id int, options []int) error {
	e.count()
	return e.Engine.Vote(ctx, a, chat, id, options)
}
func (e *guarded) Pin(ctx context.Context, a engine.Account, chat string, id int, unpin bool) error {
	e.count()
	return e.Engine.Pin(ctx, a, chat, id, unpin)
}
func (e *guarded) Organize(ctx context.Context, a engine.Account, chat, op string, until time.Time) error {
	e.count()
	return e.Engine.Organize(ctx, a, chat, op, until)
}
func (e *guarded) MarkRead(ctx context.Context, a engine.Account, chat string, upTo int) error {
	e.count()
	return e.Engine.MarkRead(ctx, a, chat, upTo)
}
func (e *guarded) MarkUnread(ctx context.Context, a engine.Account, chat string) error {
	e.count()
	return e.Engine.MarkUnread(ctx, a, chat)
}
func (e *guarded) Admin(ctx context.Context, a engine.Account, op engine.AdminOp) (engine.AdminResult, error) {
	e.count()
	return e.Engine.Admin(ctx, a, op)
}
func (e *guarded) SendToBot(ctx context.Context, a engine.Account, bot string, id int64, text string) (int, error) {
	e.count()
	return e.Engine.SendToBot(ctx, a, bot, id, text)
}
func (e *guarded) PressButton(ctx context.Context, a engine.Account, bot string, msg, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	e.count()
	return e.Engine.PressButton(ctx, a, bot, msg, row, col, expect, digest)
}
func (e *guarded) StartBot(ctx context.Context, a engine.Account, bot string, id int64, param string) (int, error) {
	e.count()
	return e.Engine.StartBot(ctx, a, bot, id, param)
}

// isUser puts on record which Telegram user an account is.
func (w *world) isUser(a engine.Account, id int64) {
	w.t.Helper()
	if _, err := w.db.Exec(`INSERT INTO account_identity VALUES (?, ?, ?, '', 1) ON CONFLICT DO UPDATE SET tg_id = excluded.tg_id`, a.Tenant, a.User, id); err != nil {
		w.t.Fatal(err)
	}
}

// writing is a grant for every write in the chats.
func writing(account string, chats ...string) policy.Grant {
	return policy.Grant{Name: "agent", Tenant: "T1", Accounts: []string{account}, ReadChats: chats, SendTo: chats, Bots: []string{"*"},
		Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend, policy.ScopeDelete, policy.ScopeMark, policy.ScopeOrganize, policy.ScopeInteract, policy.ScopeAdmin}}
}

// target is what a write in the table below is about.
type target struct {
	account string
	chat    string
	msg     int // the message it names or answers
}

type write func(w *world, ctx context.Context, g policy.Grant, to target) error

var filed = app.FileSendRequest{Data: "aGk=", Name: "a.txt"}

// replies are the writes that can answer a message, and changes those that
// name one. Neither is everything that can be done to a chat: see wholeChat.
var (
	replies = map[string]write{
		"send": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatSend(ctx, g, to.account, to.chat, app.ChatSendRequest{Text: "ok", ReplyTo: to.msg})
			return err
		},
		"send later": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatSend(ctx, g, to.account, to.chat, app.ChatSendRequest{Text: "ok", ReplyTo: to.msg, SendAt: w.clk.Now().Add(time.Hour)})
			return err
		},
		"file": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			in := filed
			in.Caption, in.ReplyTo = "ok", to.msg
			_, err := w.svc.ChatSendFile(ctx, g, to.account, to.chat, in)
			return err
		},
		"album": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.AlbumSend(ctx, g, to.account, to.chat, app.AlbumRequest{Files: []app.FileSendRequest{filed, filed}, Caption: "ok", ReplyTo: to.msg})
			return err
		},
		"card": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.CardSend(ctx, g, to.account, to.chat, app.CardRequest{Card: engine.Card{Dice: "🎲"}, ReplyTo: to.msg})
			return err
		},
		"table": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.TablesSend(ctx, g, to.account, to.chat, app.TablesRequest{Tables: []engine.Table{{Columns: []string{"a"}, Rows: [][]string{{"ok"}}}}, ReplyTo: to.msg})
			return err
		},
		"inline send": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.InlineSend(ctx, g, to.account, to.chat, app.InlineSendRequest{Bot: "@shop_bot", Query: "x", ResultID: "a1", Title: "Cat", ReplyTo: to.msg})
			return err
		},
		"draft": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.DraftSave(ctx, g, to.account, to.chat, app.DraftRequest{Text: "ok", ReplyTo: to.msg, Replace: true})
			return err
		},
	}
	changes = map[string]write{
		"edit": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatEdit(ctx, g, to.account, to.chat, to.msg, app.EditRequest{Text: "ok"})
			return err
		},
		"edit with formatting": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatEdit(ctx, g, to.account, to.chat, to.msg, app.EditRequest{Text: "**ok**", Format: "markdown"})
			return err
		},
		"delete": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatDelete(ctx, g, to.account, to.chat, app.DeleteRequest{IDs: []int{to.msg}})
			return err
		},
		"react": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatReact(ctx, g, to.account, to.chat, to.msg, app.ReactRequest{Emoji: "👍"})
			return err
		},
		"pin": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.MessagePin(ctx, g, to.account, to.chat, to.msg, app.PinRequest{})
			return err
		},
		"unpin": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.MessagePin(ctx, g, to.account, to.chat, to.msg, app.PinRequest{Unpin: true})
			return err
		},
		"poll vote": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.PollVote(ctx, g, to.account, to.chat, to.msg, app.VoteRequest{Options: []int{0}})
			return err
		},
		"poll close": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.PollClose(ctx, g, to.account, to.chat, to.msg)
			return err
		},
		"forward from it": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatForward(ctx, g, to.account, "user:502", app.ForwardRequest{From: to.chat, IDs: []int{to.msg}})
			return err
		},
		"copy from it": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatForward(ctx, g, to.account, "user:502", app.ForwardRequest{From: to.chat, IDs: []int{to.msg}, Copy: true})
			return err
		},
	}
	// wholeChat are the writes that hide or change what is in a chat without
	// naming a message.
	wholeChat = map[string]write{
		"unpin all": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.UnpinAll(ctx, g, to.account, to.chat)
			return err
		},
		"archive": organizing(engine.Archive), "mute": organizing(engine.Mute), "leave": organizing(engine.Leave),
		"draft clear": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.DraftClear(ctx, g, to.account, to.chat)
			return err
		},
		"scheduled delete": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ScheduledChange(ctx, g, to.account, to.chat, app.ScheduledRequest{MessageIDs: []int{3}, Do: "delete"})
			return err
		},
	}
	// inBotChat are the rest of what reaches a bot.
	inBotChat = map[string]write{
		"poll": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.PollSend(ctx, g, to.account, to.chat, app.PollRequest{Question: "ok?", Options: []string{"a", "b"}})
			return err
		},
		"forward to it": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatForward(ctx, g, to.account, to.chat, app.ForwardRequest{From: "user:501", IDs: []int{12}})
			return err
		},
		"scheduled send now": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ScheduledChange(ctx, g, to.account, to.chat, app.ScheduledRequest{MessageIDs: []int{3}, Do: "send_now"})
			return err
		},
		"mark read": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatMark(ctx, g, to.account, to.chat, app.MarkRequest{As: "read"})
			return err
		},
		"typing": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ShowDoing(ctx, g, to.account, to.chat, app.DoingRequest{Seconds: 1})
			return err
		},
		"block":          managing(engine.AdminOp{Op: "block"}),
		"contact delete": managing(engine.AdminOp{Op: "contact_delete"}),
		"contact rename": managing(engine.AdminOp{Op: "contact_add", FirstName: "Spam"}),
		"sticker": func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.Admin(ctx, g, to.account, engine.AdminOp{Op: "sticker_send", Chat: to.chat, Set: "cats"})
			return err
		},
	}
)

func organizing(do string) write {
	return func(w *world, ctx context.Context, g policy.Grant, to target) error {
		_, err := w.svc.ChatOrganize(ctx, g, to.account, to.chat, app.OrganizeRequest{Do: do})
		return err
	}
}

func managing(op engine.AdminOp) write {
	return func(w *world, ctx context.Context, g policy.Grant, to target) error {
		op.User = to.chat
		_, err := w.svc.Admin(ctx, g, to.account, op)
		return err
	}
}

// refused runs each write and checks that nothing came of it: no request to
// Telegram, nothing in the journal and no card.
func refused(t *testing.T, w *world, g policy.Grant, to target, tables ...map[string]write) {
	t.Helper()
	spy := &guarded{Engine: w.eng}
	w.svc.Chats = spy
	w.svc.Pause = func(context.Context, time.Duration) error { return nil }
	count := func() (n int) {
		if err := w.db.QueryRow(`SELECT (SELECT count(*) FROM bot_action) + (SELECT count(*) FROM approval)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	held := g
	held.Approve = []string{"send", "edit", "delete", "react", "admin"}
	for _, table := range tables {
		for name, run := range table {
			for how, g := range map[string]policy.Grant{"": g, ", to be approved": held} {
				spy.n = 0
				if err := run(w, w.as(g), g, to); app.Code(err) != "forbidden" {
					t.Errorf("%s in %s as %s%s: %v", name, to.chat, to.account, how, err)
				}
				if n := count(); spy.n != 0 || n != before {
					t.Errorf("%s in %s as %s%s: %d requests to Telegram, %d rows more", name, to.chat, to.account, how, spy.n, n-before)
					before = n
				}
			}
		}
	}
}

func TestNoWriteReachesTheChatWithTheApprovalBot(t *testing.T) {
	for what, prepare := range map[string]func(w *world){
		"its own approval bot": func(*world) {},
		"the owner bot of another tenant": func(w *world) {
			w.svc.ApprovalBots = nil
			w.svc.OwnerBots = map[string]engine.Account{"T2": {Tenant: "T2", User: "cards2"}}
			w.isUser(engine.Account{Tenant: "T2", User: "cards2"}, cardBotID)
		},
	} {
		t.Run(what, func(t *testing.T) {
			w, _, _ := approvalWorld(t)
			w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: "user:900", Kind: "bot", Title: "Cards"})
			prepare(w)
			g := writing("U1", "user:900", "user:501", "user:502")
			refused(t, w, g, target{"U1", "user:900", 901}, replies, changes, wholeChat, inBotChat)
			// What others say is not held up by it, and the chat can be read.
			if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "hello"}); err != nil {
				t.Errorf("a send to Bob: %v", err)
			}
			if _, err := w.svc.ChatRead(w.as(g), g, "U1", "user:900", app.HistoryQuery{}); err != nil {
				t.Errorf("reading the cards: %v", err)
			}
		})
	}
}

// savedWorld has a card waiting in Saved Messages of user 500, whom the
// accounts U1 and second both are. It returns the card's number.
func savedWorld(t *testing.T) (*world, policy.Grant, int) {
	t.Helper()
	w, _, g := approvalWorld(t)
	w.svc.ApprovalsInSaved = true
	w.svc.Accounts[engine.Account{Tenant: "T1", User: "second"}] = true
	w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: "user:500", Kind: "user", Title: "Saved Messages"})
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "the deal is off", IdempotencyKey: "a1"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatalf("parked: %+v %v", res, err)
	}
	card := w.eng.LastSentID("user:500")
	if card == 0 {
		t.Fatal("no card in Saved Messages")
	}
	return w, g, card
}

func TestNoWriteTouchesACardInSavedMessages(t *testing.T) {
	for _, account := range []string{"U1", "second"} {
		w, _, card := savedWorld(t)
		g := writing(account, "user:500", "user:501", "user:502")
		refused(t, w, g, target{account, "user:500", card}, replies, changes, wholeChat)
		// The owner's answer, and any other message Gramux did not send.
		refused(t, w, g, target{account, "user:500", card + 1}, changes)
		// The card by the name of another chat: numbers are shared by all.
		refused(t, w, g, target{account, "user:502", card}, changes)
	}
}

// Telegram takes message numbers of 32 bits, and a longer one is cut to that on
// the way: it would name the card without looking like it.
func TestACardIsNotReachedByALongerNumber(t *testing.T) {
	w, _, card := savedWorld(t)
	g, far := writing("U1", "user:500"), card+1<<32
	for name, err := range map[string]error{
		"edit":   second(w.svc.ChatEdit(w.as(g), g, "U1", "user:500", far, app.EditRequest{Text: "ok"})),
		"delete": second(w.svc.ChatDelete(w.as(g), g, "U1", "user:500", app.DeleteRequest{IDs: []int{far}})),
		"react":  second(w.svc.ChatReact(w.as(g), g, "U1", "user:500", far, app.ReactRequest{Emoji: "👍"})),
		"answer": second(w.svc.ChatSend(w.as(g), g, "U1", "user:500", app.ChatSendRequest{Text: "ok", ReplyTo: far})),
	} {
		if app.Code(err) != "invalid_request" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOtherWritesRejectMessageNumbersThatWouldBeTruncated(t *testing.T) {
	w, _, _, msg := gateWorld(t)
	g := writing("U1", "user:502")
	far := msg + 1<<32
	if _, err := w.svc.BotPress(w.as(g), g, "U1", shopBot, app.BotPress{MessageID: far, Expect: "Help"}); app.Code(err) != "invalid_request" {
		t.Errorf("press: %v", err)
	}
	if _, err := w.svc.Admin(w.as(admin), admin, "U1", engine.AdminOp{Op: "topic_close", Chat: "chat:601", TopicID: far}); app.Code(err) != "invalid_request" {
		t.Errorf("topic: %v", err)
	}
}

func second[T any](_ T, err error) error { return err }

func TestWhatGramuxSentToSavedMessagesStaysTheAgentsToChange(t *testing.T) {
	w, _, card := savedWorld(t)
	g := writing("U1", "user:500", "user:502")
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:500", app.ChatSendRequest{Text: "a note"})
	if err != nil || res.MessageID <= card {
		t.Fatalf("a note while a card waits: %+v %v", res, err)
	}
	if _, err := w.svc.ChatEdit(w.as(g), g, "U1", "user:500", res.MessageID, app.EditRequest{Text: "ok"}); err != nil {
		t.Errorf("editing the agent's own note: %v", err)
	}
	// A message left for later has a number among the scheduled ones, which
	// says nothing about the message that has this number in the chat.
	later, err := w.svc.ChatSend(w.as(g), g, "U1", "user:500", app.ChatSendRequest{Text: "x", SendAt: w.clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ChatEdit(w.as(g), g, "U1", "user:500", later.MessageID, app.EditRequest{Text: "ok"}); app.Code(err) != "forbidden" {
		t.Errorf("the message with the number of a scheduled one: %v", err)
	}
	// After a restart the records still say who wrote what.
	again := *w
	again.svc = &app.Service{Accounts: w.svc.Accounts, Now: w.clk.Now, Authority: w.auth, Chats: w.eng, Actions: w.svc.Actions,
		Approvals: approval.New(w.db, w.clk.Now), ApprovalsInSaved: true}
	if _, err := again.svc.ChatEdit(w.as(g), g, "U1", "user:500", res.MessageID, app.EditRequest{Text: "ok"}); err != nil {
		t.Errorf("editing it after a restart: %v", err)
	}
	if _, err := again.svc.ChatEdit(w.as(g), g, "U1", "user:500", card+700, app.EditRequest{Text: "ok"}); app.Code(err) != "forbidden" {
		t.Errorf("editing another message after a restart: %v", err)
	}
	// Without a card that waits, Saved Messages are as they were.
	w.clk.Add(time.Hour)
	w.svc.SweepApprovals(ctx)
	if _, err := w.svc.ChatReact(w.as(g), g, "U1", "user:500", card+1, app.ReactRequest{Emoji: "👍"}); err != nil {
		t.Errorf("a reaction after the card expired: %v", err)
	}
}
