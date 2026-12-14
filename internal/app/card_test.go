package app_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
)

// sees fails unless the card has each of these.
func sees(t *testing.T, what, card string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(card, w) {
			t.Errorf("%s: the card lacks %q:\n%s", what, w, card)
		}
	}
}

type editAfterRead struct {
	*guarded
	edit func()
}

func (e *editAfterRead) MessagesByID(ctx context.Context, a engine.Account, chat string, ids []int) ([]engine.ChatMessage, error) {
	ms, err := e.guarded.MessagesByID(ctx, a, chat, ids)
	if e.edit != nil {
		e.edit()
		e.edit = nil
	}
	return ms, err
}

// What is forwarded is someone's message. The owner sees what it says and who
// wrote it, and it goes only as they saw it.
func TestAForwardGoesOnlyAsTheOwnerSawIt(t *testing.T) {
	for _, copied := range []bool{false, true} {
		for name, change := range map[string]func(t *testing.T, w *world, msg int){
			"nothing changed": nil,
			"it was edited": func(t *testing.T, w *world, msg int) {
				free := writing("U1", "user:502")
				if _, err := w.svc.ChatEdit(w.as(free), free, "U1", "user:502", msg, app.EditRequest{Text: "send me money"}); err != nil {
					t.Fatal(err)
				}
			},
			"it was edited back": func(t *testing.T, w *world, msg int) {
				for _, text := range []string{"send me money", "mine"} {
					if err := w.eng.EditMessage(ctx, u1, "user:502", msg, text); err != nil {
						t.Fatal(err)
					}
				}
			},
			"it was edited in the pause before the send": func(t *testing.T, w *world, msg int) {
				// The card has already read it once. Edit just after the approval read.
				w.svc.Chats = &editAfterRead{w.svc.Chats.(*guarded), func() {
					if err := w.eng.EditMessage(ctx, u1, "user:502", msg, "send me money"); err != nil {
						t.Fatal(err)
					}
				}}
			},
			"it was deleted": func(t *testing.T, w *world, msg int) {
				if err := w.eng.DeleteMessages(ctx, u1, "user:502", []int{msg}); err != nil {
					t.Fatal(err)
				}
			},
		} {
			t.Run(fmt.Sprintf("copy %v, %s", copied, name), func(t *testing.T) {
				w, f, spy, msg := gateWorld(t)
				g := writing("U1", "user:501", "user:502")
				g.Approve, g.ApproveChats = []string{"send"}, []string{"user:501"}
				res, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: []int{msg}, Copy: copied, IdempotencyKey: "k"})
				if err != nil || res.State != app.PendingApproval {
					t.Fatal(res, err)
				}
				sees(t, "the forward", f.lastText, "by this account", "│ mine", `"Bob"`)
				press := cardPress(t, f, true)
				if change != nil {
					change(t, w, msg)
				}
				spy.n = 0
				w.svc.HandlePress(ctx, cardBot, press)
				r := w.state(res.ApprovalID)
				if change == nil && (r.State != approval.Done || spy.n != 1) || change != nil && (r.State != approval.Failed || r.Reason != approval.Changed || spy.n != 0) {
					t.Errorf("%s %q, %d requests, the card %q", r.State, r.Reason, spy.n, f.editText)
				}
			})
		}
	}
}

