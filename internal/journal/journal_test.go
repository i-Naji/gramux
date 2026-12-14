package journal_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/maintain"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

var ctx = context.Background()

type clock = testkit.Clock

func newStore(t *testing.T) (*journal.Store, *clock) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := testkit.NewClock()
	return journal.NewStore(db, c.Now), c
}

func press(key string) journal.New {
	return journal.New{Tenant: "T1", Account: "U1", Caller: "owner", Key: key, Kind: "press", Bot: "@shop_bot", Request: []byte(`{"msg":1}`)}
}

// begin takes an action and gives its key back at once.
func begin(t *testing.T, s *journal.Store, n journal.New) (*journal.Held, bool) {
	t.Helper()
	h, err := s.Begin(ctx, n)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	h.Release()
	return h, h.Again
}

func TestAKeyHasOneCallerAtATime(t *testing.T) {
	s, _ := newStore(t)
	first, err := s.Begin(ctx, press("buy"))
	if err != nil || first.Again || first.State != journal.Reserved || !first.Attempted.IsZero() {
		t.Fatalf("a new action: %+v %v", first, err)
	}
	// One gives up, and takes nothing with it.
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if h, err := s.Begin(short, press("buy")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("while another has the key: %+v %v", h, err)
	}
	// Other keys, and calls without one, do not wait.
	begin(t, s, press("sell"))
	begin(t, s, press(""))
	got := make(chan *journal.Held)
	go func() {
		h, err := s.Begin(ctx, press("buy"))
		if err != nil {
			t.Error(err)
		}
		got <- h
	}()
	if err := first.Attempt(ctx, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
		t.Fatal("two have the key")
	case <-time.After(20 * time.Millisecond):
	}
	first.Release()
	first.Release()
	second := <-got
	defer second.Release()
	if !second.Again || second.ID != first.ID || second.Attempted.IsZero() {
		t.Errorf("the next one sees %+v", second)
	}
}

