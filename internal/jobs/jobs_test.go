package jobs_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"fmt"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
	"strings"
)

var ctx = context.Background()

type clock = testkit.Clock

func open(t *testing.T) (*jobs.Store, *clock, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := testkit.NewClock()
	return jobs.NewStore(db, c.Now), c, db
}

func newJob(tenant, account, key, request string) jobs.New {
	return jobs.New{Tenant: tenant, Account: account, Caller: "cli", Key: key, Request: []byte(request), Deadline: 10 * time.Minute}
}

func create(t *testing.T, s *jobs.Store, n jobs.New) jobs.Job {
	t.Helper()
	j, _, err := s.Create(ctx, n)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestTheSameKeyAndRequestReturnTheSameJob(t *testing.T) {
	s, _, _ := open(t)
	first, created, err := s.Create(ctx, newJob("T1", "U1", "k1", `{"q":1}`))
	if err != nil || !created || first.ID == "" || first.State != jobs.Queued {
		t.Fatalf("first: %+v %v %v", first, created, err)
	}
	again, created, err := s.Create(ctx, newJob("T1", "U1", "k1", `{"q":1}`))
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("again: %+v created=%v err=%v, want job %s", again, created, err, first.ID)
	}
}

func TestAKeyReusedForADifferentRequestIsRefused(t *testing.T) {
	s, _, _ := open(t)
	create(t, s, newJob("T1", "U1", "k1", `{"q":1}`))
	if _, _, err := s.Create(ctx, newJob("T1", "U1", "k1", `{"q":2}`)); !errors.Is(err, jobs.ErrKeyReused) {
		t.Fatalf("err = %v, want ErrKeyReused", err)
	}
}

func TestAKeyIsScopedToItsAccount(t *testing.T) {
	s, _, _ := open(t)
	a := create(t, s, newJob("T1", "U1", "k1", `{"q":1}`))
	b := create(t, s, newJob("T2", "U2", "k1", `{"q":1}`))
	if a.ID == b.ID {
		t.Fatal("two tenants were given the same job")
	}
}

func TestAJobIsInvisibleToAnotherTenant(t *testing.T) {
	s, _, _ := open(t)
	j := create(t, s, newJob("T1", "U1", "k1", `{}`))
	if _, found, err := s.Get(ctx, "T2", j.ID); err != nil || found {
		t.Fatalf("T2 read T1's job: found=%v err=%v", found, err)
	}
	if _, found, err := s.RequestCancel(ctx, "T2", j.ID); err != nil || found {
		t.Fatalf("T2 cancelled T1's job: found=%v err=%v", found, err)
	}
	if got, _, _ := s.Get(ctx, "T1", j.ID); got.State != jobs.Queued {
		t.Fatalf("state = %s after another tenant's cancel", got.State)
	}
}

func TestAClaimedJobIsNotClaimedTwice(t *testing.T) {
	s, _, _ := open(t)
	j := create(t, s, newJob("T1", "U1", "k1", `{}`))
	c, err := s.Claim(ctx, "w1", time.Minute)
	if err != nil || c == nil || c.Job.ID != j.ID || c.Job.State != jobs.Running {
		t.Fatalf("claim: %+v %v", c, err)
	}
	if again, err := s.Claim(ctx, "w2", time.Minute); err != nil || again != nil {
		t.Fatalf("second claim: %+v %v", again, err)
	}
}