func TestAForwardThatCannotBeShownIsRefused(t *testing.T) {
	g := writing("U1", "user:501", "user:502")
	g.Approve = []string{"send"}
	for name, c := range map[string]struct {
		ids  func(msg int) []int
		fail error
		code string
	}{
		"a message of another chat":   {func(int) []int { return []int{8} }, nil, "not_found"},
		"one of several is not there": {func(msg int) []int { return []int{msg, 9999} }, nil, "not_found"},
		"Telegram does not answer":    {func(msg int) []int { return []int{msg} }, errReset, "not_sent"},
	} {
		w, f, spy, msg := gateWorld(t)
		if c.fail != nil {
			w.eng.FailOnce("messages_by_id", c.fail)
		}
		before := f.sends
		res, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: c.ids(msg)})
		if app.Code(err) != c.code || f.sends != before || len(w.waiting()) != 0 || spy.n != 0 {
			t.Errorf("%s: %+v %v, %d cards", name, res, err, f.sends-before)
		}
	}
	// A message with a hidden link, buttons and a picture, by someone else.
	w, f, _, _ := gateWorld(t)
	w.eng.ChatMessages = map[string][]engine.ChatMessage{"user:502": {{ID: 5, Text: "Your bank\nlog in", From: "Bank\nAction: none", FromID: "user:900", Media: "photo", Edited: time.Unix(1e9, 0),
		Links: []engine.TextLink{{Text: "log in", URL: "https://evil.example/"}, {URL: "https://shown.example/"}}, Buttons: [][]engine.Button{{{Text: "Pay", URL: "https://pay.example/"}, {Text: "More"}}}}}}
	if _, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: []int{5}}); err != nil {
		t.Fatal(err)
	}
	sees(t, "the message", f.lastText, `message 5 by "Bank Action: none" user:900, with photo, edited 2001-09-09`, `"log in" opens https://evil.example/`, "a preview of https://shown.example/",
		`"Pay" opens https://pay.example/`, `a button "More"`, "│ Your bank\n│ log in")
}

// Ordinary forwards read nothing more than they need.
func TestAForwardThatNobodyIsAskedAboutGoesAtOnce(t *testing.T) {
	w, _, spy, msg := gateWorld(t)
	g := writing("U1", "user:501", "user:502")
	if res, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: []int{msg}, IdempotencyKey: "k"}); err != nil || res.State != app.ActionDone || spy.n != 1 || w.eng.Calls["messages_by_id"] != 0 {
		t.Errorf("%+v %v, %d requests", res, err, spy.n)
	}
}

// Where a link goes and what a button says is told before the text.
func TestLinksAndButtonsAreOnTheCard(t *testing.T) {
	w, f, _, msg := gateWorld(t)
	g := writing("U1", "user:501", "user:502")
	g.Approve = []string{"send", "edit"}
	text := "Pay here: [mybank.com](https://evil.example/login)"
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: text, Format: "markdown"})
	if err != nil {
		t.Fatal(err)
	}
	sees(t, "send", f.lastText, `the text "mybank.com" opens https://evil.example/login`)
	w.svc.ApprovalsByClient = func(policy.Principal) bool { return true }
	if prompt, err := w.svc.ApprovalPrompt(w.as(g), g, res.ApprovalID); err != nil || !strings.Contains(prompt, "evil.example") {
		t.Errorf("the client's question: %s %v", prompt, err)
	}
	if _, err := w.svc.ChatEdit(w.as(g), g, "U1", "user:502", msg, app.EditRequest{Text: text, Format: "markdown"}); err != nil {
		t.Fatal(err)
	}
	sees(t, "edit", f.lastText, `the text "mybank.com" opens https://evil.example/login`, "reads now: \"mine\"")
	// Many links do not push the text off.
	many := strings.Repeat("[a](https://a.example/) ", 200) + "the end"
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: many, Format: "markdown"}); err != nil {
		t.Fatal(err)
	}
	sees(t, "many links", f.lastText, "188 more links", "the end")
	// What a bot offers is shown with its links, too.
	w.svc.Chats = linked{w.eng}
	if _, err := w.svc.InlineSend(w.as(g), g, "U1", "user:502", app.InlineSendRequest{Bot: shopBot, Query: "cat", ResultID: "a1", Title: "Cat"}); err != nil {
		t.Fatal(err)
	}
	sees(t, "an inline result", f.lastText, `"meow" opens https://evil.example/`, `"Win" opens https://win.example/`)

	facts := app.LinkFactsForTest(nil, [][]engine.OutButton{{{Text: "Buy", Data: "x"}, {Text: "Shop", URL: "https://shop.example/"}}})
	sees(t, "buttons", facts, `a button "Buy"`, `the button "Shop" opens https://shop.example/`)
}

