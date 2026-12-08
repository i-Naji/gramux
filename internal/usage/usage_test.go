package usage_test

import (
	"context"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/testkit"
	"github.com/i-Naji/gramux/internal/usage"
)

var (
	ctx     = context.Background()
	acct    = engine.Account{Tenant: "T1", User: "U1"}
	windows = usage.Windows{Plain: time.Minute, Open: 5 * time.Minute, Closed: 20 * time.Second}
)

type rig struct {
	*testing.T
	clk  *testkit.Clock
	book *usage.Book
}

func newRig(t *testing.T) *rig {
	clk := testkit.NewClock()
	return &rig{t, clk, usage.NewBook(clk.Now)}
}

// left checks how long the account's connection is still worth keeping.
func (r *rig) left(when string, want time.Duration) {
	r.Helper()
	if got := r.book.Until(acct, windows).Sub(r.clk.Now()); got != want && !(got < 0 && want == 0) {
		r.Errorf("%s: kept for %s, want %s", when, got, want)
	}
}

func TestAnAccountNobodyUsedIsNotKept(t *testing.T) {
	r := newRig(t)
	r.left("never used", 0)
}

// A connection is never cut while a call is running, however long it takes.
func TestARunningCallKeepsTheConnection(t *testing.T) {
	r := newRig(t)
	call, end := usage.Begin(ctx, nil)
	r.book.Use(call, acct)
	r.book.Use(call, acct) // a call uses its account many times
	r.clk.Add(3 * time.Hour)
	if r.book.Until(acct, windows).Before(r.clk.Now().Add(time.Second)) {
		t.Error("a long call would lose its connection")
	}
	end()
	end() // ending twice counts once
	r.left("a plain call that ended", time.Minute)
	other, done := usage.Begin(ctx, nil)
	defer done()
	r.book.Use(other, acct)
	r.clk.Add(time.Hour)
	if !r.book.Until(acct, windows).After(r.clk.Now()) {
		t.Error("a second call is not counted")
	}
}

// Work that is no call of anyone's, a job's step, counts as a plain use.
func TestWorkOutsideACallCounts(t *testing.T) {
	r := newRig(t)
	r.book.Use(ctx, acct)
	r.left("after a step", time.Minute)
}

func TestAnAgentsSessionKeepsTheConnectionUntilItCloses(t *testing.T) {
	r := newRig(t)
	s := usage.NewSession(r.clk.Now)
	use := func(s *usage.Session) {
		call, end := usage.Begin(ctx, s)
		r.book.Use(call, acct)
		end()
	}
	use(s)
	r.left("an open session", 5*time.Minute)
	r.clk.Add(2 * time.Minute)
	use(s)
	r.left("called again", 5*time.Minute)
	r.clk.Add(time.Minute)
	s.Close()
	r.left("closed", 20*time.Second)
	r.clk.Add(15 * time.Second)
	s.Close() // closing twice does not prolong it
	r.left("closed a while ago", 5*time.Second)

	// Another agent is still at work: the first one's end changes nothing.
	one, two := usage.NewSession(r.clk.Now), usage.NewSession(r.clk.Now)
	use(one)
	use(two)
	one.Close()
	r.left("one of two closed", 5*time.Minute)
	// An agent that was silent for long does not gain time by closing.
	r.clk.Add(4*time.Minute + 55*time.Second)
	two.Close()
	r.left("closed at the end of its window", 5*time.Second)
}