func TestAnExpiredLeaseIsTakenOverAndTheOldHolderIsFencedOut(t *testing.T) {
	s, clk, _ := open(t)
	create(t, s, newJob("T1", "U1", "k1", `{}`))
	old, _ := s.Claim(ctx, "w1", time.Minute)
	clk.Add(2 * time.Minute)
	fresh, err := s.Claim(ctx, "w2", time.Minute)
	if err != nil || fresh == nil {
		t.Fatalf("takeover: %+v %v", fresh, err)
	}
	err = old.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE job SET phase = 'stale' WHERE id = ?`, old.Job.ID)
		return err
	})
	if !errors.Is(err, jobs.ErrLostLease) {
		t.Fatalf("old holder wrote: %v, want ErrLostLease", err)
	}
	if got, _, _ := s.Get(ctx, "T1", old.Job.ID); got.Phase == "stale" {
		t.Fatal("the fenced-out write was committed")
	}
	if err := fresh.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE job SET phase = 'fresh' WHERE id = ?`, fresh.Job.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOneAccountRunsOneJobAtATime(t *testing.T) {
	s, _, _ := open(t)
	create(t, s, newJob("T1", "U1", "k1", `{}`))
	create(t, s, newJob("T1", "U1", "k2", `{}`))
	other := create(t, s, newJob("T2", "U2", "k1", `{}`))
	if c, _ := s.Claim(ctx, "w1", time.Minute); c == nil {
		t.Fatal("nothing claimed")
	}
	c, err := s.Claim(ctx, "w2", time.Minute)
	if err != nil || c == nil || c.Job.ID != other.ID {
		t.Fatalf("second claim = %+v %v, want the other account's job", c, err)
	}
	if c, _ := s.Claim(ctx, "w3", time.Minute); c != nil {
		t.Fatalf("a second job of a busy account was claimed: %s", c.Job.ID)
	}
}

func TestAWaitingJobRunsAgainOnlyWhenItsTimeComes(t *testing.T) {
	s, clk, _ := open(t)
	create(t, s, newJob("T1", "U1", "k1", `{}`))
	c, _ := s.Claim(ctx, "w1", time.Minute)
	if err := c.Wait(ctx, clk.Now().Add(30*time.Second), "flood_wait"); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Get(ctx, "T1", c.Job.ID)
	if got.State != jobs.Waiting || got.Reason != "flood_wait" {
		t.Fatalf("after wait: %+v", got)
	}
	if again, _ := s.Claim(ctx, "w1", time.Minute); again != nil {
		t.Fatal("claimed before its time")
	}
	clk.Add(31 * time.Second)
	if again, _ := s.Claim(ctx, "w1", time.Minute); again == nil {
		t.Fatal("not claimed when its time came")
	}
}

func TestCancelStopsAQueuedJobAtOnceAndFlagsARunningOne(t *testing.T) {
	s, _, _ := open(t)
	queued := create(t, s, newJob("T1", "U1", "k1", `{}`))
	got, found, err := s.RequestCancel(ctx, "T1", queued.ID)
	if err != nil || !found || got.State != jobs.Cancelled {
		t.Fatalf("queued: %+v %v %v", got, found, err)
	}
	create(t, s, newJob("T1", "U1", "k2", `{}`))
	c, _ := s.Claim(ctx, "w1", time.Minute)
	got, _, _ = s.RequestCancel(ctx, "T1", c.Job.ID)
	if got.State != jobs.Running || !got.CancelRequested {
		t.Fatalf("running: %+v", got)
	}
	if asked, err := c.CancelRequested(ctx); err != nil || !asked {
		t.Fatalf("the holder does not see the request: %v %v", asked, err)
	}
	if err := c.Finish(ctx, jobs.Cancelled, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(ctx, "T1", c.Job.ID); got.State != jobs.Cancelled || got.Finished.IsZero() {
		t.Fatalf("after finish: %+v", got)
	}
}

func TestCancelDoesNotChangeAFinishedJob(t *testing.T) {
	s, _, _ := open(t)
	create(t, s, newJob("T1", "U1", "k1", `{}`))
	c, _ := s.Claim(ctx, "w1", time.Minute)
	if err := c.Finish(ctx, jobs.Done, ""); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.RequestCancel(ctx, "T1", c.Job.ID)
	if got.State != jobs.Done || got.CancelRequested {
		t.Fatalf("after cancel of a finished job: %+v", got)
	}
}

// Meaningful under -race: a caller may wake the runner while it starts.
func TestWakingARunnerThatIsStartingIsSafe(t *testing.T) {
	s, _, _ := open(t)
	r := &jobs.Runner{Store: s, Handler: idle{}, Owner: "w", Lease: time.Minute, Poll: time.Hour, Retry: time.Second, MaxFailures: 3}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(run) }()
	for i := 0; i < 100; i++ {
		r.Wake()
	}
	cancel()
	<-done
}

type idle struct{}

func (idle) Step(context.Context, *jobs.Claim) (jobs.Outcome, error) {
	return jobs.Finished(jobs.Done, ""), nil
}

type stepFunc func(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error)

func (f stepFunc) Step(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) { return f(ctx, c) }

// A cancel must not fall between "nobody holds it" and "somebody holds it"
// while the holder is releasing the job.
func TestACancelRacingAReleaseIsNeverLost(t *testing.T) {
	s, clk, _ := open(t)
	for i := 0; i < 150; i++ {
		j := create(t, s, newJob("T1", "U1", fmt.Sprint("k", i), `{}`))
		c, err := s.Claim(ctx, "w", time.Minute)
		if err != nil || c == nil {
			t.Fatalf("claim: %v %v", c, err)
		}
		released := make(chan error, 1)
		go func() { released <- c.Wait(ctx, clk.Now().Add(time.Hour), "flood_wait") }()
		got, _, err := s.RequestCancel(ctx, "T1", j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-released; err != nil && !errors.Is(err, jobs.ErrLostLease) {
			t.Fatal(err)
		}
		if !got.CancelRequested {
			t.Fatalf("round %d: the cancel left no trace: state %s", i, got.State)
		}
		if after, _, _ := s.Get(ctx, "T1", j.ID); after.State != jobs.Cancelled {
			t.Fatalf("round %d: the job is %s after a cancel and a release", i, after.State)
		}
	}
}

func TestAJobCancelledWhileHeldEndsWhenItsHolderLetsGo(t *testing.T) {
	for name, release := range map[string]func(*jobs.Claim, time.Time) error{
		"wait": func(c *jobs.Claim, at time.Time) error { return c.Wait(ctx, at, "flood_wait") },
		"fail": func(c *jobs.Claim, at time.Time) error { return c.Fail(ctx, at, "step_failed", 5) },
	} {
		t.Run(name, func(t *testing.T) {
			s, clk, _ := open(t)
			j := create(t, s, newJob("T1", "U1", "k", `{}`))
			c, _ := s.Claim(ctx, "w", time.Minute)
			if got, _, _ := s.RequestCancel(ctx, "T1", j.ID); got.State != jobs.Running || !got.CancelRequested {
				t.Fatalf("cancel of a held job: %+v", got)
			}
			if err := release(c, clk.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := s.Get(ctx, "T1", j.ID); got.State != jobs.Cancelled || got.Finished.IsZero() {
				t.Errorf("after the holder let go: state %s finished %v, want cancelled now", got.State, got.Finished)
			}
		})
	}
}

func runner(s *jobs.Store, h jobs.Handler) *jobs.Runner {
	return &jobs.Runner{Store: s, Handler: h, Owner: "w", Lease: time.Minute, Retry: time.Second, MaxFailures: 3}
}

// What went wrong inside a step may name files or hosts. The job says only
// that a step failed; the cause goes to the operator.
func TestAFailedStepDoesNotPutItsCauseInTheJob(t *testing.T) {
	s, _, _ := open(t)
	j := create(t, s, newJob("T1", "U1", "k", `{}`))
	r := runner(s, stepFunc(func(context.Context, *jobs.Claim) (jobs.Outcome, error) {
		return jobs.Outcome{}, errors.New("open /var/lib/service/secret.db: disk I/O error")
	}))
	var reported error
	r.OnError = func(_ jobs.Job, err error) { reported = err }
	if _, err := r.RunOne(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Get(ctx, "T1", j.ID)
	if got.State != jobs.Waiting || got.Reason != "step_failed" || got.Failures != 1 {
		t.Errorf("job after a failed step: state %s reason %q failures %d", got.State, got.Reason, got.Failures)
	}
	if reported == nil || !strings.Contains(reported.Error(), "disk I/O") {
		t.Errorf("the operator was told: %v", reported)
	}
}

func TestAStepThatHangsIsCutOffAndCountedAsAFailure(t *testing.T) {
	s, _, _ := open(t)
	j := create(t, s, newJob("T1", "U1", "k", `{}`))
	r := runner(s, stepFunc(func(ctx context.Context, _ *jobs.Claim) (jobs.Outcome, error) {
		<-ctx.Done()
		return jobs.Outcome{}, ctx.Err()
	}))
	r.StepTimeout = 20 * time.Millisecond
	done := make(chan error, 1)
	go func() { _, err := r.RunOne(ctx); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the runner is stuck behind a step that never returns")
	}
	if got, _, _ := s.Get(ctx, "T1", j.ID); got.State != jobs.Waiting || got.Reason != "step_timeout" || got.Failures != 1 {
		t.Errorf("job after a hung step: state %s reason %q failures %d", got.State, got.Reason, got.Failures)
	}
}

func TestAStepThatPanicsIsAFailureNotACrash(t *testing.T) {
	s, _, _ := open(t)
	j := create(t, s, newJob("T1", "U1", "k", `{}`))
	r := runner(s, stepFunc(func(context.Context, *jobs.Claim) (jobs.Outcome, error) { panic("index out of range") }))
	if _, err := r.RunOne(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(ctx, "T1", j.ID); got.State != jobs.Waiting || got.Reason != "step_failed" || got.Failures != 1 {
		t.Errorf("job after a panic: state %s reason %q failures %d", got.State, got.Reason, got.Failures)
	}
}

// A list is read newest first only as far as it needs to be, and without
// the stored results, which can be large: of them it has the status.
func TestAListStopsWhenItHasEnoughAndLeavesTheResults(t *testing.T) {
	s, clk, db := open(t)
	for i := range 5 {
		j := create(t, s, newJob("T1", "U1", fmt.Sprint("k", i), fmt.Sprintf(`{"n":%d}`, i)))
		clk.Add(time.Minute)
		if i == 4 {
			if _, err := db.Exec(`UPDATE job SET result = ? WHERE id = ?`, `{"status":"complete","findings":["`+strings.Repeat("x", 5000)+`"]}`, j.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	looked := 0
	got, err := s.List(ctx, "T1", 2, func(j jobs.Job) (bool, error) {
		looked++
		return j.Key != "k3", nil
	})
	if err != nil || len(got) != 2 || got[0].Key != "k4" || got[1].Key != "k2" {
		t.Fatalf("list: %+v %v, want k4 and k2", got, err)
	}
	if looked != 3 {
		t.Errorf("%d jobs were looked at, want 3", looked)
	}
	if string(got[0].Result) != `{"status":"complete"}` || len(got[1].Result) != 0 {
		t.Errorf("results in a list: %.80q and %q", got[0].Result, got[1].Result)
	}
	broken := errors.New("broken")
	if _, err := s.List(ctx, "T1", 2, func(jobs.Job) (bool, error) { return false, broken }); !errors.Is(err, broken) {
		t.Errorf("a failing check: %v", err)
	}
}

func TestAStoppedJobEndsWithWhatBelongsToIt(t *testing.T) {
	s, _, _ := open(t)
	waits, held := create(t, s, newJob("T", "A", "k1", "{}")), create(t, s, newJob("T", "B", "k2", "{}"))
	for {
		c, err := s.Claim(t.Context(), "w", time.Minute)
		if err != nil || c == nil {
			t.Fatalf("no claim: %v", err)
		}
		if c.Job.ID == held.ID {
			break
		}
		if err := c.Wait(t.Context(), time.Now().Add(1000*time.Hour), "later"); err != nil {
			t.Fatal(err)
		}
	}
	note := func(fail error) func(*sql.Tx) error {
		return func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE job SET delivery = 'settled' WHERE id = ?`, waits.ID)
			return errors.Join(err, fail)
		}
	}
	if done, err := s.Stop(t.Context(), waits.ID, jobs.Failed, "why", note(errors.New("full"))); done || err == nil {
		t.Errorf("with a fault: %v %v", done, err)
	}
	if j, _, _ := s.Get(t.Context(), "T", waits.ID); j.State != jobs.Waiting {
		t.Errorf("half of it was done: %s", j.State)
	}
	if done, err := s.Stop(t.Context(), waits.ID, jobs.Failed, "why", note(nil)); !done || err != nil {
		t.Errorf("%v %v", done, err)
	}
	if j, _, _ := s.Get(t.Context(), "T", waits.ID); j.State != jobs.Failed || j.Reason != "why" || j.Delivery != "settled" || j.Finished.IsZero() {
		t.Errorf("%+v", j)
	}
	// One that a worker holds is the worker's to end.
	if done, err := s.Stop(t.Context(), held.ID, jobs.Failed, "why", func(*sql.Tx) error { return nil }); done || err != nil {
		t.Errorf("a held job: %v %v", done, err)
	}
	if list, err := s.Unfinished(t.Context()); err != nil || len(list) != 1 || list[0].ID != held.ID {
		t.Errorf("unfinished: %v %v", list, err)
	}
}

// What a job read is not kept once it is over, however it ended.
func TestTheRecordsOfAJobGoWhenItEnds(t *testing.T) {
	db := testkit.DB(t)
	for _, state := range []string{jobs.Done, jobs.Cancelled, jobs.Failed, jobs.Waiting} {
		for _, q := range []string{
			`INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request, state, created_at, deadline_at, next_run_at) VALUES (?1, 'T', 'a', 'c', ?1, 'h', '{}', 'running', 1, 1, 1)`,
			`INSERT INTO job_record (job_id, peer, msg_id, date, text, author, public) VALUES (?1, '@x', 1, 1, 'text', '', 1)`,
			`UPDATE job SET state = ?1 WHERE id = ?1`} {
			if _, err := db.ExecContext(t.Context(), q, state); err != nil {
				t.Fatal(err)
			}
		}
		var n int
		_ = db.QueryRowContext(t.Context(), `SELECT count(*) FROM job_record WHERE job_id = ?`, state).Scan(&n)
		if want := map[bool]int{true: 1}[state == jobs.Waiting]; n != want {
			t.Errorf("%s: %d records, want %d", state, n, want)
		}
	}
}

func TestASlowAccountDoesNotDelayAnothersJob(t *testing.T) {
	s, _, _ := open(t)
	slow := create(t, s, newJob("T1", "U1", "k1", `{}`))
	fast := create(t, s, newJob("T2", "U2", "k1", `{}`))
	release := make(chan struct{})
	started := make(chan string, 2)
	r := &jobs.Runner{Store: s, Owner: "w", Lease: time.Minute, Poll: time.Hour, Retry: time.Second, MaxFailures: 3, Workers: 2,
		Handler: stepFunc(func(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) {
			started <- c.Job.ID
			if c.Job.ID == slow.ID {
				<-release
			}
			return jobs.Finished(jobs.Done, ""), nil
		})}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(run) }()
	defer func() { cancel(); <-done }()
	deadline := time.After(5 * time.Second)
	for finished := false; !finished; {
		select {
		case <-started:
		case <-deadline:
			t.Fatal("jobs did not start")
		}
		if j, _, _ := s.Get(ctx, "T2", fast.ID); j.State == jobs.Done {
			finished = true
		} else {
			time.Sleep(5 * time.Millisecond)
			if j, _, _ = s.Get(ctx, "T2", fast.ID); j.State == jobs.Done {
				finished = true
			}
		}
	}
	if j, _, _ := s.Get(ctx, "T1", slow.ID); j.State == jobs.Done {
		t.Fatal("the slow job was not slow")
	}
	close(release)
}

func TestWakingWakesEveryWorker(t *testing.T) {
	s, _, _ := open(t)
	var n atomic.Int32
	r := &jobs.Runner{Store: s, Owner: "w", Lease: time.Minute, Poll: time.Hour, Retry: time.Second, MaxFailures: 3, Workers: 3,
		Handler: stepFunc(func(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) {
			n.Add(1)
			return jobs.Finished(jobs.Done, ""), nil
		})}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(run) }()
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond) // all asleep
	for i := range 3 {
		create(t, s, newJob("T", fmt.Sprint("U", i), "k", `{}`))
	}
	r.Wake()
	for i := 0; i < 200 && n.Load() < 3; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n.Load() != 3 {
		t.Fatalf("%d jobs ran after one wake, want 3", n.Load())
	}
}

func TestAClaimIsNotHeldOnceItsLeaseRanOutOrAnotherTookOver(t *testing.T) {
	s, clk, _ := open(t)
	create(t, s, newJob("T1", "U1", "k1", `{}`))
	old, _ := s.Claim(ctx, "w1", time.Minute)
	if err := old.Held(ctx); err != nil {
		t.Fatalf("a fresh claim: %v", err)
	}
	clk.Add(2 * time.Minute)
	if err := old.Held(ctx); !errors.Is(err, jobs.ErrLostLease) {
		t.Fatalf("an expired lease: %v", err)
	}
	if fresh, _ := s.Claim(ctx, "w2", time.Minute); fresh == nil {
		t.Fatal("no takeover")
	}
	if err := old.Held(ctx); !errors.Is(err, jobs.ErrLostLease) {
		t.Fatalf("after a takeover: %v", err)
	}
}