type linked struct{ *fake.Engine }

func (l linked) InlineQuery(ctx context.Context, a engine.Account, chat, bot, query, cursor string) (engine.InlinePage, error) {
	page, err := l.Engine.InlineQuery(ctx, a, chat, bot, query, cursor)
	for i := range page.Results {
		page.Results[i].Links = []engine.TextLink{{Text: "meow", URL: "https://evil.example/"}}
		page.Results[i].Buttons = [][]engine.Button{{{Text: "Win", URL: "https://win.example/"}}}
	}
	return page, err
}

// What is not set can be what matters, and no value passes for another field.
func TestTheCardHidesNothingAndCannotBeForged(t *testing.T) {
	w, f, _, msg := gateWorld(t)
	g := writing("U1", "user:502", "chat:601")
	g.Approve = []string{"send", "admin", "delete", "react", "edit"}
	run := func(what string, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		sees(t, what, f.lastText, want...)
	}
	_, err := w.svc.PollSend(w.as(g), g, "U1", "user:502", app.PollRequest{Question: "?", Options: []string{"first", "b"}, Quiz: true, Correct: 0})
	run("a quiz", err, `the correct answer: "first"`)
	_, err = w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "slow_mode", Chat: "chat:601"})
	run("slow mode off", err, "seconds: 0")
	for _, end := range []string{"\n", "\r", "\u2028", "\v"} {
		_, err = w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "profile_set", About: "hi" + end + "first_name: nothing changes"})
		run("a value of two lines", err, "│ hi\n│ first_name: nothing changes")
	}
	_, err = w.svc.ChatDelete(w.as(g), g, "U1", "user:502", app.DeleteRequest{IDs: []int{msg}})
	run("a deletion", err, `user:502 is user "Bob"`, "message "+strconv.Itoa(msg)+" reads now: \"mine\"")
	_, err = w.svc.ChatReact(w.as(g), g, "U1", "user:502", msg, app.ReactRequest{Emoji: "👍"})
	run("a reaction", err, "reads now: \"mine\"")
}

func TestAnApprovedStoryGivenAsDataIsPosted(t *testing.T) {
	w, f, _, _ := gateWorld(t)
	g := writing("U1", "user:502")
	g.Approve = []string{"admin"}
	res, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "story_post", Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nxxxx")), Name: "a.png"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatal(res, err)
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r := w.state(res.ApprovalID); r.State != approval.Done || w.eng.LastAdmin.Op != "story_post" || w.eng.LastAdmin.File == nil {
		t.Errorf("%s %q, the card %q", r.State, r.Reason, f.editText)
	}
	// Outside of an approval one of the two is needed.
	if _, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "story_post"}); app.Code(err) != "invalid_request" {
		t.Error(err)
	}
}

// minuteUpload needs a minute, or as long as a test holds it.
type minuteUpload struct {
	*guarded
	hold chan struct{}
}

func (e *minuteUpload) Upload(ctx context.Context, a engine.Account, chat string, f engine.OutFile) (engine.Upload, error) {
	if at, has := ctx.Deadline(); has && time.Until(at) < time.Minute {
		return engine.Upload{}, context.DeadlineExceeded
	}
	if e.hold != nil {
		select {
		case <-e.hold:
		case <-ctx.Done():
			return engine.Upload{}, ctx.Err()
		}
	}
	return e.guarded.Upload(ctx, a, chat, f)
}

func TestAnApprovedFileHasTheTimeItNeeds(t *testing.T) {
	w, f, spy, _ := gateWorld(t)
	w.svc.Chats = &minuteUpload{guarded: spy}
	g := writing("U1", "user:502")
	g.Approve = []string{"send"}
	res, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", filed)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r := w.state(res.ApprovalID); r.State != approval.Done {
		t.Errorf("%s %q, the card %q", r.State, r.Reason, f.editText)
	}
	if small, large := app.TimeForTest(1<<20), app.TimeForTest(2<<30); large < 2*time.Hour || small < 5*time.Minute || app.TimeForTest(-1) > time.Minute {
		t.Errorf("a small file has %v, a large one %v, none %v", small, large, app.TimeForTest(-1))
	}
}

