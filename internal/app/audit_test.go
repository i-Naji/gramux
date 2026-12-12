package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/jobs"
)

func auditWorld(t *testing.T) *world {
	t.Helper()
	w := sendWorld(t)
	w.svc.Audit = audit.New(w.db, w.clk.Now, 0)
	return w
}

func TestWritesAndRefusalsAreAuditedAndReadsAreNot(t *testing.T) {
	w := auditWorld(t)
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "secret plans at six", IdempotencyKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	// A refused send, and a read that is allowed: only the refusal counts.
	if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:501", app.ChatSendRequest{Text: "x", IdempotencyKey: "k2"}); !errors.Is(err, app.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := w.svc.ChatRead(ctx, reader, "U1", "user:501", app.HistoryQuery{}); err != nil {
		t.Fatal(err)
	}
	own, err := w.svc.AuditOwn(ctx, sender, app.AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(own.Entries) != 2 {
		t.Fatalf("entries: %+v", own.Entries)
	}
	refused, sent := own.Entries[0], own.Entries[1] // newest first
	if sent.Action != "chat send" || sent.Target != "user:502" || sent.Outcome != app.ActionDone ||
		sent.ActionID != res.ActionID || sent.MessageIDs == "" || len(sent.PayloadHash) < 32 || sent.Account != "U1" {
		t.Errorf("the send: %+v", sent)
	}
	if refused.Outcome != "forbidden" || refused.Target != "user:501" || refused.PayloadHash != "" {
		t.Errorf("the refusal: %+v", refused)
	}
	// Readers only see their own: the read left nothing for them.
	if mine, _ := w.svc.AuditOwn(ctx, reader, app.AuditQuery{}); len(mine.Entries) != 0 {
		t.Errorf("the reader sees %+v", mine.Entries)
	}
	denied, _ := w.svc.AuditOwn(ctx, sender, app.AuditQuery{DeniedOnly: true})
	if len(denied.Entries) != 1 {
		t.Errorf("denied only: %+v", denied.Entries)
	}
	// No message text is kept anywhere in the log.
	var n int
	if err := w.db.QueryRow(`SELECT COUNT(*) FROM audit WHERE action || target || outcome || message_ids || reason LIKE '%secret%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("text in the audit log: %d %v", n, err)
	}
}

func TestAuditOwnStaysWithinTheGrant(t *testing.T) {
	w := auditWorld(t)
	if _, err := w.svc.AuditOwn(ctx, sender, app.AuditQuery{Account: "U2"}); !errors.Is(err, app.ErrForbidden) {
		t.Errorf("another account: %v", err)
	}
	other := sender
	other.Tenant = "T2"
	if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "hi", IdempotencyKey: "k3"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.svc.AuditOwn(ctx, other, app.AuditQuery{}); len(got.Entries) != 0 {
		t.Errorf("a same-named caller of another tenant sees %+v", got.Entries)
	}
	if _, err := w.svc.AuditOwn(ctx, sender, app.AuditQuery{Limit: 500}); err == nil {
		t.Error("limit 500 accepted")
	}
}

func TestOldEntriesArePruned(t *testing.T) {
	w := sendWorld(t)
	now := w.clk.Now()
	clock := now
	store := audit.New(w.db, func() time.Time { return clock }, 24*time.Hour)
	if err := store.Record(ctx, audit.Entry{At: now.Add(-48 * time.Hour), Account: "U1", Caller: "c", Action: "chat send", Outcome: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(ctx, audit.Entry{Account: "U1", Caller: "c", Action: "chat send", Outcome: "done"}); err != nil {
		t.Fatal(err)
	}
	list, err := store.List(ctx, audit.Query{})
	if err != nil || len(list) != 1 {
		t.Fatalf("after pruning: %+v %v", list, err)
	}
	if !strings.HasPrefix(list[0].Action, "chat") {
		t.Errorf("kept: %+v", list[0])
	}
}

// failing panics on a send and on a press.
type failing struct{ *fake.Engine }

func (failing) SendTo(context.Context, engine.Account, string, int64, string, engine.SendOptions) (int, error) {
	panic("odd chat")
}

func TestAWriteThatPanicsIsNotOnRecordAsDone(t *testing.T) {
	w := auditWorld(t)
	log := logged(w)
	w.svc.Chats = failing{w.eng}
	survive := func(f func()) {
		defer func() {
			if recover() == nil {
				t.Error("nothing panicked")
			}
		}()
		f()
	}
	survive(func() {
		_, _ = w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"})
	})
	own, err := w.svc.AuditOwn(ctx, sender, app.AuditQuery{})
	if err != nil || len(own.Entries) != 1 || own.Entries[0].Outcome != "internal" {
		t.Errorf("the audit has %+v %v", own.Entries, err)
	}
	if !strings.Contains(log.String(), "outcome=internal") {
		t.Errorf("the log:\n%s", log.String())
	}
	// Research has audit lines of its own.
	w.svc.Jobs = &jobs.Store{} // no database: creating a job panics
	survive(func() { _, _, _ = w.svc.Start(w.as(owner), owner, w.base()) })
	if own, err = w.svc.AuditOwn(ctx, owner, app.AuditQuery{}); err != nil || len(own.Entries) != 1 || own.Entries[0].Outcome != "internal" {
		t.Errorf("the audit of a research start has %+v %v", own.Entries, err)
	}
}
