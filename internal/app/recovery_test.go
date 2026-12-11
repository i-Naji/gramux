package app_test

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
)

// die ends the worker where it stands, the way a killed process does: no
// further statement runs and open transactions roll back. The runner turns a
// panic into a failed step, so a panic would not model this.
func die() { runtime.Goexit() }

// dying is an engine whose process dies right after one of its calls has
// reached Telegram: the call is applied and its answer is never seen.
type dying struct {
	engine.Research
	calls, at int
}

func (d *dying) hit() {
	d.calls++
	if d.calls == d.at {
		die()
	}
}

func (d *dying) Resolve(ctx context.Context, a engine.Account, ref string) (string, error) {
	defer d.hit()
	return d.Research.Resolve(ctx, a, ref)
}

func (d *dying) Membership(ctx context.Context, a engine.Account, peer string) (engine.Membership, error) {
	defer d.hit()
	return d.Research.Membership(ctx, a, peer)
}

func (d *dying) Join(ctx context.Context, a engine.Account, peer string) (engine.JoinOutcome, error) {
	defer d.hit()
	return d.Research.Join(ctx, a, peer)
}

func (d *dying) Search(ctx context.Context, a engine.Account, peer, term string) ([]engine.Message, error) {
	defer d.hit()
	return d.Research.Search(ctx, a, peer, term)
}

func (d *dying) History(ctx context.Context, a engine.Account, peer string, c engine.Cursor) (engine.Page, error) {
	defer d.hit()
	return d.Research.History(ctx, a, peer, c)
}

func (d *dying) Link(ctx context.Context, a engine.Account, ref engine.MsgRef) (string, error) {
	defer d.hit()
	return d.Research.Link(ctx, a, ref)
}

func (d *dying) Send(ctx context.Context, a engine.Account, id int64, text string) (int, error) {
	defer d.hit()
	return d.Research.Send(ctx, a, id, text)
}

// untilKilled runs jobs until none is runnable or the worker dies.
func (w *world) untilKilled() bool {
	done := make(chan bool)
	go func() {
		died := true
		defer func() { done <- died }()
		w.drain()
		died = false
	}()
	return <-done
}

// finish lets a restarted worker run the job to its end.
func (w *world) finish(id string) app.Job {
	w.t.Helper()
	for i := 0; i < 40; i++ {
		w.drain()
		if got := w.status(owner, id); got.State == jobs.Done {
			return got
		}
		w.clk.Add(lease/4 + time.Second)
	}
	w.t.Fatalf("job did not finish: %+v", w.status(owner, id))
	return app.Job{}
}

// summary is what must not depend on where a worker died.
func summary(r *app.Result) string {
	out := fmt.Sprint(r.Status, " ")
	for _, f := range r.Findings {
		out += fmt.Sprint(f.Ref, " ", f.Link, " ", f.ForwardedIn, " ")
	}
	for _, c := range r.Coverage {
		out += fmt.Sprint(c.Source, " ", c.Status, " ", c.Reason, " ", c.Pages, " ", c.Records, " ")
	}
	return out
}

func (w *world) check(t *testing.T, where string, id string, want string) {
	t.Helper()
	got := w.finish(id)
	if s := summary(w.result(owner, id)); s != want {
		t.Errorf("%s: result differs\n got %s\nwant %s", where, s, want)
	}
	if n := len(w.eng.Delivered()); n != 1 {
		t.Errorf("%s: %d messages in Saved Messages, want 1", where, n)
	}
	if d := got.Delivery.State; d != outbox.Sent && d != outbox.AppliedNoReceipt {
		t.Errorf("%s: delivery %+v", where, got.Delivery)
	}
	if n := w.eng.CallCounts()["join_request:C"]; n != 1 {
		t.Errorf("%s: %d join requests sent to C, want 1", where, n)
	}
}

func reference(t *testing.T) (want string, steps, calls int) {
	w := newWorld(t)
	count := &stepper{next: w.worker}
	probe := &dying{Research: w.eng}
	w.runner.Handler, w.worker.Research = count, probe
	j := w.start(owner, w.base())
	w.drain()
	if got := w.status(owner, j.ID); got.State != jobs.Done {
		t.Fatalf("reference run: %+v", got)
	}
	return summary(w.result(owner, j.ID)), count.steps, probe.calls
}