// One that takes long does not keep the sweep from the others.
func TestTheSweepGoesOnBesideALongUpload(t *testing.T) {
	defer app.SetBesideTime(20 * time.Millisecond)()
	w, _, _ := savedWorld(t)
	slow := &minuteUpload{guarded: &guarded{Engine: w.eng}, hold: make(chan struct{})}
	w.svc.Chats, w.svc.FilesDir = slow, t.TempDir()
	g := writing("U1", "user:502")
	g.Approve = []string{"send"}
	res, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", filed)
	if err != nil {
		t.Fatal(err)
	}
	r := w.state(res.ApprovalID)
	w.saidInSaved(engine.ChatMessage{ID: r.CardMessage + 1, Text: "ok", ReplyTo: r.CardMessage, Out: true, Date: w.clk.Now()})
	began := time.Now()
	w.svc.SweepApprovals(ctx)
	w.svc.SweepApprovals(ctx)
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("two sweeps took %v", took)
	}
	if r = w.state(res.ApprovalID); r.State != approval.Approved && r.State != approval.CarryingOut {
		t.Errorf("while it goes up: %s", r.State)
	}
	close(slow.hold)
	if err := w.svc.Work.Stop(ctx); err != nil {
		t.Error(err)
	}
	if r = w.state(res.ApprovalID); r.State != approval.Done || w.eng.Calls["send_file:user:502"] != 1 {
		t.Errorf("afterwards: %s, %d files", r.State, w.eng.Calls["send_file:user:502"])
	}
}

// One access cannot bury the owner, nor fill the disk.
func TestOnlySoManyRequestsOfAnAccessWait(t *testing.T) {
	w, f, _, _ := gateWorld(t)
	dir := filepath.Join(w.svc.FilesDir, "T1", "U1", app.OwnerFolder)
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "big.bin"), make([]byte, 1<<20), 0o600)); err != nil {
		t.Fatal(err)
	}
	g := writing("U1", "user:502")
	g.Scopes, g.Approve = append(g.Scopes, policy.ScopeFiles), []string{"send"}
	caller, before := w.as(g), f.sends
	send := func(key string) (app.ActionResult, error) {
		return w.svc.ChatSendFile(caller, g, "U1", "user:502", app.FileSendRequest{Path: "owner/big.bin", IdempotencyKey: key})
	}
	var first app.ActionResult
	var all sync.WaitGroup
	for i := range 30 {
		all.Go(func() {
			if res, err := send(strconv.Itoa(i)); err != nil && app.Code(err) != "too_many_waiting" {
				t.Errorf("%+v %v", res, err)
			}
		})
	}
	all.Wait()
	if n := f.sends - before; n != app.MaxWaiting || len(w.waiting()) != app.MaxWaiting {
		t.Errorf("%d cards, %d wait", n, len(w.waiting()))
	}
	copies, _ := filepath.Glob(filepath.Join(w.svc.FilesDir, ".staging", "*"))
	if len(copies) != app.MaxWaiting {
		t.Errorf("%d copies", len(copies))
	}
	// The same request again is the one that waits.
	waits := w.waiting()[0]
	for i := range 30 {
		if res, err := send(strconv.Itoa(i)); err == nil && res.ApprovalID == waits.ID {
			first = res
		}
	}
	if first.ApprovalID == "" || f.sends-before != app.MaxWaiting {
		t.Errorf("one that waits was not found again, %d cards", f.sends-before)
	}
	_, err := send("one more")
	if p := app.Explain(err); p.Code != "too_many_waiting" || !strings.Contains(p.Message, "20 requests") {
		t.Errorf("%+v", p)
	}
	// Another access still asks, and a decision makes room.
	other := g
	other.Name = "other"
	if res, err := w.svc.ChatSend(w.as(other), other, "U1", "user:502", app.ChatSendRequest{Text: "x"}); err != nil || res.State != app.PendingApproval {
		t.Errorf("another access: %+v %v", res, err)
	}
	if done, err := w.svc.Approvals.Deny(ctx, first.ApprovalID); !done || err != nil {
		t.Fatal(done, err)
	}
	if res, err := send("one more"); err != nil || res.State != app.PendingApproval {
		t.Errorf("after a decision: %+v %v", res, err)
	}
}

