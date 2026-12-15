package app_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/policy"
)

var cardBot = engine.Account{Tenant: "T1", User: "cards"}

// approvalWorld is a person's account whose sends to Bob wait for the
// owner, who approves through the bot "cards".
func approvalWorld(t *testing.T) (*world, *fakeBotWriter, policy.Grant) {
	t.Helper()
	w := sendWorld(t)
	f := &fakeBotWriter{}
	w.svc.BotWriter, w.svc.BotStore = f, botstore.New(w.db, w.clk.Now)
	w.svc.Approvals, w.svc.ApprovalBots, w.svc.ApprovalWindow = approval.New(w.db, w.clk.Now), map[string]engine.Account{"T1": cardBot}, 10*time.Minute
	w.svc.Audit, w.svc.Identities = audit.New(w.db, w.clk.Now), identity.New(w.db)
	w.isUser(cardBot, cardBotID)
	if _, err := w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T1', 'cards', 42, 1)`); err != nil {
		t.Fatal(err)
	}
	g := sender
	g.Approve = []string{"send"}
	return w, f, g
}

func cardPress(t *testing.T, f *fakeBotWriter, yes bool) botstore.Press {
	t.Helper()
	if len(f.buttons) != 1 || len(f.buttons[0]) != 2 {
		t.Fatalf("card buttons: %+v", f.buttons)
	}
	b := f.buttons[0][1]
	if yes {
		b = f.buttons[0][0]
	}
	return botstore.Press{Chat: "user:42", FromID: "user:42", Data: b.Data}
}

func TestAGatedSendWaitsForTheOwnersApproval(t *testing.T) {
	w, f, g := approvalWorld(t)
	req := app.ChatSendRequest{Text: "the deal is off", IdempotencyKey: "a1"}
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", req)
	if err != nil || res.State != app.PendingApproval || res.ApprovalID == "" || res.Expires.IsZero() {
		t.Fatalf("parked: %+v %v", res, err)
	}
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Fatalf("sent before approval: %d", n)
	}
	if f.lastChat != "user:42" || !strings.HasPrefix(f.lastText, "🔐 sender wants to send a message\n") ||
		!strings.Contains(f.lastText, "│ the deal is off") || !strings.Contains(f.lastText, "Until "+res.Expires.Local().Format("15:04")) {
		t.Errorf("card: %q to %s", f.lastText, f.lastChat)
	}
	// Asking again waits for the same card.
	again, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:502", req)
	if again.ApprovalID != res.ApprovalID || f.sends != 1 {
		t.Errorf("asked again: %+v, %d cards", again, f.sends)
	}
	// Someone else's press, or a forged nonce, does nothing.
	p := cardPress(t, f, true)
	stranger := p
	stranger.FromID = "user:666"
	w.svc.HandlePress(ctx, cardBot, stranger)
	forged := p
	forged.Data = p.Data[:strings.LastIndex(p.Data, ":")+1] + "forged"
	w.svc.HandlePress(ctx, cardBot, forged)
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Fatalf("sent without the owner: %d", n)
	}
	_, before, _ := strings.Cut(f.lastText, "\n")
	// The owner approves: it is sent once, as asked.
	w.svc.HandlePress(ctx, cardBot, p)
	w.svc.HandlePress(ctx, cardBot, p)
	if n := w.eng.SentTo("user:502"); n != 1 {
		t.Fatalf("after approval: %d sent", n)
	}
	st, err := w.svc.ApprovalStatus(w.as(g), g, res.ApprovalID, 0)
	if err != nil || st.State != approval.Done || !strings.Contains(string(st.Result), `"message_id"`) {
		t.Errorf("status: %+v %v", st, err)
	}
	if !strings.HasSuffix(f.editText, before) || !strings.HasPrefix(f.editText, "✅ Approved and done "+w.clk.Now().Local().Format("15:04")+"\nSent to user:502") || f.edited != nil {
		t.Errorf("card after approval: %q", f.editText)
	}
	other := g
	other.Name = "someone-else"
	if _, err := w.svc.ApprovalStatus(w.as(other), other, res.ApprovalID, 0); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("another caller's approval: %v", err)
	}
	entries, _ := w.svc.AuditOwn(ctx, g, app.AuditQuery{})
	var actions []string
	for _, e := range entries.Entries {
		actions = append(actions, e.Action)
	}
	if got := strings.Join(actions, ","); !strings.Contains(got, "approval requested") || !strings.Contains(got, "approval approved") || !strings.Contains(got, "chat send") {
		t.Errorf("audit: %s", got)
	}
}

func TestADeniedOrExpiredSendNeverGoesOut(t *testing.T) {
	w, f, g := approvalWorld(t)
	denied, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "one", IdempotencyKey: "d1"})
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, false))
	if st, _ := w.svc.ApprovalStatus(w.as(g), g, denied.ApprovalID, 0); st.State != approval.Denied || !strings.HasPrefix(f.editText, "❌") {
		t.Errorf("denied: %+v %q", st, f.editText)
	}
	late, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "two", IdempotencyKey: "d2"})
	approve := cardPress(t, f, true)
	w.clk.Add(11 * time.Minute)
	w.svc.SweepApprovals(ctx)
	w.svc.HandlePress(ctx, cardBot, approve)
	if st, _ := w.svc.ApprovalStatus(w.as(g), g, late.ApprovalID, 0); st.State != approval.Expired || !strings.HasPrefix(f.editText, "⌛") {
		t.Errorf("expired: %+v %q", st, f.editText)
	}
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("%d sent after denial and expiry", n)
	}
}