// A worker that dies between two steps loses nothing: the next one resumes
// and the owner gets the same result once.
func TestAJobSurvivesAWorkerDyingAfterAnyStep(t *testing.T) {
	want, steps, _ := reference(t)
	if steps < 15 {
		t.Fatalf("the reference run took %d steps; the job is not being stepped", steps)
	}
	t.Logf("%d steps", steps)
	for k := 0; k < steps; k++ {
		w := newWorld(t)
		w.runner.Handler = &stepper{next: w.worker, at: k, do: die}
		j := w.start(owner, w.base())
		if !w.untilKilled() {
			t.Fatalf("step %d: the worker did not die", k)
		}
		if got := w.status(owner, j.ID); got.State != jobs.Running {
			t.Fatalf("step %d: a dead worker's job is %s", k, got.State)
		}
		w.clk.Add(lease + time.Second)
		w.runner = &jobs.Runner{Store: w.svc.Jobs, Handler: w.worker, Owner: "w2", Lease: lease, Retry: time.Second, MaxFailures: 5}
		w.check(t, fmt.Sprintf("died before step %d", k), j.ID, want)
	}
}

// A worker that dies after Telegram applied a call, before the answer was
// stored, repeats that call. Reads repeat harmlessly; a join request and a
// send must not happen twice.
func TestAJobSurvivesAWorkerDyingAfterAnyTelegramCall(t *testing.T) {
	want, _, calls := reference(t)
	if calls < 20 {
		t.Fatalf("the reference run made %d calls", calls)
	}
	t.Logf("%d Telegram calls", calls)
	for k := 1; k <= calls; k++ {
		w := newWorld(t)
		w.worker.Research = &dying{Research: w.eng, at: k}
		j := w.start(owner, w.base())
		if !w.untilKilled() {
			t.Fatalf("call %d: the worker did not die", k)
		}
		w.clk.Add(lease + time.Second)
		w.worker.Research = w.eng
		w.runner = &jobs.Runner{Store: w.svc.Jobs, Handler: w.worker, Owner: "w2", Lease: lease, Retry: time.Second, MaxFailures: 5}
		got := w.finish(j.ID)
		r := w.result(owner, j.ID)
		// A join request that was applied and not recorded shows up as
		// "pending" where the uninterrupted run says "requested".
		s := summary(r)
		if s != want {
			t.Errorf("died after call %d: result differs\n got %s\nwant %s", k, s, want)
		}
		if n := len(w.eng.Delivered()); n != 1 {
			t.Errorf("died after call %d: %d messages in Saved Messages, want 1", k, n)
		}
		if d := got.Delivery.State; d != outbox.Sent && d != outbox.AppliedNoReceipt {
			t.Errorf("died after call %d: delivery %+v", k, got.Delivery)
		}
		if n := w.eng.CallCounts()["join_request:C"]; n != 1 {
			t.Errorf("died after call %d: %d join requests sent to C, want 1", k, n)
		}
	}
}

// Two workers on one database never both deliver: the one that lost its
// lease cannot commit.
func TestAWorkerThatLostItsLeaseCannotFinishTheJob(t *testing.T) {
	w := newWorld(t)
	j := w.start(owner, w.base())
	slow := &stepper{next: w.worker, at: 6, do: func() {
		// While the first worker is stuck, its lease runs out and a
		// second worker does the whole job.
		w.clk.Add(lease + time.Second)
		second := &jobs.Runner{Store: w.svc.Jobs, Handler: w.worker, Owner: "w2", Lease: lease, Retry: time.Second, MaxFailures: 5}
		for {
			worked, err := second.RunOne(ctx)
			if err != nil {
				t.Error(err)
			}
			if !worked {
				return
			}
		}
	}}
	w.runner.Handler = slow
	w.drain()
	if got := w.status(owner, j.ID); got.State != jobs.Done {
		t.Fatalf("job: %+v", got)
	}
	if n := len(w.eng.Delivered()); n != 1 {
		t.Errorf("%d messages in Saved Messages, want 1", n)
	}
	if !reflect.DeepEqual(refs(w.result(owner, j.ID)), []string{"A/101", "A/103", "B/202", "B/203", "B/204"}) {
		t.Errorf("findings = %v", refs(w.result(owner, j.ID)))
	}
}