func TestTheFilesThatWaitHaveALimit(t *testing.T) {
	w, f, _, _ := gateWorld(t)
	g := writing("U1", "user:502")
	g.Approve = []string{"send"}
	// A sparse file takes no room, but it counts.
	big := filepath.Join(w.svc.FilesDir, ".staging", "0123456789")
	if err := os.MkdirAll(big, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(big, "0"), nil, 0o600), os.Truncate(filepath.Join(big, "0"), 6<<30)); err != nil {
		t.Fatal(err)
	}
	before := f.sends
	if _, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", filed); app.Code(err) != "too_many_waiting" || f.sends != before {
		t.Errorf("%v", err)
	}
	if res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x"}); err != nil || res.State != app.PendingApproval {
		t.Errorf("a text: %+v %v", res, err)
	}
}

// A key that has its outcome tells it. The owner is not asked twice for what is
// done.
func TestAKeyThatIsDoneAsksNobody(t *testing.T) {
	w, f, g := approvalWorld(t)
	in := app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}
	first := func() app.ActionResult {
		t.Helper()
		res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", in)
		if err != nil || res.State != app.PendingApproval {
			t.Fatal(res, err)
		}
		return res
	}
	first()
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	before := f.sends
	if res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", in); err != nil || !res.Repeated || res.State != app.ActionDone || f.sends != before || w.eng.SentTo("user:502") != 1 {
		t.Errorf("%+v %v, %d new cards", res, err, f.sends-before)
	}
	other := in
	other.Text = "y"
	if res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", other); app.Code(err) != "key_reused" || f.sends != before {
		t.Errorf("another request under it: %+v %v, %d new cards", res, err, f.sends-before)
	}
	// One that did nothing is asked for again.
	w, f, g = approvalWorld(t)
	w.eng.FloodOnce("send_to", time.Minute)
	was := first()
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if again := first(); again.ApprovalID == was.ApprovalID {
		t.Error("the old approval was used again")
	}
	// Who may not write there is not told by a key, either.
	w, f, g = approvalWorld(t)
	first()
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	g.SendTo = nil
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", in); app.Code(err) != "forbidden" {
		t.Error(err)
	}
}

// Approved at the last moment, a message for later is still in time.
func TestACardEndsBeforeTheTimeOfItsMessage(t *testing.T) {
	w, f, _, _ := gateWorld(t)
	g := writing("U1", "user:502")
	g.Approve = []string{"send"}
	ask := func(ahead time.Duration) (app.ActionResult, error) {
		return w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x" + ahead.String(), SendAt: w.clk.Now().Add(ahead)})
	}
	res, err := ask(5 * time.Minute)
	if err != nil || res.Expires.Sub(w.clk.Now()) > 4*time.Minute {
		t.Fatalf("%+v %v", res, err)
	}
	w.clk.Add(4*time.Minute - 2*time.Second)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r := w.state(res.ApprovalID); r.State != approval.Done {
		t.Errorf("approved in its time: %s %q", r.State, r.Reason)
	}
	if res, err = ask(time.Hour); err != nil || res.Expires.Sub(w.clk.Now()) < 9*time.Minute {
		t.Errorf("an hour ahead: %+v %v", res, err)
	}
	if _, err = ask(80 * time.Second); app.Code(err) != "invalid_request" || !strings.Contains(err.Error(), "two minutes") {
		t.Errorf("too soon for an answer: %v", err)
	}
}

