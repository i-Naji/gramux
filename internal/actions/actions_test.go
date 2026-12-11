package actions_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

var ctx = context.Background()

type clock = testkit.Clock

func newStore(t *testing.T) (*actions.Store, *clock) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := testkit.NewClock()
	return actions.NewStore(db, c.Now), c
}

func press(key string) actions.New {
	return actions.New{Tenant: "T1", Account: "U1", Caller: "owner", Key: key, Kind: "press", Bot: "@shop_bot", Request: []byte(`{"msg":1}`)}
}

func begin(t *testing.T, s *actions.Store, n actions.New) (actions.Action, bool) {
	t.Helper()
	a, again, err := s.Begin(ctx, n)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	return a, again
}

func TestAnActionIsClaimedOnce(t *testing.T) {
	s, _ := newStore(t)
	a, again := begin(t, s, press("buy"))
	if again || a.State != actions.Reserved {
		t.Fatalf("a new action: %+v again=%v", a, again)
	}
	first, err := s.Claim(ctx, a.ID)
	second, err2 := s.Claim(ctx, a.ID)
	if err != nil || err2 != nil || !first || second {
		t.Fatalf("two claims: %v %v (%v %v), want the first only", first, second, err, err2)
	}
	same, again := begin(t, s, press("buy"))
	if !again || same.ID != a.ID || !same.Attempted {
		t.Errorf("the same key again: %+v again=%v, want the claimed action", same, again)
	}
}

func TestAnOutcomeIsRecordedOnce(t *testing.T) {
	s, _ := newStore(t)
	a, _ := begin(t, s, press("buy"))
	if err := s.Finish(ctx, a.ID, actions.Done, []byte(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	// A slower call for the same action ends later, with less to say.
	if err := s.Finish(ctx, a.ID, actions.Refused, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, a.ID, actions.Done, []byte(`{"n":2}`)); err != nil {
		t.Fatal(err)
	}
	got, again := begin(t, s, press("buy"))
	if !again || got.State != actions.Done || string(got.Result) != `{"n":1}` {
		t.Errorf("after three outcomes: %+v again=%v, want the first", got, again)
	}
}

func TestARefusedActionCanOnlyRetryTheSameRequest(t *testing.T) {
	s, _ := newStore(t)
	a, _ := begin(t, s, press("buy"))
	if err := s.Finish(ctx, a.ID, actions.Refused, nil); err != nil {
		t.Fatal(err)
	}
	// A changed request needs its own key.
	other := press("buy")
	other.Request = []byte(`{"msg":2}`)
	if _, _, err := s.Begin(ctx, other); !errors.Is(err, jobs.ErrKeyReused) {
		t.Fatal(err)
	}
	b, again := begin(t, s, press("buy"))
	if again || b.State != actions.Reserved || b.Attempted {
		t.Fatalf("a retry after a refusal: %+v again=%v, want a fresh action", b, again)
	}
	if b.RandomID == a.RandomID {
		t.Error("the retry goes out under the refused attempt's identifier")
	}
	// From here the key names the retry.
	if _, _, err := s.Begin(ctx, other); !errors.Is(err, jobs.ErrKeyReused) {
		t.Errorf("the first request again: %v, want key reused", err)
	}
}

func TestAKeyBelongsToItsCallerAndAccount(t *testing.T) {
	s, _ := newStore(t)
	a, _ := begin(t, s, press("k"))
	for name, n := range map[string]actions.New{
		"another caller":  {Tenant: "T1", Account: "U1", Caller: "agent", Key: "k", Kind: "send", Bot: "@x", Request: []byte(`1`)},
		"another account": {Tenant: "T1", Account: "U2", Caller: "owner", Key: "k", Kind: "send", Bot: "@x", Request: []byte(`1`)},
		"another tenant":  {Tenant: "T2", Account: "U1", Caller: "owner", Key: "k", Kind: "send", Bot: "@x", Request: []byte(`1`)},
	} {
		b, again, err := s.Begin(ctx, n)
		if err != nil || again || b.ID == a.ID {
			t.Errorf("%s with the same key: %+v again=%v err=%v, want its own action", name, b, again, err)
		}
	}
}

func TestOldActionsAreForgotten(t *testing.T) {
	s, c := newStore(t)
	old, _ := begin(t, s, press("old"))
	c.Add(29 * 24 * time.Hour)
	recent, _ := begin(t, s, press("recent"))
	c.Add(2 * 24 * time.Hour)
	begin(t, s, press("now"))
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
		n    actions.New
		want string
	}{{mine, a.ID}, {theirs, b.ID}} {
		got, again, err := s.Begin(ctx, c.n)
		if err != nil || !again || got.ID != c.want {
			t.Errorf("%s repeating its key: %+v again=%v %v, want action %s", c.n.Caller, got, again, err, c.want)
		}
	}
}

func TestTheJournalKeepsReceiptAndCompletionTime(t *testing.T) {
	s, c := newStore(t)
	n := press("buy")
	n.Request = []byte(`{"Msg":7,"Row":0,"Col":1,"Expect":"1 month"}`)
	a, _ := begin(t, s, n)
	c.Add(17 * time.Second)
	if err := s.Finish(ctx, a.ID, actions.Done, []byte(`{"state":"done"}`)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recent(ctx, "T1", "U1", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("recent: %+v %v", got, err)
	}
	e := got[0]
	if e.ID != a.ID || e.Caller != "owner" || e.Key != "buy" || e.Kind != "press" || e.Bot != "@shop_bot" || e.State != actions.Done {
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
		if !e.Finished.IsZero() || e.Key != "" || e.State != actions.Reserved {
			t.Errorf("open action: %+v", e)
		}
	}
}
