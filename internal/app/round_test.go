package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/policy"
)

// A database that cannot be read says nothing about an access: a job tries
// again, and an approval tells why nothing was done.
func TestAFaultIsNotTakenForARevocation(t *testing.T) {
	fault := errors.New("database is locked")
	t.Run("a job", func(t *testing.T) {
		w := newWorld(t)
		job, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
		if err != nil {
			t.Fatal(err)
		}
		w.auth.fail(3, fault)
		w.drain()
		if got := w.status(owner, job.ID); got.State != jobs.Waiting || strings.Contains(got.Reason, "revoked") {
			t.Fatalf("after a fault: %s %q", got.State, got.Reason)
		}
		w.clk.Add(time.Minute)
		w.drain()
		if got := w.status(owner, job.ID); got.State != jobs.Done || len(w.eng.Delivered()) != 1 {
			t.Errorf("once it was over: %s %q, %d delivered", got.State, got.Reason, len(w.eng.Delivered()))
		}
	})
	for look, name := range map[int]string{1: "an approval, at the press", 2: "an approval, right before it is sent"} {
		t.Run(name, func(t *testing.T) {
			w, f, g := approvalWorld(t)
			log := logged(w)
			caller := w.login("first", g)
			res, err := w.svc.ChatSend(caller, g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"})
			if err != nil {
				t.Fatal(err)
			}
			w.auth.fail(look, fault)
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
			r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID)
			if w.eng.SentTo("user:502") != 0 || r.State != approval.Failed || r.Reason != "not_sent" {
				t.Errorf("%d sent, the request: %s %q", w.eng.SentTo("user:502"), r.State, r.Reason)
			}
			if !strings.Contains(f.editText, "could not be checked") || strings.Contains(f.editText, "revoked") {
				t.Errorf("the card: %q", f.editText)
			}
			if got := approvalsAudited(t, w); len(got) != 1 || got[0] != "not_sent" {
				t.Errorf("the audit log has the approval as %q", got)
			}
			if !strings.Contains(log.String(), "database is locked") {
				t.Errorf("the cause is not in the log:\n%s", log.String())
			}
		})
	}
}

// longText becomes four messages.
var longText = strings.Repeat("word ", 3000)

// afterSend runs something after each message that went out.
type afterSend struct {
	*fake.Engine
	after func()
}

func (e *afterSend) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	n, err := e.Engine.SendTo(ctx, a, chat, id, text, o)
	e.after()
	return n, err
}