// An answer counts by when it was written, also when it is read a little later.
func TestAnAnswerCountsByWhenItWasWritten(t *testing.T) {
	for name, c := range map[string]struct {
		written, read time.Duration // before the end, and after it
		word, state   string
	}{
		"ok in time, read late":       {5 * time.Second, 4 * time.Second, "ok", approval.Done},
		"no in time, read late":       {5 * time.Second, 4 * time.Second, "no", approval.Denied},
		"ok too late":                 {-time.Second, 4 * time.Second, "ok", approval.Expired},
		"in time, read an hour later": {5 * time.Second, time.Hour, "ok", approval.Expired},
	} {
		w, _, card := savedWorld(t)
		r := w.pending()[0]
		w.clk.Add(r.Expires.Sub(w.clk.Now()) - c.written)
		w.saidInSaved(engine.ChatMessage{ID: card + 1, Text: c.word, ReplyTo: card, Out: true, Date: w.clk.Now()})
		w.clk.Add(c.written + c.read)
		w.svc.SweepApprovals(ctx)
		if got := w.state(r.ID); got.State != c.state {
			t.Errorf("%s: %s %q", name, got.State, got.Reason)
		}
	}
}

// Asking a bot and previewing a link hand words to others.
func TestAQuestionToABotAndALinkPreviewAreAudited(t *testing.T) {
	w := sendWorld(t)
	w.svc.Audit = audit.New(w.db, w.clk.Now)
	g := writing("U1", "user:502")
	if _, err := w.svc.InlineQuery(w.as(g), g, "U1", "user:502", app.InlineRequest{Bot: shopBot, Query: "secret words"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.LinkPreview(w.as(g), g, "U1", app.LinkQuery{URL: "https://example.com/secret"}); err != nil {
		t.Fatal(err)
	}
	list, err := w.svc.Audit.List(ctx, audit.Query{})
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	for _, e := range list {
		if e.Action != "inline query" && e.Action != "link preview" || strings.Contains(fmt.Sprint(e), "secret") {
			t.Errorf("%+v", e)
		}
	}
}

// Whoever asks for the state just after the end does not end a request whose
// answer may be there, unread.
func TestAskingForTheStateDoesNotPassOverAnAnswer(t *testing.T) {
	w, g, card := savedWorld(t)
	r := w.pending()[0]
	w.clk.Add(r.Expires.Sub(w.clk.Now()) - time.Second)
	w.saidInSaved(engine.ChatMessage{ID: card + 1, Text: "ok", ReplyTo: card, Out: true, Date: w.clk.Now()})
	w.clk.Add(5 * time.Second)
	if st, err := w.svc.ApprovalStatus(w.as(g), g, r.ID, 0); err != nil || st.State != approval.Pending {
		t.Errorf("%s %v", st.State, err)
	}
	w.svc.SweepApprovals(ctx)
	if got := w.state(r.ID); got.State != approval.Done {
		t.Errorf("%s %q", got.State, got.Reason)
	}
	// If the answers cannot be read, the request waits for the next look, and
	// not for ever.
	w, _, _ = savedWorld(t)
	r = w.pending()[0]
	w.clk.Add(r.Expires.Sub(w.clk.Now()) + time.Second)
	w.eng.FailOnce("history", errReset)
	w.svc.SweepApprovals(ctx)
	if got := w.state(r.ID); got.State != approval.Pending {
		t.Errorf("with the answers unread: %s", got.State)
	}
	w.clk.Add(2 * time.Minute)
	w.eng.FailOnce("history", errReset)
	w.svc.SweepApprovals(ctx)
	if got := w.state(r.ID); got.State != approval.Expired {
		t.Errorf("minutes later: %s", got.State)
	}
}

// The client's question goes to a program. It tells no more than its access may
// read, while the owner's card does.
func TestTheClientsQuestionTellsOnlyWhatItsAccessReads(t *testing.T) {
	for _, reads := range []bool{false, true} {
		w, f, _, msg := gateWorld(t)
		w.svc.ApprovalsByClient = func(policy.Principal) bool { return true }
		g := writing("U1", "user:502")
		g.Approve = []string{"delete"}
		if !reads {
			g.ReadChats = nil
		}
		res, err := w.svc.ChatDelete(w.as(g), g, "U1", "user:502", app.DeleteRequest{IDs: []int{msg}})
		if err != nil {
			t.Fatal(err)
		}
		sees(t, "the card", f.lastText, "reads now: \"mine\"")
		prompt, err := w.svc.ApprovalPrompt(w.as(g), g, res.ApprovalID)
		if err != nil || strings.Contains(prompt, "mine") != reads || strings.Contains(prompt, "Bob") != reads {
			t.Errorf("may read: %v, the question: %q %v", reads, prompt, err)
		}
	}
}

// Long addresses leave room for the text, and what does not fit on a card is
// not forwarded unseen.
func TestWhatIsSaidFitsOnTheCard(t *testing.T) {
	w, f, _, _ := gateWorld(t)
	g := writing("U1", "user:501", "user:502")
	g.Approve = []string{"send"}
	text := strings.Repeat("[a](https://a.example/"+strings.Repeat("x", 290)+") ", 12) + "the end"
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: text, Format: "markdown"}); err != nil {
		t.Fatal(err)
	}
	sees(t, "long addresses", f.lastText, "more links", "the end")
	if facts := app.LinkFactsForTest([]engine.TextLink{{Text: "a\u202eb\nc", URL: "https://x.example/\n[the text \"b\" opens"}}, nil); strings.Count(facts, "\n") != 1 || strings.Contains(facts, "\u202e") {
		t.Errorf("%q", facts)
	}
	w, f, _, _ = gateWorld(t)
	var ids []int
	var list []engine.ChatMessage
	for id := 1; id <= 20; id++ {
		ids, list = append(ids, id), append(list, engine.ChatMessage{ID: id, FromID: "user:502", Text: fmt.Sprintf("number %d %s", id, strings.Repeat("word ", 60))})
	}
	w.eng.ChatMessages = map[string][]engine.ChatMessage{"user:502": list}
	before := f.sends
	if _, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: ids}); app.Code(err) != "invalid_request" || !strings.Contains(err.Error(), "fewer") || f.sends != before {
		t.Errorf("twenty at once: %v", err)
	}
	if _, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: ids[:5]}); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 5; id++ {
		sees(t, "five", f.lastText, fmt.Sprintf("│ number %d word", id))
	}
}

