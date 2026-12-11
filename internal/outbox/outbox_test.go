package outbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
	t2  = engine.Account{Tenant: "T2", User: "U2"}
)

// sink is an independent record of what the "server" really applied.
type sink struct {
	applied  map[int64]int // identifier -> message ID
	calls    int
	loseAck  bool  // apply, then lose the reply
	drop     bool  // lose the request before it is applied
	rejectAs error // answer with this error without applying
}

func (s *sink) Send(_ context.Context, _ engine.Account, id int64, _ string) (int, error) {
	s.calls++
	switch {
	case s.drop:
		s.drop = false
		return 0, errors.New("connection reset")
	case s.rejectAs != nil:
		err := s.rejectAs
		s.rejectAs = nil
		return 0, err
	}
	if _, used := s.applied[id]; used {
		return 0, engine.ErrDuplicateSend
	}
	s.applied[id] = 500 + len(s.applied)
	if s.loseAck {
		s.loseAck = false
		return 0, errors.New("connection reset")
	}
	return s.applied[id], nil
}

type clock = testkit.Clock

func open(t *testing.T) (*Outbox, string, *clock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "o.db")
	c := testkit.NewClock()
	return reopen(t, path, c), path, c
}

func reopen(t *testing.T, path string, c *clock) *Outbox {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, c.Now, 10*time.Minute)
}