func TestAnOutcomeIsRecordedOnce(t *testing.T) {
	s, _ := newStore(t)
	a, _ := begin(t, s, press("buy"))
	slow, _ := begin(t, s, press("buy"))
	if err := a.Finish(ctx, journal.Done, []byte(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	// A slower holder of the same action ends later, with less to say.
	if err := slow.Finish(ctx, journal.Refused, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Finish(ctx, journal.Done, []byte(`{"n":2}`)); err != nil {
		t.Fatal(err)
	}
	got, again := begin(t, s, press("buy"))
	if !again || got.State != journal.Done || string(got.Result) != `{"n":1}` {
		t.Errorf("after three outcomes: %+v again=%v, want the first", got, again)
	}
}

func TestARefusedActionCanOnlyRetryTheSameRequest(t *testing.T) {
	s, _ := newStore(t)
	a, _ := begin(t, s, press("buy"))
	if over, err := a.Refuse(ctx, 0); !over || err != nil {
		t.Fatal(err)
	}
	// A changed request needs its own key.
	other := press("buy")
	other.Request = []byte(`{"msg":2}`)
	if _, err := s.Begin(ctx, other); !errors.Is(err, jobs.ErrKeyReused) {
		t.Fatal(err)
	}
	b, again := begin(t, s, press("buy"))
	if again || b.State != journal.Reserved || !b.Attempted.IsZero() {
		t.Fatalf("a retry after a refusal: %+v again=%v, want a fresh action", b, again)
	}
	if b.RandomID == a.RandomID {
		t.Error("the retry goes out under the refused attempt's identifier")
	}
	// From here the key names the retry.
	if _, err := s.Begin(ctx, other); !errors.Is(err, jobs.ErrKeyReused) {
		t.Errorf("the first request again: %v, want key reused", err)
	}
}

func TestAKeyBelongsToItsCallerAndAccount(t *testing.T) {
	s, _ := newStore(t)
	a, _ := begin(t, s, press("k"))
	for name, n := range map[string]journal.New{
		"another caller":  {Tenant: "T1", Account: "U1", Caller: "agent", Key: "k", Kind: "send", Bot: "@x", Request: []byte(`1`)},
		"another account": {Tenant: "T1", Account: "U2", Caller: "owner", Key: "k", Kind: "send", Bot: "@x", Request: []byte(`1`)},
		"another tenant":  {Tenant: "T2", Account: "U1", Caller: "owner", Key: "k", Kind: "send", Bot: "@x", Request: []byte(`1`)},
	} {
		if b, again := begin(t, s, n); again || b.ID == a.ID {
			t.Errorf("%s with the same key: %+v again=%v, want its own action", name, b, again)
		}
	}
}

func TestOldActionsAreForgotten(t *testing.T) {
	db, c := testkit.DB(t), testkit.NewClock()
	s := journal.NewStore(db, c.Now)
	old, _ := begin(t, s, press("old"))
	c.Add(29 * 24 * time.Hour)
	recent, _ := begin(t, s, press("recent"))
	c.Add(2 * 24 * time.Hour)
	if err := maintain.Round(ctx, db, maintain.Retention{Actions: 30 * 24 * time.Hour}, c.Now(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if a, again := begin(t, s, press("old")); again || a.ID == old.ID {
		t.Errorf("an action from 31 days ago is still held: %+v", a)
	}
	if a, again := begin(t, s, press("recent")); !again || a.ID != recent.ID {
		t.Errorf("an action from 2 days ago was forgotten: %+v again=%v", a, again)
	}
}

// Two callers may pick the same key for different requests. Each gets its
// own action back, whichever came first.
func TestARepeatedKeyReturnsItsOwnCallersAction(t *testing.T) {
	s, _ := newStore(t)
	mine, theirs := press("go"), press("go")
	theirs.Caller, theirs.Request = "agent", []byte(`{"msg":2}`)
	b, _ := begin(t, s, theirs)
	a, _ := begin(t, s, mine)
	for _, c := range []struct {
		n    journal.New
		want string
	}{{mine, a.ID}, {theirs, b.ID}} {
		if got, again := begin(t, s, c.n); !again || got.ID != c.want {
			t.Errorf("%s repeating its key: %+v again=%v, want action %s", c.n.Caller, got, again, c.want)
		}
	}
}

func TestTheJournalKeepsReceiptAndCompletionTime(t *testing.T) {
	s, c := newStore(t)
	n := press("buy")
	n.Request = []byte(`{"Msg":7,"Row":0,"Col":1,"Expect":"1 month"}`)
	a, _ := begin(t, s, n)
	c.Add(17 * time.Second)
	if err := a.Finish(ctx, journal.Done, []byte(`{"state":"done"}`)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recent(ctx, "T1", "U1", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("recent: %+v %v", got, err)
	}
	e := got[0]
	if e.ID != a.ID || e.Caller != "owner" || e.Key != "buy" || e.Kind != "press" || e.Bot != "@shop_bot" || e.State != journal.Done {
		t.Errorf("entry: %+v", e)
	}
	if e.Finished.Sub(e.Created) != 17*time.Second {
		t.Errorf("created %v finished %v, want 17 s apart", e.Created, e.Finished)
	}
	// Another account's actions are not listed.
	if other, err := s.Recent(ctx, "T1", "U2", 10); err != nil || len(other) != 0 {
		t.Errorf("another account sees %+v %v", other, err)
	}
}

func TestAnOpenActionHasNoEndTime(t *testing.T) {
	s, _ := newStore(t)
	begin(t, s, press(""))
	begin(t, s, press(""))
	got, err := s.Recent(ctx, "T1", "U1", 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("two actions without a key: %+v %v", got, err)
	}
	for _, e := range got {
		if !e.Finished.IsZero() || e.Key != "" || e.State != journal.Reserved {
			t.Errorf("open action: %+v", e)
		}
	}
}

func text(key string) journal.New {
	n := press(key)
	n.Kind = "message"
	return n
}

func plan(t *testing.T, h *journal.Held, bodies ...string) []journal.Part {
	t.Helper()
	var parts []journal.Part
	for _, b := range bodies {
		parts = append(parts, journal.Part{Body: []byte(b)})
	}
	got, err := h.Plan(ctx, parts)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func states(parts []journal.Part) (out []string) {
	for _, p := range parts {
		out = append(out, p.State)
	}
	return out
}

// What was planned first is what is sent, whatever a later call would plan.
func TestThePartsOfAnActionStayAsTheyWerePlanned(t *testing.T) {
	s, c := newStore(t)
	h, _ := begin(t, s, text("k"))
	plan(t, h, "one", "two", "three")
	if err := errors.Join(h.Attempt(ctx, 0), h.PartDone(ctx, 0, 7), h.Attempt(ctx, 1)); err != nil {
		t.Fatal(err)
	}
	c.Add(time.Hour)
	h, again := begin(t, s, text("k"))
	parts := plan(t, h, "all in one")
	if !again || len(parts) != 3 || string(parts[2].Body) != "three" || parts[0].MessageID != 7 ||
		!slices.Equal(states(parts), []string{journal.Sent, journal.Attempted, journal.Planned}) {
		t.Fatalf("%+v", parts)
	}
	// The first request for a part counts, not the last.
	if err := h.Attempt(ctx, 1); err != nil {
		t.Fatal(err)
	}
	h, _ = begin(t, s, text("k"))
	if p := plan(t, h)[1]; c.Now().Sub(p.Attempted) != time.Hour {
		t.Errorf("attempted at %v, now %v", p.Attempted, c.Now())
	}
	if err := errors.Join(h.Attempt(ctx, 1), h.PartDone(ctx, 1, 0), h.Attempt(ctx, 2), h.PartDone(ctx, 2, 9), h.Finish(ctx, journal.Done, nil)); err != nil {
		t.Fatal(err)
	}
	_, parts, err := s.Look(ctx, h.ID)
	if err != nil || !slices.Equal(states(parts), []string{journal.Sent, journal.NoReceipt, journal.Sent}) {
		t.Errorf("at the end: %+v %v", parts, err)
	}
	for _, p := range parts {
		if len(p.Body) != 0 {
			t.Errorf("%q is kept", p.Body)
		}
	}
}

// A refusal means that nothing happened only if nothing else was asked.
func TestARefusalEndsAnActionOnlyIfNothingWasAskedBefore(t *testing.T) {
	for name, c := range map[string]struct {
		before func(h *journal.Held) error
		idx    int
		over   bool
		state  string // of the part afterwards
	}{
		"nothing before":     {func(h *journal.Held) error { return h.Attempt(ctx, 0) }, 0, true, ""},
		"not even a request": {func(*journal.Held) error { return nil }, 0, true, ""},
		"a part that arrived": {func(h *journal.Held) error {
			return errors.Join(h.Attempt(ctx, 0), h.PartDone(ctx, 0, 1), h.Attempt(ctx, 1))
		}, 1, false, journal.Planned},
		"a request with no answer":   {func(h *journal.Held) error { return errors.Join(h.Attempt(ctx, 0), h.Attempt(ctx, 0)) }, 0, false, journal.Attempted},
		"one known to be in doubt":   {func(h *journal.Held) error { err := h.Attempt(ctx, 0); h.Unanswered(0); return err }, 0, false, journal.Attempted},
		"nothing asked for the next": {func(h *journal.Held) error { return errors.Join(h.Attempt(ctx, 0), h.PartDone(ctx, 0, 1)) }, 1, false, journal.Planned},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			h, _ := begin(t, s, text("k"))
			plan(t, h, "one", "two")
			if err := c.before(h); err != nil {
				t.Fatal(err)
			}
			over, err := h.Refuse(ctx, c.idx)
			if err != nil || over != c.over {
				t.Fatalf("over %v %v", over, err)
			}
			next, again := begin(t, s, text("k"))
			if again == c.over || (next.RandomID == h.RandomID) == c.over {
				t.Errorf("the key again: %+v again=%v", next, again)
			}
			if parts := plan(t, next, "x"); !c.over && parts[c.idx].State != c.state {
				t.Errorf("the part is %s", parts[c.idx].State)
			} else if c.over && string(parts[0].Body) != "x" {
				t.Errorf("the plan of a refused action is still there: %+v", parts)
			}
		})
	}
}

// Nothing that may have happened is forgotten: its key would be new again.
func TestWhatIsNotOverIsKept(t *testing.T) {
	db, c := testkit.DB(t), testkit.NewClock()
	s := journal.NewStore(db, c.Now)
	open, partly, doubt, done, idle := press("open"), text("partly"), press("doubt"), press("done"), press("idle")
	h, _ := begin(t, s, open)
	err := h.Attempt(ctx, 0)
	h, _ = begin(t, s, partly)
	plan(t, h, "one", "two")
	err = errors.Join(err, h.Attempt(ctx, 0), h.PartDone(ctx, 0, 1))
	h, _ = begin(t, s, doubt)
	err = errors.Join(err, h.Attempt(ctx, 0), h.Finish(ctx, journal.Uncertain, nil))
	h, _ = begin(t, s, done)
	plan(t, h, "one")
	err = errors.Join(err, h.Attempt(ctx, 0), h.Finish(ctx, journal.Done, nil))
	begin(t, s, idle)
	if err != nil {
		t.Fatal(err)
	}
	c.Add(400 * 24 * time.Hour)
	if err := maintain.Round(ctx, db, maintain.Retention{Actions: 30 * 24 * time.Hour}, c.Now(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	for n, kept := range map[*journal.New]bool{&open: true, &partly: true, &doubt: true, &done: false, &idle: false} {
		if _, again := begin(t, s, *n); again != kept {
			t.Errorf("%s is kept: %v, want %v", n.Key, again, kept)
		}
	}
}

// A database that cannot be written to lets nothing happen unrecorded.
func TestNothingIsAskedThatIsNotOnRecord(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := journal.NewStore(db, testkit.NewClock().Now)
	h, _ := begin(t, s, text("k"))
	plan(t, h, "one")
	if _, err := db.Exec(`CREATE TRIGGER broken BEFORE UPDATE ON action_part BEGIN SELECT RAISE(FAIL, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := h.Attempt(ctx, 0); err == nil {
		t.Error("an attempt that is not on record")
	}
	if a, _, err := s.Look(ctx, h.ID); err != nil || !a.Attempted.IsZero() {
		t.Errorf("half of it is: %+v %v", a, err)
	}
}