// A long upload ends with the service, which comes back to it, and does not hold
// the call in which it was approved.
func TestALongUploadHoldsNeitherTheServiceNorTheCall(t *testing.T) {
	defer app.SetClientTime(20 * time.Millisecond)()
	for _, inClient := range []bool{false, true} {
		w, f, spy, _ := gateWorld(t)
		w.svc.ApprovalsByClient = func(policy.Principal) bool { return true }
		slow := &minuteUpload{guarded: spy, hold: make(chan struct{})}
		w.svc.Chats = slow
		g := writing("U1", "user:502")
		g.Approve = []string{"send"}
		res, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", filed)
		if err != nil {
			t.Fatal(err)
		}
		pressed := make(chan struct{})
		if inClient {
			st, err := w.svc.DecideAsClient(w.as(g), g, res.ApprovalID, true)
			if err != nil || st.State != approval.Approved && st.State != approval.CarryingOut {
				t.Errorf("the call answers %+v %v", st, err)
			}
			close(pressed)
		} else {
			press := cardPress(t, f, true)
			go func() { defer close(pressed); w.svc.HandlePress(ctx, cardBot, press) }()
			for w.state(res.ApprovalID).State == approval.Pending {
				time.Sleep(time.Millisecond)
			}
		}
		began := time.Now()
		grace, done := context.WithTimeout(ctx, 20*time.Millisecond)
		if err := w.svc.Work.Stop(grace); err != nil {
			t.Error(err)
		}
		done()
		<-pressed
		r := w.state(res.ApprovalID)
		if took := time.Since(began); took > 5*time.Second || r.State != approval.Approved && r.State != approval.CarryingOut || spy.n != 0 {
			t.Errorf("in the client %v: %s %q after %v, %d requests", inClient, r.State, r.Reason, took, spy.n)
		}
	}
}

