package approval_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/testkit"
)

var ctx = context.Background()

func request(clk *testkit.Clock, hash string) approval.Request {
	return approval.Request{Tenant: "T", Account: "U", Caller: "a", Action: "send", Chat: "user:1", Payload: `{"text":"hi"}`, PayloadHash: hash,
		Grant: "{}", Expires: clk.Now().Add(10 * time.Minute).Truncate(time.Second), Credential: "t:1", GrantDigest: "d1"}
}

func ask(t *testing.T, s *approval.Store, r approval.Request) approval.Request {
	t.Helper()
	got, made, ended, err := s.Ask(ctx, r)
	if err != nil || !made || ended != nil {
		t.Fatalf("ask: %+v made %v, ended %+v, %v", got, made, ended, err)
	}
	return got
}

// At the second a request expires it can be ended and no longer approved or
// denied; a second before, the other way round.
func TestAtTheLimitExactlyOneDecisionIsPossible(t *testing.T) {
	for _, late := range []bool{false, true} {
		clk := testkit.NewClock()
		s := approval.New(testkit.DB(t), clk.Now)
		approved, denied := ask(t, s, request(clk, "h1")), ask(t, s, request(clk, "h2"))
		clk.Set(approved.Expires.Add(-time.Second))
		if late {
			clk.Set(approved.Expires)
		}
		expired, err := s.Expire(ctx, approved.ID)
		if err != nil || expired != late {
			t.Errorf("late %v: expired %v %v", late, expired, err)
		}
		if done, err := s.Deny(ctx, denied.ID); err != nil || done == late {
			t.Errorf("late %v: denied %v %v", late, done, err)
		}
		r, done, err := s.Approve(ctx, approved.ID)
		if err != nil || done == late {
			t.Errorf("late %v: approved %v %v", late, done, err)
		}
		if done && (r.Payload != `{"text":"hi"}` || r.State != approval.Approved || r.Credential != "t:1" || r.Decided.IsZero()) {
			t.Errorf("what was approved: %+v", r)
		}
		// What is decided stays as it is.
		if _, again, _ := s.Approve(ctx, approved.ID); again {
			t.Error("approved twice")
		}
		if again, _ := s.Deny(ctx, approved.ID); again {
			t.Error("denied after it was decided")
		}
		clk.Add(time.Hour)
		if again, _ := s.Expire(ctx, approved.ID); again {
			t.Error("expired after it was decided")
		}
		stored, _ := s.Get(ctx, approved.ID)
		if want := map[bool]string{false: `{"text":"hi"}`, true: ""}[late]; stored.Payload != want {
			t.Errorf("late %v: the payload is now %q", late, stored.Payload)
		}
	}
}

func TestDecisionsAtTheSameMomentHaveOneWinner(t *testing.T) {
	clk := testkit.NewClock()
	s := approval.New(testkit.DB(t), clk.Now)
	for range 20 {
		r := ask(t, s, request(clk, "h"))
		var won atomic.Int32
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				var done bool
				var err error
				switch i % 3 {
				case 0:
					_, done, err = s.Approve(ctx, r.ID)
				case 1:
					done, err = s.Deny(ctx, r.ID)
				default:
					clk.Add(3 * time.Minute)
					done, err = s.Expire(ctx, r.ID)
				}
				if err != nil {
					t.Error(err)
				}
				if done {
					won.Add(1)
				}
			})
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Fatalf("%d of them decided it", won.Load())
		}
		clk.Add(time.Hour)
		_, _ = s.Expire(ctx, r.ID)
	}
}

func TestTheSameWriteWaitsOnce(t *testing.T) {
	clk := testkit.NewClock()
	s := approval.New(testkit.DB(t), clk.Now)
	var mu sync.Mutex
	made, ids := 0, map[string]bool{}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			r, isNew, ended, err := s.Ask(ctx, request(clk, "h"))
			mu.Lock()
			defer mu.Unlock()
			if err != nil || ended != nil {
				t.Errorf("ask: %+v %v", ended, err)
			}
			if isNew {
				made++
			}
			ids[r.ID] = true
		})
	}
	wg.Wait()
	if made != 1 || len(ids) != 1 {
		t.Errorf("%d requests made, %d answered", made, len(ids))
	}
	other := request(clk, "h")
	other.Credential = "t:2"
	ask(t, s, other)

	// One that was asked for by an access that changed since, or whose time is
	// over, makes way.
	changed := request(clk, "h")
	changed.GrantDigest = "d2"
	got, isNew, ended, err := s.Ask(ctx, changed)
	if err != nil || !isNew || ended == nil || ended.ID == got.ID || ended.State != approval.Failed || !ids[ended.ID] {
		t.Fatalf("after the access changed: %+v made %v, ended %+v, %v", got, isNew, ended, err)
	}
	if old, _ := s.Get(ctx, ended.ID); old.State != approval.Failed || old.Reason != approval.AccessEnded || old.Payload != "" {
		t.Errorf("the old one: %+v", old)
	}
	clk.Add(time.Hour)
	late := changed
	late.Expires = clk.Now().Add(time.Minute).Truncate(time.Second)
	if got, isNew, ended, err := s.Ask(ctx, late); err != nil || !isNew || ended == nil || ended.State != approval.Expired || got.State != approval.Pending {
		t.Errorf("after the time of the first: %+v %v, ended %+v, %v", got, isNew, ended, err)
	}
}

// Only an approved request without an outcome gets one, once.
func TestTheFirstOutcomeStands(t *testing.T) {
	clk := testkit.NewClock()
	s := approval.New(testkit.DB(t), clk.Now)
	r := ask(t, s, request(clk, "h"))
	if done, err := s.Finish(ctx, r.ID, approval.Done, "{}", ""); done || err != nil {
		t.Errorf("an outcome before a decision: %v %v", done, err)
	}
	if _, _, err := s.Approve(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if done, err := s.CarryOut(ctx, r.ID, "act"); !done || err != nil {
		t.Errorf("it begins: %v %v", done, err)
	}
	if done, err := s.Finish(ctx, r.ID, approval.Done, `{"message_id":7}`, ""); !done || err != nil {
		t.Errorf("the outcome: %v %v", done, err)
	}
	if done, _ := s.Finish(ctx, r.ID, approval.Failed, "", "interrupted"); done {
		t.Error("a second outcome took its place")
	}
	if done, _ := s.CarryOut(ctx, r.ID, "other"); done {
		t.Error("it began again after its end")
	}
	if got, _ := s.Get(ctx, r.ID); got.State != approval.Done || got.ActionID != "act" || got.Result != `{"message_id":7}` || got.Payload != "" {
		t.Errorf("stored: %+v", got)
	}
}

func TestAnAnswerWakesAWaitForItAtOnce(t *testing.T) {
	clk := testkit.NewClock()
	s := approval.New(testkit.DB(t), clk.Now)
	r := ask(t, s, request(clk, "h1"))
	seen, stop := s.Hub.Subscribe(approval.Key(r.ID))
	defer stop()
	if _, ok, err := s.Approve(ctx, r.ID); err != nil || !ok { // between looking and waiting
		t.Fatal(ok, err)
	}
	start := time.Now()
	if n, err := s.Hub.Wait(ctx, approval.Key(r.ID), seen, 5*time.Second); err != nil || n == seen || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("n=%d seen=%d err=%v after %v", n, seen, err, time.Since(start))
	}
}