// An access that ends in the middle of a long message sends no more of it.
// What went out is said as it is.
func TestALongMessageStopsWhenItsAccessEnds(t *testing.T) {
	check := func(t *testing.T, w *world, raw, reason, outcome string) {
		t.Helper()
		if n := w.eng.SentTo("user:502"); n != 1 {
			t.Errorf("%d parts went out", n)
		}
		var res app.ActionResult
		if err := json.Unmarshal([]byte(raw), &res); err != nil || res.State != "partly_sent" || len(res.MessageIDs) != 1 || res.Parts != 4 {
			t.Errorf("the result: %s %v", raw, err)
		}
		if reason != "partly_sent" || outcome != "partly_sent" {
			t.Errorf("reason %q, audit %q", reason, outcome)
		}
	}
	entry := func(t *testing.T, w *world, action string) audit.Entry {
		t.Helper()
		list, err := w.svc.Audit.List(ctx, audit.Query{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			if e.Action == action {
				return e
			}
		}
		t.Fatalf("no %s in %+v", action, list)
		return audit.Entry{}
	}
	t.Run("approved", func(t *testing.T) {
		w, f, g := approvalWorld(t)
		w.svc.Chats = &afterSend{w.eng, func() { w.auth.revoke("t:first") }}
		res, err := w.svc.ChatSend(w.login("first", g), g, "U1", "user:502", app.ChatSendRequest{Text: longText, IdempotencyKey: "k"})
		if err != nil {
			t.Fatal(err)
		}
		w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID)
		approved := entry(t, w, "approval approved")
		check(t, w, r.Result, r.State, approved.Outcome)
		for _, e := range []audit.Entry{approved, entry(t, w, "chat send")} {
			if e.Outcome != "partly_sent" || !strings.Contains(e.Reason, "1 of 4") || e.MessageIDs == "" {
				t.Errorf("audited: %+v", e)
			}
		}
		if !strings.Contains(f.editText, "1 of 4") || strings.Contains(f.editText, "Nothing was done") || strings.Contains(f.editText, "and done") || !strings.Contains(f.editText, "revoked") {
			t.Errorf("the card: %q", f.editText)
		}
	})
	t.Run("sent directly", func(t *testing.T) {
		w := sendWorld(t)
		w.svc.Audit = audit.New(w.db, w.clk.Now)
		w.svc.Chats = &afterSend{w.eng, func() { w.auth.revoke("t:first") }}
		caller := w.login("first", sender)
		req := app.ChatSendRequest{Text: longText, IdempotencyKey: "k"}
		_, err := w.svc.ChatSend(caller, sender, "U1", "user:502", req)
		var part *app.PartlySent
		if !errors.As(err, &part) || len(part.Sent) != 1 || part.Total != 4 || !strings.Contains(app.Explain(err).Text(), "1 of 4") {
			t.Fatalf("the answer: %v", err)
		}
		// The key sends the rest for whoever has the name now, if they may, and
		// never the first part again.
		w.svc.Chats = w.eng
		again, err := w.svc.ChatSend(w.login("second", sender), sender, "U1", "user:502", req)
		if err != nil || again.State != app.ActionDone || len(again.MessageIDs) != 4 || w.eng.SentTo("user:502") != 4 {
			t.Fatalf("the key again: %+v %v, %d sent", again, err, w.eng.SentTo("user:502"))
		}
	})
	t.Run("the check fails", func(t *testing.T) {
		w := sendWorld(t)
		caller := w.login("first", sender)
		w.svc.Chats = &afterSend{w.eng, func() { w.auth.fail(1, errors.New("database is locked")) }}
		_, err := w.svc.ChatSend(caller, sender, "U1", "user:502", app.ChatSendRequest{Text: longText, IdempotencyKey: "k"})
		if text := app.Explain(err).Text(); !strings.Contains(text, "1 of 4") || strings.Contains(text, "revoked") || w.eng.SentTo("user:502") != 1 {
			t.Errorf("the answer: %s, %d sent", text, w.eng.SentTo("user:502"))
		}
	})
	t.Run("to the owner", func(t *testing.T) {
		w, f := ownerWorld(t)
		f.after = func() { w.auth.revoke("t:first") }
		_, err := w.svc.NotifyOwner(w.login("first", agentWithOwner), agentWithOwner, app.OwnerMessage{Text: longText, IdempotencyKey: "k"})
		var part *app.PartlySent
		if !errors.As(err, &part) || len(part.Sent) != 1 || part.Total != 4 || f.sends != 1 {
			t.Errorf("the answer: %v, %d sent", err, f.sends)
		}
	})
}

// slowUpload ends the access while the files go up.
type slowUpload struct {
	*fake.Engine
	during func()
}

func (e *slowUpload) Upload(ctx context.Context, a engine.Account, chat string, f engine.OutFile) (engine.Upload, error) {
	e.during()
	return e.Engine.Upload(ctx, a, chat, f)
}

// A file can take long to go up. The message that shows it comes after, and
// only for an access that still stands.
func TestAFileIsNotSentForAnAccessThatEndedDuringTheUpload(t *testing.T) {
	for name, send := range map[string]func(w *world, ctx context.Context) error{
		"a file": func(w *world, ctx context.Context) error {
			_, err := w.svc.ChatSendFile(ctx, sender, "U1", "user:502", app.FileSendRequest{Name: "a.txt", Data: "aGk=", IdempotencyKey: "k"})
			return err
		},
		"an album": func(w *world, ctx context.Context) error {
			_, err := w.svc.AlbumSend(ctx, sender, "U1", "user:502", app.AlbumRequest{IdempotencyKey: "k",
				Files: []app.FileSendRequest{{Name: "a.txt", Data: "aGk="}, {Name: "b.txt", Data: "aGk="}}})
			return err
		},
	} {
		w := sendWorld(t)
		caller := w.login("first", sender)
		w.svc.Chats = &slowUpload{w.eng, func() { w.auth.revoke("t:first") }}
		err := send(w, caller)
		if !errors.Is(err, policy.ErrAccessEnded) || app.Code(err) != "forbidden" || w.eng.SentTo("user:502") != 0 {
			t.Errorf("%s: %v, %d sent", name, err, w.eng.SentTo("user:502"))
		}
	}
}