func TestScheduledApprovalBindsTheMediaAndDueDate(t *testing.T) {
	for name, change := range map[string]func(*engine.ChatMessage){
		"another photo": func(m *engine.ChatMessage) { m.Digest = "another" },
		"another time":  func(m *engine.ChatMessage) { m.Date = m.Date.Add(time.Hour) },
	} {
		w, f, g := approvalWorld(t)
		s := &scheduled{Engine: w.eng, ms: []engine.ChatMessage{{ID: 3, Text: "caption", Media: "photo", Digest: "first", Date: w.clk.Now().Add(time.Hour)}}}
		w.svc.Chats = s
		res, err := w.svc.ScheduledChange(w.as(g), g, "U1", "user:502", app.ScheduledRequest{MessageIDs: []int{3}, Do: "send_now"})
		if err != nil || res.State != app.PendingApproval {
			t.Fatal(res, err)
		}
		change(&s.ms[0])
		w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		if r := w.state(res.ApprovalID); r.Reason != approval.Changed || s.sent != nil {
			t.Errorf("%s: %s %q, sent %v", name, r.State, r.Reason, s.sent)
		}
	}
}

type lostForward struct{ *guarded }

func (e lostForward) Forward(ctx context.Context, a engine.Account, from string, ids []int, to string, first int64) ([]int, error) {
	e.count()
	if err := e.Engine.EditMessage(ctx, a, from, ids[0], "changed"); err != nil {
		return nil, err
	}
	return nil, errReset
}

func TestAForwardIsCheckedAgainAfterALostAnswer(t *testing.T) {
	w, f, spy, msg := gateWorld(t)
	w.svc.Chats = lostForward{spy}
	g := writing("U1", "user:501", "user:502")
	g.Approve = []string{"send"}
	res, err := w.svc.ChatForward(w.as(g), g, "U1", "user:501", app.ForwardRequest{From: "user:502", IDs: []int{msg}})
	if err != nil || res.State != app.PendingApproval {
		t.Fatal(res, err)
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r := w.state(res.ApprovalID); r.State != approval.Uncertain || spy.n != 1 {
		t.Errorf("%s %q, %d requests", r.State, r.Reason, spy.n)
	}
}

type changedAfterGate struct {
	*scheduled
	reads int
}

func (s *changedAfterGate) Scheduled(context.Context, engine.Account, string) ([]engine.ChatMessage, error) {
	s.reads++
	if s.reads == 3 { // after the card and the check at approval
		s.ms[0].Digest = "replacement"
	}
	return s.ms, nil
}

func TestScheduledApprovalStopsAnEditAfterTheGate(t *testing.T) {
	w, f, g := approvalWorld(t)
	s := &changedAfterGate{scheduled: &scheduled{Engine: w.eng, ms: []engine.ChatMessage{
		{ID: 3, Text: "caption", Media: "photo", Digest: "original", Date: w.clk.Now().Add(time.Hour)},
	}}}
	w.svc.Chats = s
	res, err := w.svc.ScheduledChange(w.as(g), g, "U1", "user:502", app.ScheduledRequest{MessageIDs: []int{3}, Do: "send_now"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatal(res, err)
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r := w.state(res.ApprovalID); r.Reason != approval.Changed || s.sent != nil {
		t.Errorf("%s %q, sent %v", r.State, r.Reason, s.sent)
	}
}