func deliver(t *testing.T, o *Outbox, s Sender, a engine.Account, key string) Outcome {
	t.Helper()
	out, err := o.Deliver(ctx, s, a, key, "result text")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestADeliveredPartIsNeverSentAgain(t *testing.T) {
	o, _, _ := open(t)
	s := &sink{applied: map[int64]int{}}
	first := deliver(t, o, s, t1, "job-1/part-1")
	second := deliver(t, o, s, t1, "job-1/part-1")
	if first.State != Sent || first.MsgID == 0 || second != first {
		t.Fatalf("first %+v second %+v", first, second)
	}
	if s.calls != 1 || len(s.applied) != 1 {
		t.Fatalf("calls=%d applied=%d", s.calls, len(s.applied))
	}
}

func TestALostAcknowledgementIsRetriedWithTheSameIdentifierAfterRestart(t *testing.T) {
	o, path, c := open(t)
	s := &sink{applied: map[int64]int{}, loseAck: true}
	if out := deliver(t, o, s, t1, "job-1/part-1"); out.State != Uncertain {
		t.Fatalf("lost reply reported as %+v", out)
	}
	out := deliver(t, reopen(t, path, c), s, t1, "job-1/part-1")
	// The server refusing the identifier is the evidence. No receipt came
	// with it, and the outcome says so.
	if out.State != AppliedNoReceipt || out.MsgID != 0 {
		t.Fatalf("after retry: %+v", out)
	}
	if len(s.applied) != 1 {
		t.Fatalf("sink holds %d messages, want 1", len(s.applied))
	}
	deliver(t, o, s, t1, "job-1/part-1")
	if s.calls != 2 {
		t.Fatalf("a settled part was sent again: %d calls", s.calls)
	}
}

func TestAStoredIdentifierAloneIsNotProofOfDelivery(t *testing.T) {
	o, path, c := open(t)
	s := &sink{applied: map[int64]int{}, drop: true}
	if out := deliver(t, o, s, t1, "job-1/part-1"); out.State != Uncertain {
		t.Fatalf("dropped request reported as %+v", out)
	}
	if len(s.applied) != 0 {
		t.Fatal("precondition: the request should not have been applied")
	}
	// The identifier is on disk and nothing was delivered. Only asking the
	// server again settles it.
	out := deliver(t, reopen(t, path, c), s, t1, "job-1/part-1")
	if out.State != Sent || len(s.applied) != 1 {
		t.Fatalf("after retry: %+v, sink %d", out, len(s.applied))
	}
}

func TestAnExplicitRejectionIsRetryableAndSendsOnce(t *testing.T) {
	o, _, _ := open(t)
	s := &sink{applied: map[int64]int{}, rejectAs: engine.FloodWait{Wait: 45 * time.Second}}
	if out := deliver(t, o, s, t1, "k"); out.State != Retryable || out.Wait != 45*time.Second {
		t.Fatalf("rejection reported as %+v", out)
	}
	if out := deliver(t, o, s, t1, "k"); out.State != Sent || len(s.applied) != 1 {
		t.Fatalf("after retry: %+v, sink %d", out, len(s.applied))
	}
}

func TestAnInDoubtSendOlderThanTheRetryWindowIsNotResent(t *testing.T) {
	o, _, c := open(t)
	s := &sink{applied: map[int64]int{}, loseAck: true}
	deliver(t, o, s, t1, "k")
	// How long the server remembers an identifier is not documented, so a
	// late retry could post a second copy.
	c.Add(11 * time.Minute)
	out := deliver(t, o, s, t1, "k")
	if out.State != Uncertain || out.Reason != "retry_window_passed" || s.calls != 1 {
		t.Fatalf("late retry: %+v calls=%d", out, s.calls)
	}
}

func TestTheSameKeyInAnotherAccountIsAnotherDelivery(t *testing.T) {
	o, _, _ := open(t)
	s := &sink{applied: map[int64]int{}}
	a, b := deliver(t, o, s, t1, "k"), deliver(t, o, s, t2, "k")
	if a.MsgID == b.MsgID || len(s.applied) != 2 {
		t.Fatalf("%+v %+v sink %d", a, b, len(s.applied))
	}
}

// racing lets a second delivery of the same part finish while the first one
// is still in flight.
type racing struct {
	*sink
	o    *Outbox
	once bool
}

func (r *racing) Send(ctx context.Context, a engine.Account, id int64, text string) (int, error) {
	if !r.once {
		r.once = true
		if _, err := r.o.Deliver(ctx, r, a, "k", text); err != nil {
			return 0, err
		}
	}
	return r.sink.Send(ctx, a, id, text)
}

func TestALateDuplicateAnswerDoesNotEraseAReceipt(t *testing.T) {
	o, _, _ := open(t)
	s := &racing{sink: &sink{applied: map[int64]int{}}, o: o}
	if _, err := o.Deliver(ctx, s, t1, "k", "result text"); err != nil {
		t.Fatal(err)
	}
	out := deliver(t, o, s, t1, "k")
	if out.State != Sent || out.MsgID == 0 || len(s.applied) != 1 {
		t.Fatalf("stored outcome %+v, sink %d: the receipt was overwritten", out, len(s.applied))
	}
}

// A part enqueued inside the caller's transaction exists only if that
// transaction commits, and is then sent under the identifier stored with it.
func TestAPartEnqueuedInATransactionIsSentOnce(t *testing.T) {
	o, _, _ := open(t)
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Enqueue(ctx, tx, t1, "job/1/1", "rolled back"); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if _, found, err := o.State(ctx, t1, "job/1/1"); err != nil || found {
		t.Fatalf("a rolled-back part exists: %v %v", found, err)
	}
	tx, _ = o.db.BeginTx(ctx, nil)
	if err := o.Enqueue(ctx, tx, t1, "job/1/1", "result"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if out, found, _ := o.State(ctx, t1, "job/1/1"); !found || out.State != Reserved {
		t.Fatalf("after enqueue: %+v %v", out, found)
	}
	s := &sink{applied: map[int64]int{}}
	out, err := o.Deliver(ctx, s, t1, "job/1/1", "ignored: the stored text is sent")
	if err != nil || out.State != Sent {
		t.Fatalf("deliver: %+v %v", out, err)
	}
	if out, _, _ := o.State(ctx, t1, "job/1/1"); out.State != Sent || out.MsgID == 0 {
		t.Fatalf("stored: %+v", out)
	}
	if _, found, _ := o.State(ctx, t2, "job/1/1"); found {
		t.Fatal("another account sees the part")
	}
}

func TestASendForADisconnectedAccountWasNotApplied(t *testing.T) {
	o, _, _ := open(t)
	s := &sink{applied: map[int64]int{}, rejectAs: engine.ErrNotAuthorized}
	out, err := o.Deliver(ctx, s, t1, "k", "result")
	if err != nil || out.State != Retryable {
		t.Fatalf("out = %+v %v, want retryable", out, err)
	}
}