// Research is one job for each account and key. An access that did not change
// is not held up by the job of one that ended.
func TestResearchOfALiveAccessDoesNotDependOnOneThatEnded(t *testing.T) {
	neighbour := owner
	neighbour.Name = "neighbour"
	for _, key := range []string{"", "mine"} {
		t.Run("key "+key, func(t *testing.T) {
			w := newWorld(t)
			req := w.base()
			req.IdempotencyKey = key
			a, _, err := w.svc.Start(w.login("first", owner), owner, req)
			if err != nil {
				t.Fatal(err)
			}
			b := w.login("second", neighbour)
			// While both stand they share it.
			if j, created, err := w.svc.Start(b, neighbour, req); err != nil || created || j.ID != a.ID {
				t.Fatalf("the same question: %+v %v %v", j, created, err)
			}
			w.auth.revoke("t:first")

			// Unfinished: B's call makes a job of its own.
			j, created, err := w.svc.Start(b, neighbour, req)
			if err != nil || !created || j.ID == a.ID {
				t.Fatalf("after A ended: %+v %v %v", j, created, err)
			}
			if old := w.status(owner, a.ID); old.State != jobs.Failed || !strings.Contains(old.Reason, "revoked") {
				t.Errorf("A's job: %s %q", old.State, old.Reason)
			}
			w.drain()
			if got := w.status(neighbour, j.ID); got.State != jobs.Done {
				t.Errorf("B's job: %s %q", got.State, got.Reason)
			}
			if again, created, err := w.svc.Start(b, neighbour, req); err != nil || created || again.ID != j.ID {
				t.Errorf("B again: %+v %v %v", again, created, err)
			}
			if n := len(w.eng.Delivered()); n != 1 {
				t.Errorf("%d results were delivered", n)
			}
		})
		t.Run("stopped already, key "+key, func(t *testing.T) {
			w := newWorld(t)
			req := w.base()
			req.IdempotencyKey = key
			a, _, err := w.svc.Start(w.login("first", owner), owner, req)
			if err != nil {
				t.Fatal(err)
			}
			w.auth.revoke("t:first")
			w.drain()
			if j, created, err := w.svc.Start(w.login("second", neighbour), neighbour, req); err != nil || !created || j.ID == a.ID {
				t.Errorf("B: %+v %v %v", j, created, err)
			}
		})
	}
	t.Run("the key of another question", func(t *testing.T) {
		w := newWorld(t)
		req := w.base()
		req.IdempotencyKey = "mine"
		if _, _, err := w.svc.Start(w.login("first", owner), owner, req); err != nil {
			t.Fatal(err)
		}
		req.Question = "something else"
		b := w.login("second", neighbour)
		if _, _, err := w.svc.Start(b, neighbour, req); !errors.Is(err, jobs.ErrKeyReused) {
			t.Errorf("while A stands: %v", err)
		}
		w.auth.revoke("t:first")
		if _, created, err := w.svc.Start(b, neighbour, req); err != nil || !created {
			t.Errorf("after A ended: %v %v", created, err)
		}
	})
	t.Run("the key of before the access was recorded", func(t *testing.T) {
		w := newWorld(t)
		req := w.base()
		req.IdempotencyKey = "mine"
		caller := w.login("first", owner)
		a, _, err := w.svc.Start(caller, owner, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.db.Exec(`UPDATE job SET credential = '', grant_digest = ''`); err != nil {
			t.Fatal(err)
		}
		j, created, err := w.svc.Start(caller, owner, req)
		if err != nil || !created || j.ID == a.ID {
			t.Fatalf("the same key: %+v %v %v", j, created, err)
		}
		w.drain()
		if got := w.status(owner, j.ID); got.State != jobs.Done {
			t.Errorf("the new job: %s %q", got.State, got.Reason)
		}
	})
	t.Run("a finished one stays", func(t *testing.T) {
		w := newWorld(t)
		a, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
		if err != nil {
			t.Fatal(err)
		}
		w.drain()
		w.auth.revoke("t:first")
		if j, created, err := w.svc.Start(w.login("second", neighbour), neighbour, w.base()); err != nil || created || j.ID != a.ID {
			t.Errorf("the same question: %+v %v %v", j, created, err)
		}
	})
	t.Run("a fault", func(t *testing.T) {
		w := newWorld(t)
		a, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
		if err != nil {
			t.Fatal(err)
		}
		b := w.login("second", neighbour)
		w.auth.fail(1, errors.New("database is locked"))
		if _, _, err := w.svc.Start(b, neighbour, w.base()); err == nil || errors.Is(err, policy.ErrForbidden) || app.Code(err) != "not_sent" {
			t.Errorf("the answer: %v (%s)", err, app.Code(err))
		}
		if got := w.status(owner, a.ID); got.State != jobs.Queued {
			t.Errorf("A's job: %s %q", got.State, got.Reason)
		}
	})
	t.Run("two at once", func(t *testing.T) {
		w := newWorld(t)
		a, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
		if err != nil {
			t.Fatal(err)
		}
		w.auth.revoke("t:first")
		b := w.login("second", neighbour)
		var all sync.WaitGroup
		var mu sync.Mutex
		ids, made := map[string]bool{}, 0
		for range 8 {
			all.Go(func() {
				j, created, err := w.svc.Start(b, neighbour, w.base())
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					t.Error(err)
				}
				ids[j.ID] = true
				if created {
					made++
				}
			})
		}
		all.Wait()
		if len(ids) != 1 || made != 1 || ids[a.ID] {
			t.Errorf("%d jobs, %d made", len(ids), made)
		}
	})
}

