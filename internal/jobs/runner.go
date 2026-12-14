package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/recovery"
)

// Outcome is what a handler wants done with the job after one step.
type Outcome struct {
	kind   int
	until  time.Time
	state  string
	reason string
}

const (
	again = iota
	wait
	finish
)

// Again asks for the next step at once.
func Again() Outcome { return Outcome{kind: again} }

// WaitUntil releases the job until t.
func WaitUntil(t time.Time, reason string) Outcome {
	return Outcome{kind: wait, until: t, reason: reason}
}

// Finished ends the job in a final state.
func Finished(state, reason string) Outcome {
	return Outcome{kind: finish, state: state, reason: reason}
}

// Handler does one durable step of a held job. A step makes at most a few
// calls outside the database and commits what it learned through Claim.Tx,
// so a worker that dies between steps loses nothing, and one that dies
// inside a step repeats only that step.
type Handler interface {
	Step(ctx context.Context, c *Claim) (Outcome, error)
}

// Runner claims jobs and drives them through a handler.
type Runner struct {
	Store   *Store
	Handler Handler
	Owner   string
	Lease   time.Duration
	// Poll is how long Run sleeps when nothing is runnable.
	Poll time.Duration
	// Retry is the pause after a step fails; it doubles with each failure
	// in a row. After MaxFailures in a row the job ends as Failed.
	Retry       time.Duration
	MaxFailures int
	// StepTimeout bounds one step, so a call that never returns cannot
	// hold every job behind it. Zero means no bound.
	StepTimeout time.Duration
	// OnError receives the cause of a failed step. The job itself records
	// only that a step failed: the cause may name internals.
	OnError func(job Job, err error)

	// Workers is how many jobs Run drives at once; zero is one. The claim
	// keeps an account to one job whatever the number.
	Workers int

	mu   sync.Mutex
	wake chan struct{} // closed at the next Wake
}

// signal is the channel that the next Wake closes.
func (r *Runner) signal() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake == nil {
		r.wake = make(chan struct{})
	}
	return r.wake
}

// Wake makes every sleeping worker of Run look for work now.
func (r *Runner) Wake() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake != nil {
		close(r.wake)
		r.wake = nil
	}
}

// Run works until ctx ends: with Workers goroutines, the first error of one
// stops them all.
func (r *Runner) Run(ctx context.Context) error {
	if r.Workers <= 1 {
		return r.work(ctx)
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	errs := make(chan error, r.Workers)
	for range r.Workers {
		go func() {
			// A panic here is on a goroutine of its own: it is an error of the
			// run, as it is when there is one worker.
			err := recovery.Do(nil, "research worker", func() error { return r.work(ctx) })
			stop()
			errs <- err
		}()
	}
	var first error
	for range r.Workers {
		if err := <-errs; first == nil {
			first = err
		}
	}
	return first
}

// work is one worker's loop.
func (r *Runner) work(ctx context.Context) error {
	for {
		wake := r.signal() // before looking, so a Wake in between is not lost
		worked, err := r.RunOne(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if worked {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-time.After(r.Poll):
		}
	}
}

// RunOne claims one job and steps it until it waits or ends. It reports
// whether a job was claimed.
func (r *Runner) RunOne(ctx context.Context) (bool, error) {
	c, err := r.Store.Claim(ctx, r.Owner, r.Lease)
	if err != nil || c == nil {
		return false, err
	}
	// What a step came to is kept also when ctx ends meanwhile.
	keep := context.WithoutCancel(ctx)
	for {
		if ctx.Err() != nil {
			// Shutting down: hand the job back so it need not wait for the
			// lease to expire.
			return true, lost(c.Wait(keep, r.Store.now(), "worker_stopped"))
		}
		asked, err := c.CancelRequested(keep)
		if err != nil {
			return true, err
		}
		if asked {
			return true, lost(c.Finish(keep, Cancelled, "cancelled"))
		}
		out, timedOut, err := r.step(ctx, c)
		switch {
		case errors.Is(err, ErrLostLease):
			return true, nil
		case err != nil && ctx.Err() != nil:
			continue // the job is handed back
		case err != nil:
			if r.OnError != nil {
				r.OnError(c.Job, err)
			}
			reason := "step_failed"
			if timedOut {
				reason = "step_timeout"
			}
			pause := r.Retry << min(c.Job.Failures, 10)
			if ferr := c.Fail(keep, r.Store.now().Add(pause), reason, r.MaxFailures); ferr != nil {
				return true, lost(ferr)
			}
			return true, nil
		}
		if c.Job.Failures > 0 {
			// A step that worked ends the run of failures.
			if err := c.Tx(keep, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(keep, `UPDATE job SET failures = 0 WHERE id = ?`, c.Job.ID)
				return err
			}); err != nil {
				return true, lost(err)
			}
		}
		switch out.kind {
		case wait:
			return true, lost(c.Wait(keep, out.until, out.reason))
		case finish:
			return true, lost(c.Finish(keep, out.state, out.reason))
		}
		if err := c.Reload(keep); err != nil {
			return true, lost(err)
		}
	}
}

// step runs one step under the step timeout. A panic in a step is a failed
// step: it must not take the worker down with every other job.
func (r *Runner) step(ctx context.Context, c *Claim) (out Outcome, timedOut bool, err error) {
	stepCtx := ctx
	if r.StepTimeout > 0 {
		var cancel context.CancelFunc
		stepCtx, cancel = context.WithTimeout(ctx, r.StepTimeout)
		defer cancel()
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("step panicked: %v\n%s", p, debug.Stack())
		}
		timedOut = err != nil && ctx.Err() == nil && stepCtx.Err() != nil
	}()
	out, err = r.Handler.Step(stepCtx, c)
	return out, false, err
}

// lost drops the one error that only says another worker now holds the job.
func lost(err error) error {
	if errors.Is(err, ErrLostLease) {
		return nil
	}
	return err
}
