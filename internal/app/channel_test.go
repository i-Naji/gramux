package app_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
)

// break makes every write of a kind to the approvals fail, until the function
// it returns is called.
func (w *world) breakApprovals(of string) (mend func()) {
	w.t.Helper()
	if _, err := w.db.Exec(`CREATE TRIGGER broken BEFORE ` + of + ` ON approval BEGIN SELECT RAISE(FAIL, 'disk full'); END`); err != nil {
		w.t.Fatal(err)
	}
	return func() {
		if _, err := w.db.Exec(`DROP TRIGGER broken`); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *world) state(id string) approval.Request {
	w.t.Helper()
	r, err := w.svc.Approvals.Get(ctx, id)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// The scripted bot is the approval bot here, by whatever name it is called.
func TestAnAgentDoesNotTalkToTheServicesOwnBots(t *testing.T) {
	w, _, _ := approvalWorld(t)
	w.isUser(cardBot, 7777)
	g := writing("U1", "user:502")
	spy := &guarded{Engine: w.eng}
	w.svc.Chats = spy
	for _, name := range []string{"@shop_bot", "shop_bot", " @SHOP_bot "} {
		for what, err := range map[string]error{
			"send": func() error { _, err := w.svc.BotSend(ctx, g, "U1", name, app.BotSend{Text: "ok"}); return err }(),
			"start": func() error {
				_, err := w.svc.BotSend(ctx, g, "U1", name, app.BotSend{Start: true, StartParam: "code"})
				return err
			}(),
			"press": func() error {
				_, err := w.svc.BotPress(ctx, g, "U1", name, app.BotPress{MessageID: 1, Expect: "x"})
				return err
			}(),
			"inline query": func() error {
				_, err := w.svc.InlineQuery(ctx, g, "U1", "user:502", app.InlineRequest{Bot: name, Query: "x"})
				return err
			}(),
			"inline send": func() error {
				_, err := w.svc.InlineSend(ctx, g, "U1", "user:502", app.InlineSendRequest{Bot: name, Query: "x", ResultID: "a1", Title: "Cat"})
				return err
			}(),
		} {
			if app.Code(err) != "forbidden" {
				t.Errorf("%s to %s: %v", what, name, err)
			}
		}
	}
	if spy.n != 0 {
		t.Errorf("%d requests reached Telegram", spy.n)
	}
	if _, err := w.svc.BotRead(ctx, g, "U1", "@shop_bot", app.BotReadOptions{}); err != nil {
		t.Errorf("reading the chat: %v", err)
	}
}

// An agent that has the bot's own account would write the cards itself.
func TestAnAgentDoesNotActAsTheServicesOwnBots(t *testing.T) {
	for _, account := range []string{"cards", "same bot"} {
		w, f, _ := approvalWorld(t)
		a := engine.Account{Tenant: "T1", User: account}
		w.svc.Accounts[a], w.svc.Bots = true, map[engine.Account]bool{a: true}
		w.isUser(a, cardBotID)
		g := writing(account, "user:42", "chat:601")
		for _, chat := range []string{"user:42", "chat:601"} {
			for what, err := range map[string]error{
				"send": func() error {
					_, err := w.svc.ChatSend(ctx, g, account, chat, app.ChatSendRequest{Text: "x"})
					return err
				}(),
				"edit": func() error {
					_, err := w.svc.ChatEdit(ctx, g, account, chat, 901, app.EditRequest{Text: "x"})
					return err
				}(),
				"delete": func() error {
					_, err := w.svc.ChatDelete(ctx, g, account, chat, app.DeleteRequest{IDs: []int{901}})
					return err
				}(),
				"file": func() error { _, err := w.svc.ChatSendFile(ctx, g, account, chat, filed); return err }(),
				"poll": func() error {
					_, err := w.svc.PollSend(ctx, g, account, chat, app.PollRequest{Question: "?", Options: []string{"a", "b"}})
					return err
				}(),
				"react": func() error {
					_, err := w.svc.ChatReact(ctx, g, account, chat, 901, app.ReactRequest{Emoji: "👍"})
					return err
				}(),
				"join": func() error { _, err := w.svc.JoinDecide(ctx, g, account, chat, "user:9", true); return err }(),
				"inline answer": func() error {
					_, err := w.svc.InlineAnswer(ctx, g, account, "7", []engine.InlineArticle{{Title: "a", Text: "b"}}, 0)
					return err
				}(),
			} {
				if app.Code(err) != "forbidden" {
					t.Errorf("%s as %s in %s: %v", what, account, chat, err)
				}
			}
		}
		if n, _ := f.sent(); n != 0 || len(f.edits)+len(f.deleted) != 0 {
			t.Errorf("as %s: %d sends, edits %q, deleted %v", account, n, f.edits, f.deleted)
		}
	}
}

// A bot that cannot be told from others may be any of them.
func TestABotThatCannotBeIdentifiedClosesPrivateChats(t *testing.T) {
	w, _, _ := approvalWorld(t)
	w.db.Exec(`DELETE FROM account_identity`)
	g := writing("U1", "user:502", "chat:601")
	send := func(chat string) error {
		_, err := w.svc.ChatSend(w.as(g), g, "U1", chat, app.ChatSendRequest{Text: "x"})
		return err
	}
	if err := send("user:502"); app.Code(err) != "forbidden" {
		t.Errorf("a private chat: %v", err)
	}
	if err := send("chat:601"); err != nil {
		t.Errorf("a group, which is no bot: %v", err)
	}
	// Its token says who it is, also before it ever connected.
	w.svc.BotID = func(a engine.Account) int64 { return map[engine.Account]int64{cardBot: 502}[a] }
	if err := send("user:502"); app.Code(err) != "forbidden" {
		t.Errorf("the bot by its token: %v", err)
	}
	w.svc.BotID = func(a engine.Account) int64 { return map[engine.Account]int64{cardBot: cardBotID}[a] }
	if err := send("user:502"); err != nil {
		t.Errorf("Bob, once the bot is known: %v", err)
	}
	// Not being able to look is no answer either, and is said as such.
	w.db.Exec(`ALTER TABLE account_identity RENAME TO gone`)
	if err := send("user:502"); app.Code(err) != "not_sent" {
		t.Errorf("without the records: %v", err)
	}
}

// replies puts messages into Saved Messages after the card.
func (w *world) saidInSaved(ms ...engine.ChatMessage) {
	w.eng.ChatMessages = map[string][]engine.ChatMessage{"user:500": ms}
}

func TestOnlyTheOwnersOwnReplyToTheCardCounts(t *testing.T) {
	w, _, card := savedWorld(t)
	g := writing("U1", "user:500", "user:501")
	id := func() string { return w.pending()[0].ID }()
	note, err := w.svc.ChatSend(w.as(g), g, "U1", "user:500", app.ChatSendRequest{Text: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	fwd, err := w.svc.ChatForward(w.as(g), g, "U1", "user:500", app.ForwardRequest{From: "user:501", IDs: []int{12}})
	if err != nil {
		t.Fatal(err)
	}
	now, err := w.svc.ScheduledChange(w.as(g), g, "U1", "user:500", app.ScheduledRequest{MessageIDs: []int{3}, Do: "send_now"})
	if err != nil {
		t.Fatal(err)
	}
	// Whatever these came to look like, the service sent them.
	w.saidInSaved(
		engine.ChatMessage{ID: card - 1, Text: "ok", ReplyTo: card, Out: true}, // from before the card
		engine.ChatMessage{ID: note.MessageID, Text: "ok", ReplyTo: card, Out: true},
		engine.ChatMessage{ID: fwd.MessageIDs[0], Text: "ok", ReplyTo: card},
		engine.ChatMessage{ID: now.SentIDs[0], Text: "ok", ReplyTo: card, Out: true},
		engine.ChatMessage{ID: 9000, Text: "ok", Out: true},                    // no reply
		engine.ChatMessage{ID: 9001, Text: "ok", ReplyTo: card + 5, Out: true}, // to something else
		engine.ChatMessage{ID: 9002, Text: "ok?", ReplyTo: card, Out: true},    // no answer
		engine.ChatMessage{ID: 9003, Text: "not ok", ReplyTo: card, Out: true}, // no answer
	)
	// Also after a restart, when only the records are left.
	w.svc.SweepApprovals(ctx)
	if r := w.state(id); r.State != approval.Pending || w.eng.SentTo("user:502") != 0 {
		t.Fatalf("decided: %+v", r)
	}
	w.saidInSaved(engine.ChatMessage{ID: 9004, Text: "Ok!", ReplyTo: card, Out: true})
	w.svc.SweepApprovals(ctx)
	if r := w.state(id); r.State != approval.Done || w.eng.SentTo("user:502") != 1 {
		t.Errorf("the owner's answer: %+v", r)
	}
}

func (w *world) pending() []approval.Request {
	w.t.Helper()
	rs, err := w.svc.Approvals.PendingCards(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	return rs
}

// An answer is found however much was written before it, once.
func TestAnswersAreReadInPagesFromAStoredPosition(t *testing.T) {
	w, _, card := savedWorld(t)
	var ms []engine.ChatMessage
	for i := range 350 {
		ms = append(ms, engine.ChatMessage{ID: card + 1 + i, Text: "a note", Out: true})
	}
	ms = append(ms, engine.ChatMessage{ID: card + 400, Text: "ok", ReplyTo: card, Out: true})
	w.saidInSaved(ms...)
	// The connection fails in the middle: what was read is not read again.
	w.eng.AfterReads(2, errors.New("connection reset"))
	w.svc.SweepApprovals(ctx)
	if w.eng.SentTo("user:502") != 0 {
		t.Fatal("sent before its answer was read")
	}
	if at, _ := w.svc.Approvals.AnswersRead(ctx, 500); at != card+200 {
		t.Errorf("after two pages the position is %d, want %d", at, card+200)
	}
	before := w.eng.CallCounts()["chat_history"]
	w.svc.SweepApprovals(ctx)
	if n := w.eng.SentTo("user:502"); n != 1 {
		t.Errorf("%d sent after the answer", n)
	}
	if n := w.eng.CallCounts()["chat_history"] - before; n != 2 {
		t.Errorf("%d pages were read for the rest, want 2", n)
	}
	if at, _ := w.svc.Approvals.AnswersRead(ctx, 500); at != card+400 {
		t.Errorf("at the end the position is %d", at)
	}
}

// A fault leaves the answer for the next look, and no answer is acted on twice.
func TestAFaultBetweenAnswersLosesNoneAndRepeatsNone(t *testing.T) {
	w, g, first := savedWorld(t)
	second, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "two", IdempotencyKey: "a2"})
	if err != nil {
		t.Fatal(err)
	}
	last := w.eng.LastSentID("user:500")
	w.saidInSaved(engine.ChatMessage{ID: last + 1, Text: "ok", ReplyTo: first, Out: true}, engine.ChatMessage{ID: last + 2, Text: "ok", ReplyTo: last, Out: true},
		engine.ChatMessage{ID: last + 3, Text: "no", ReplyTo: first, Out: true})
	if _, err := w.db.Exec(`CREATE TRIGGER broken BEFORE UPDATE OF state ON approval WHEN OLD.id = '` + second.ApprovalID + `' BEGIN SELECT RAISE(FAIL, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	w.svc.SweepApprovals(ctx)
	if n := w.eng.SentTo("user:502"); n != 1 {
		t.Fatalf("%d sent, want the first", n)
	}
	if at, _ := w.svc.Approvals.AnswersRead(ctx, 500); at != last+1 {
		t.Errorf("the position is %d, want %d", at, last+1)
	}
	w.db.Exec(`DROP TRIGGER broken`)
	// As after a crash right after the first was carried out.
	w.db.Exec(`UPDATE saved_read SET msg_id = 0`)
	w.svc.SweepApprovals(ctx)
	w.svc.SweepApprovals(ctx)
	if n := w.eng.SentTo("user:502"); n != 2 {
		t.Errorf("%d sent, want each once", n)
	}
}

// A message from before a card answers nothing about it, whatever it became.
func TestAMessageOlderThanTheCardIsNoAnswer(t *testing.T) {
	w, g, first := savedWorld(t)
	old := w.eng.LastSentID("user:500") + 1
	note := writing("U1", "user:500")
	for range 3 { // so that there are numbers between the cards
		if _, err := w.svc.ChatSend(w.as(note), note, "U1", "user:500", app.ChatSendRequest{Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	second, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "two", IdempotencyKey: "a2"})
	if err != nil {
		t.Fatal(err)
	}
	w.db.Exec(`DELETE FROM saved_sent`)
	card := w.eng.LastSentID("user:500")
	if first >= old || old >= card {
		t.Fatalf("the cards are %d and %d, the message %d", first, card, old)
	}
	w.saidInSaved(engine.ChatMessage{ID: old, Text: "ok", ReplyTo: card, Out: true})
	w.svc.SweepApprovals(ctx)
	if r := w.state(second.ApprovalID); r.State != approval.Pending {
		t.Errorf("decided: %+v", r)
	}
}

// A service that died before it posted the card leaves a request that nobody
// was asked about. It does not stand in the way of asking again.
func TestARequestWhoseCardWasNeverPostedEnds(t *testing.T) {
	w, f, g := approvalWorld(t)
	req := app.ChatSendRequest{Text: "x", IdempotencyKey: "a"}
	first, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", req)
	if err != nil {
		t.Fatal(err)
	}
	w.db.Exec(`UPDATE approval SET card_account = '', card_chat = '', card_msg = 0`)
	w.svc.SweepApprovals(ctx)
	if r := w.state(first.ApprovalID); r.State != approval.Pending {
		t.Errorf("ended while its card may be on its way: %+v", r)
	}
	w.clk.Add(time.Minute)
	w.svc.SweepApprovals(ctx)
	if r := w.state(first.ApprovalID); r.State != approval.Failed || r.Payload != "" {
		t.Errorf("after a minute: %+v", r)
	}
	if again, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", req); err != nil || again.ApprovalID == first.ApprovalID || f.sends != 2 {
		t.Errorf("asked again: %+v %v, %d cards", again, err, f.sends)
	}
}

func TestAnAgentDoesNotReleaseAScheduledAnswer(t *testing.T) {
	w, _, card := savedWorld(t)
	g := writing("U1", "user:500")
	sched := &scheduled{Engine: w.eng, ms: []engine.ChatMessage{{ID: 3, Text: "ok", ReplyTo: card, Out: true}, {ID: 4, Text: "milk", Out: true}}}
	w.svc.Chats = sched
	release := func(ids ...int) error {
		_, err := w.svc.ScheduledChange(w.as(g), g, "U1", "user:500", app.ScheduledRequest{MessageIDs: ids, Do: "send_now"})
		return err
	}
	if err := release(3); app.Code(err) != "forbidden" || sched.sent != nil {
		t.Errorf("the owner's scheduled answer: %v, sent %v", err, sched.sent)
	}
	if err := release(4, 3); app.Code(err) != "forbidden" || sched.sent != nil {
		t.Errorf("among others: %v, sent %v", err, sched.sent)
	}
	if err := release(4); err != nil || !slices.Equal(sched.sent, []int{4}) {
		t.Errorf("a reminder: %v, sent %v", err, sched.sent)
	}
	// A reply left for later gets its number when nobody is looking.
	_, err := w.svc.ChatSend(w.as(g), g, "U1", "user:500", app.ChatSendRequest{Text: "ok", ReplyTo: card + 1, SendAt: w.clk.Now().Add(time.Hour)})
	if app.Code(err) != "forbidden" {
		t.Errorf("scheduling a reply: %v", err)
	}
}

type scheduled struct {
	*fake.Engine
	ms   []engine.ChatMessage
	sent []int
}

func (s *scheduled) Scheduled(context.Context, engine.Account, string) ([]engine.ChatMessage, error) {
	return s.ms, nil
}
func (s *scheduled) SendScheduled(_ context.Context, _ engine.Account, _ string, ids []int) ([]int, error) {
	s.sent = ids
	return []int{88}, nil
}

// slowCard holds the first card between its sending and its registration.
type slowCard struct {
	*guarded
	once sync.Once
	sent chan int // the card's number
	go_  chan struct{}
}

func (e *slowCard) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	msg, err := e.Engine.SendTo(ctx, a, chat, id, text, o)
	e.once.Do(func() {
		e.sent <- msg
		<-e.go_
	})
	return msg, err
}

// Between sending a card and knowing it, nobody could tell that it is one.
func TestACardIsGuardedFromTheMomentItIsSent(t *testing.T) {
	w, _, g := approvalWorld(t)
	w.svc.ApprovalsInSaved = true
	w.svc.Accounts[engine.Account{Tenant: "T1", User: "second"}] = true
	e := &slowCard{guarded: &guarded{Engine: w.eng}, sent: make(chan int, 1), go_: make(chan struct{})}
	w.svc.Chats = e
	asked := make(chan error, 1)
	go func() {
		_, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "a"})
		asked <- err
	}()
	card := <-e.sent
	agent := writing("second", "user:500")
	caller := w.as(agent)
	tried := make(chan error, 2)
	go func() {
		_, err := w.svc.ChatEdit(caller, agent, "second", "user:500", card, app.EditRequest{Text: "nothing to see"})
		tried <- err
	}()
	go func() {
		_, err := w.svc.ChatDelete(caller, agent, "second", "user:500", app.DeleteRequest{IDs: []int{card}})
		tried <- err
	}()
	left := 2
	select {
	case err := <-tried:
		left--
		t.Errorf("a write went ahead while the card was not on record: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(e.go_)
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	for range left {
		if err := <-tried; app.Code(err) != "forbidden" {
			t.Errorf("a write to the card: %v", err)
		}
	}
	if !strings.Contains(w.eng.TextOf(card), "wants to send a message") || e.n != 0 {
		t.Errorf("the card reads %q, %d requests", w.eng.TextOf(card), e.n)
	}
}

// A card that nobody could recognize later is taken back, and nothing waits.
func TestACardThatCannotBeRegisteredIsTakenBack(t *testing.T) {
	for _, saved := range []bool{false, true} {
		w, f, g := approvalWorld(t)
		w.svc.ApprovalsInSaved = saved
		mend := w.breakApprovals("UPDATE OF card_msg")
		res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "a"})
		if app.Code(err) != "not_sent" || res.State != "" {
			t.Errorf("saved %v: %+v %v", saved, res, err)
		}
		if saved && w.eng.LastSentID("user:500") != 0 || !saved && !slices.Equal(f.deleted, []int{901}) {
			t.Errorf("saved %v: the card is still there, deleted %v", saved, f.deleted)
		}
		var waiting int
		if err := w.db.QueryRow(`SELECT count(*) FROM approval WHERE state = 'pending'`).Scan(&waiting); err != nil || waiting != 0 {
			t.Errorf("saved %v: %d wait, %v", saved, waiting, err)
		}
		mend()
		if res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "a"}); err != nil || res.State != app.PendingApproval {
			t.Errorf("saved %v, asked again: %+v %v", saved, res, err)
		}
	}
}

func TestEqualRequestsAtOnceMakeOneCard(t *testing.T) {
	w, f, g := approvalWorld(t)
	caller := w.as(g)
	ids := make(chan string, 12)
	var wg sync.WaitGroup
	for range cap(ids) {
		wg.Go(func() {
			res, err := w.svc.ChatSend(caller, g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "a"})
			if err != nil {
				t.Error(err)
			}
			ids <- res.ApprovalID
		})
	}
	wg.Wait()
	close(ids)
	first := <-ids
	for id := range ids {
		if id != first {
			t.Errorf("two requests wait: %s and %s", first, id)
		}
	}
	if n, _ := f.sent(); n != 1 {
		t.Errorf("%d cards", n)
	}
}

// The same write, asked for again after the access changed, gets a card of its
// own. The first cannot be approved any more, and its card says so.
func TestAChangedAccessAsksAnew(t *testing.T) {
	w, f, g := approvalWorld(t)
	req := app.ChatSendRequest{Text: "x", IdempotencyKey: "a"}
	first, err := w.svc.ChatSend(w.login("tok", g), g, "U1", "user:502", req)
	if err != nil {
		t.Fatal(err)
	}
	old := cardPress(t, f, true)
	more := g
	more.SendTo = []string{"user:502", "user:501"}
	second, err := w.svc.ChatSend(w.login("tok", more), more, "U1", "user:502", req)
	if err != nil || second.ApprovalID == first.ApprovalID || f.sends != 2 {
		t.Fatalf("asked anew: %+v %v, %d cards", second, err, f.sends)
	}
	if !strings.Contains(f.editText, "Nothing was done") || !strings.Contains(f.editText, first.ApprovalID) {
		t.Errorf("the old card: %q", f.editText)
	}
	w.svc.HandlePress(ctx, cardBot, old)
	if w.eng.SentTo("user:502") != 0 {
		t.Error("the old card approved something")
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if w.eng.SentTo("user:502") != 1 {
		t.Error("the new card did not")
	}
}

// Everybody who can decide does so at the same moment, again and again.
func TestDecisionsFromAllSidesGiveOneOutcome(t *testing.T) {
	for round := range 15 {
		w, _, card := savedWorld(t)
		w.svc.ApprovalsByClient = anyone
		id := w.pending()[0].ID
		g := sender
		g.Approve = []string{"send"}
		caller := w.as(g)
		// The bot's owner can be asked about it as well.
		w.saidInSaved(engine.ChatMessage{ID: card + 1, Text: "ok", ReplyTo: card, Out: true})
		w.clk.Add(10*time.Minute - 2*time.Second)
		if round%3 == 0 {
			w.clk.Add(2 * time.Second) // too late for all but the expiry
		}
		press := botstore.Press{Chat: "user:42", FromID: "user:42", Data: "apv:n:" + id + ":" + w.state(id).Nonce}
		var wg sync.WaitGroup
		for _, act := range []func(){
			func() { w.svc.HandlePress(ctx, cardBot, press) },
			func() {
				w.svc.HandlePress(ctx, cardBot, botstore.Press{Chat: "user:42", FromID: "user:42", Data: strings.Replace(press.Data, ":n:", ":y:", 1)})
			},
			func() { _, _ = w.svc.DecideAsClient(caller, g, id, true) },
			func() { _, _ = w.svc.DecideAsClient(caller, g, id, false) },
			func() { w.svc.SweepApprovals(ctx) },
			func() { w.clk.Add(2 * time.Second); w.svc.SweepApprovals(ctx) },
		} {
			wg.Go(act)
		}
		wg.Wait()
		r, sent := w.state(id), w.eng.SentTo("user:502")
		if sent > 1 || (sent == 1) != (r.State == approval.Done) {
			t.Errorf("round %d: %d sent, the request is %s", round, sent, r.State)
		}
		if round%3 == 0 && r.State != approval.Expired {
			t.Errorf("round %d: after its time the request is %s", round, r.State)
		}
		entries, _ := w.svc.AuditOwn(ctx, g, app.AuditQuery{})
		decided := 0
		for _, e := range entries.Entries {
			if e.Action == "approval approved" || e.Action == "approval denied" || e.Action == "approval expired" {
				decided++
			}
		}
		if decided != 1 {
			t.Errorf("round %d: the audit log has %d decisions", round, decided)
		}
	}
}

// An answer that could not be saved is not lost in silence.
func TestAPressThatCannotBeSavedIsToldToTheOwner(t *testing.T) {
	w, f, g := approvalWorld(t)
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "a"})
	if err != nil {
		t.Fatal(err)
	}
	press := cardPress(t, f, true)
	mend := w.breakApprovals("UPDATE OF state")
	w.svc.HandlePress(ctx, cardBot, press)
	if _, text := f.sent(); w.eng.SentTo("user:502") != 0 || !strings.Contains(text, "could not be saved") || len(f.edits) != 0 {
		t.Errorf("%d sent, the owner reads %q, edits %q", w.eng.SentTo("user:502"), text, f.edits)
	}
	mend()
	w.svc.HandlePress(ctx, cardBot, press)
	if r := w.state(res.ApprovalID); r.State != approval.Done || w.eng.SentTo("user:502") != 1 {
		t.Errorf("pressed again: %+v", r)
	}
}

func TestACardDoesNotSayDoneWhenNobodyKnows(t *testing.T) {
	w, f, g := approvalWorld(t)
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "u"}); err != nil {
		t.Fatal(err)
	}
	w.eng.LoseSendAnswers(2)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if strings.Contains(f.editText, "and done") || !strings.Contains(f.editText, "uncertain") || !strings.Contains(f.editText, "did not say") {
		t.Errorf("the card: %q", f.editText)
	}
}

// The owner bot shows consent cards, the approval bot approvals. Each press
// counts with the bot that showed it, from its own owner.
func TestConsentWorksWithSeparateOwnerAndApprovalBots(t *testing.T) {
	w, f, _ := approvalWorld(t)
	d, mine := &decider{}, engine.Account{Tenant: "T1", User: "mybot"}
	w.svc.OwnerBots, w.svc.OAuth = map[string]engine.Account{"T1": mine}, d
	w.svc.OAuthTenant = func() string { return "T1" }
	w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T1', 'mybot', 43, 1)`)
	if err := w.svc.AskOAuth(ctx, "T1", "Claude", "https://x.test/cb", "K7QX", []app.Choice{{ID: "c1", Access: "claude"}, {ID: "c2"}}); err != nil || f.lastBot != mine || f.lastChat != "user:43" {
		t.Fatalf("asked by %v in %s: %v", f.lastBot, f.lastChat, err)
	}
	if !strings.Contains(f.lastText, "K7QX") {
		t.Errorf("the card lacks the code of the page: %q", f.lastText)
	}
	data := f.buttons[0][0].Data
	w.svc.HandlePress(ctx, cardBot, botstore.Press{Chat: "user:42", FromID: "user:42", Data: data})
	w.svc.HandlePress(ctx, mine, botstore.Press{Chat: "user:43", FromID: "user:42", Data: data})
	if len(d.answers) != 0 {
		t.Errorf("someone else answered: %q", d.answers)
	}
	w.svc.HandlePress(ctx, mine, botstore.Press{Chat: "user:43", FromID: "user:43", Data: data})
	if len(d.answers) != 1 || !strings.Contains(f.editText, "Connected") {
		t.Errorf("its owner: %q, the card %q", d.answers, f.editText)
	}
	// A button with an invalid choice is ignored.
	w.svc.HandlePress(ctx, mine, botstore.Press{Chat: "user:43", FromID: "user:43", Data: "apv:o:0:id1:n1"})
	if len(d.answers) != 1 || !strings.Contains(f.editText, "Connected") {
		t.Errorf("an invalid button changed the card: %q, the card %q", d.answers, f.editText)
	}
}