func TestOnlyTheListedChatsWaitAndCardsCannotBeForged(t *testing.T) {
	w, f, g := approvalWorld(t)
	g.SendTo = []string{"user:502", "user:501"}
	g.ApproveChats = []string{"user:501"}
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "free", IdempotencyKey: "c1"})
	if err != nil || res.State == app.PendingApproval || w.eng.SentTo("user:502") != 1 {
		t.Errorf("an ungated chat: %+v %v", res, err)
	}
	if res, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:501", app.ChatSendRequest{Text: "gated", IdempotencyKey: "c2"}); res.State != app.PendingApproval {
		t.Errorf("a gated chat: %+v", res)
	}
	_ = f
	// No pairing: a gated write is refused, not sent.
	w.db.Exec(`DELETE FROM bot_owner`)
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:501", app.ChatSendRequest{Text: "x", IdempotencyKey: "c3"}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without a paired owner: %v", err)
	}
}

func TestAnAgentCannotSendApprovalButtons(t *testing.T) {
	w, _ := botWriterWorld(t)
	_, err := w.svc.ChatSend(ctx, botAgent, "U1", "user:42", app.ChatSendRequest{Text: "x", IdempotencyKey: "f1",
		Buttons: [][]engine.OutButton{{{Text: "✅ Approve", Data: "apv:y:abc:def"}}}})
	var input *app.InputError
	if !errors.As(err, &input) {
		t.Errorf("a forged approval button: %v", err)
	}
}

func TestAFloodWaitAfterApprovalFailsCleanlyAndAStuckApprovalIsClosed(t *testing.T) {
	w, f, g := approvalWorld(t)
	res, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "busy", IdempotencyKey: "fl1"})
	w.eng.FloodOnce("send_to", 120*time.Second)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	st, _ := w.svc.ApprovalStatus(w.as(g), g, res.ApprovalID, 0)
	if st.State != approval.Failed || st.Reason != "flood_wait" || !strings.Contains(f.editText, "wait 120 s") {
		t.Errorf("after a flood wait: %+v %q", st, f.editText)
	}
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("%d sent", n)
	}
	// One that was approved and never begun does not wait for ever.
	stuck, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "stuck", IdempotencyKey: "fl2"})
	if _, done, err := w.svc.Approvals.Approve(ctx, stuck.ApprovalID); err != nil || !done {
		t.Fatal(done, err)
	}
	w.clk.Add(11 * time.Minute)
	w.svc.SweepApprovals(ctx)
	if st, _ := w.svc.ApprovalStatus(w.as(g), g, stuck.ApprovalID, 0); st.State != approval.Expired || !strings.Contains(f.editText, "Nothing was done") || w.eng.SentTo("user:502") != 0 {
		t.Errorf("a stuck approval: %+v %q", st, f.editText)
	}
}

func TestApprovalInSavedMessagesByReply(t *testing.T) {
	w := sendWorld(t)
	w.svc.Approvals, w.svc.ApprovalsInSaved, w.svc.ApprovalWindow = approval.New(w.db, w.clk.Now), true, 10*time.Minute
	w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: "user:500", Kind: "user", Title: "Saved Messages"})
	g := policy.Grant{Name: "helper", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeSend},
		SendTo: []string{"user:502", "user:500"}, Approve: []string{"send"}}
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "see you at six", IdempotencyKey: "s1"})
	if err != nil || res.State != "pending_approval" {
		t.Fatalf("parked: %+v %v", res, err)
	}
	card := w.eng.LastSentID("user:500")
	if card == 0 {
		t.Fatal("no card in Saved Messages")
	}
	// The agent cannot answer the card itself.
	ungated := g
	ungated.Approve = nil
	if _, err := w.svc.ChatSend(w.as(ungated), ungated, "U1", "user:500", app.ChatSendRequest{Text: "ok", ReplyTo: card, IdempotencyKey: "s2"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("an agent's ok: %v", err)
	}
	// The owner's reply carries it out on the next sweep.
	w.eng.ChatMessages = map[string][]engine.ChatMessage{"user:500": {{ID: card + 1, Text: "OK", ReplyTo: card, Out: true}}}
	w.svc.SweepApprovals(ctx)
	st, _ := w.svc.ApprovalStatus(w.as(g), g, res.ApprovalID, 0)
	if st.State != approval.Done || w.eng.SentTo("user:502") != 1 {
		t.Errorf("after ok: %+v, %d sent", st, w.eng.SentTo("user:502"))
	}
	// A no denies.
	res2, _ := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "or seven", IdempotencyKey: "s3"})
	card2 := w.eng.LastSentID("user:500")
	w.eng.ChatMessages["user:500"] = append(w.eng.ChatMessages["user:500"], engine.ChatMessage{ID: card2 + 1, Text: "no", ReplyTo: card2, Out: true})
	w.svc.SweepApprovals(ctx)
	if st, _ := w.svc.ApprovalStatus(w.as(g), g, res2.ApprovalID, 0); st.State != approval.Denied || w.eng.SentTo("user:502") != 1 {
		t.Errorf("after no: %+v", st)
	}
}