// The job that is ended may be at work. Nothing more of it is kept or sent.
func TestAJobThatIsReplacedWhileItRunsStops(t *testing.T) {
	w := newWorld(t)
	a, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	claim, err := w.runner.Store.Claim(ctx, "w1", lease)
	if err != nil || claim == nil {
		t.Fatal(claim, err)
	}
	w.auth.revoke("t:first")
	neighbour := owner
	neighbour.Name = "neighbour"
	if _, created, err := w.svc.Start(w.login("second", neighbour), neighbour, w.base()); err != nil || !created {
		t.Fatal(created, err)
	}
	if err := claim.Finish(ctx, jobs.Done, ""); !errors.Is(err, jobs.ErrLostLease) {
		t.Errorf("the old worker wrote on: %v", err)
	}
	if got := w.status(owner, a.ID); got.State != jobs.Failed {
		t.Errorf("A's job: %s", got.State)
	}
}

// A delivery of several parts that stops says how many arrived.
func TestAStoppedDeliverySaysHowMuchArrived(t *testing.T) {
	w := newWorld(t)
	w.worker.Limits.PartUnits = 400
	job, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	w.auth.after = func(int) {
		if len(w.eng.Delivered()) == 1 {
			w.auth.revoke("t:first")
		}
	}
	w.drain()
	got := w.status(owner, job.ID).Delivery
	if n := len(w.eng.Delivered()); n != 1 || got.Parts < 2 {
		t.Fatalf("%d of %d parts were delivered", n, got.Parts)
	}
	if got.State != app.DeliveryPartly || !strings.Contains(got.Reason, "access_ended") || !strings.Contains(got.Reason, "1 of ") {
		t.Errorf("the delivery: %+v", got)
	}
}

// One whose parts all arrived is sent, though its job was stopped before it
// could say so.
func TestADeliveryThatArrivedWholeIsSent(t *testing.T) {
	w := newWorld(t)
	w.worker.Limits.PartUnits = 400
	job, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	w.drain()
	// The service stopped after the last part, and the access ended meanwhile.
	if _, err := w.db.Exec(`UPDATE job SET state = 'waiting', delivery = 'pending', finished_at = 0, next_run_at = 0`); err != nil {
		t.Fatal(err)
	}
	w.auth.revoke("t:first")
	w.drain()
	got := w.status(owner, job.ID)
	if got.Delivery.State != outbox.Sent || got.Delivery.Reason != "" || len(w.eng.Delivered()) < 2 {
		t.Errorf("%s %q, %d parts arrived", got.Delivery.State, got.Delivery.Reason, len(w.eng.Delivered()))
	}
	if got.State != jobs.Failed {
		t.Fatalf("the job was not stopped, so this tests nothing: %s", got.State)
	}
}
