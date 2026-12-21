package gotd_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/testkit"
)

func endedOf(t *testing.T, err error) *engine.LoginEnded {
	t.Helper()
	var e *engine.LoginEnded
	if !errors.As(err, &e) || !errors.Is(err, engine.ErrNotAuthorized) {
		t.Fatalf("%v, want an ended login", err)
	}
	return e
}

// Once Telegram ended a login, every call says why, at once, and the owner is
// told one time. That holds for a login of Gramux's own and a borrowed one.
func TestAnEndedLoginKeepsItsReason(t *testing.T) {
	for _, reason := range []string{"USER_DEACTIVATED", "USER_DEACTIVATED_BAN", "SESSION_REVOKED", "AUTH_KEY_DUPLICATED"} {
		for _, light := range []bool{false, true} {
			t.Run(reason+map[bool]string{true: " borrowed"}[light], func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var told []*engine.LoginEnded
				r, dials := onDemand(t, time.Minute, func(l *gotd.Live) {
					l.OnEnded = func(e *engine.LoginEnded) { mu.Lock(); told = append(told, e); mu.Unlock() }
					if light {
						l.Light = map[engine.Account]bool{t1: true}
					}
				})
				if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); err != nil {
					t.Fatal(err)
				}
				code := 401
				if reason == "AUTH_KEY_DUPLICATED" {
					code = 406
				}
				r.lane.Servers[t1].Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(code, reason), 1)
				if _, err := r.live.Engine.History(ctx, t1, "@a_channel", ""); !errors.Is(err, engine.ErrNotAuthorized) {
					t.Fatalf("the call that learned of it: %v", err)
				}
				// From here the server only knows that the key is gone.
				r.conn.mu.Lock()
				r.conn.lost = "AUTH_KEY_UNREGISTERED"
				r.conn.mu.Unlock()
				testkit.Eventually(t, "the account went away", func() bool { return !r.live.Engine.Connected(t1) && r.live.Ended(t1) != nil })
				began := time.Now()
				for range 3 {
					_, err := r.live.Engine.History(ctx, t1, "@a_channel", "")
					if e := endedOf(t, err); e.Reason != reason {
						t.Errorf("reason %q", e.Reason)
					}
				}
				if d := time.Since(began); d > 2*time.Second {
					t.Errorf("the answers took %v", d)
				}
				if light && dials.Load() != 1 {
					t.Errorf("%d connections for a login that is over", dials.Load())
				}
				mu.Lock()
				defer mu.Unlock()
				if len(told) != 1 || told[0].Reason != reason {
					t.Errorf("the owner was told %v", told)
				}
			})
		}
	}
}

// A connection that finds the login gone says so too, and does not make its
// caller wait for a connection that cannot come.
func TestALoginThatEndedWhileAwayIsSaidAtOnce(t *testing.T) {
	r, _ := onDemand(t, time.Minute, func(l *gotd.Live) { l.Light = map[engine.Account]bool{t1: true} })
	r.conn.lost = "USER_DEACTIVATED"
	began := time.Now()
	_, err := r.live.Engine.Resolve(ctx, t1, "@a_channel")
	if e := endedOf(t, err); e.Reason != "USER_DEACTIVATED" || !strings.Contains(e.Advice(), "will not help") {
		t.Errorf("%+v: %s", e, e.Advice())
	}
	st, err := r.live.LoginStatus(ctx, t1)
	if err != nil || st.State != engine.LoginFailed || !strings.Contains(st.Reason, "deleted") {
		t.Errorf("login status: %+v %v", st, err)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
}

// The owner's own login can be made again, and all is forgotten then.
func TestSigningInAgainEndsTheEnd(t *testing.T) {
	told := 0
	r, _ := onDemand(t, time.Minute, func(l *gotd.Live) { l.OnEnded = func(*engine.LoginEnded) { told++ } })
	if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); err != nil {
		t.Fatal(err)
	}
	r.conn.mu.Lock()
	r.conn.signedIn, r.conn.revoked = false, true
	r.conn.mu.Unlock()
	_, _ = r.live.Engine.History(ctx, t1, "@a_channel", "")
	testkit.Eventually(t, "the end is known", func() bool { return r.live.Ended(t1) != nil })
	r.conn.mu.Lock()
	r.conn.revoked = false
	r.conn.mu.Unlock()
	if st, err := r.live.StartLogin(ctx, t1); err != nil || st.State != engine.LoginScan {
		t.Fatalf("a new login: %+v %v", st, err)
	}
	r.conn.mu.Lock()
	r.conn.scanned = true
	r.conn.mu.Unlock()
	_ = r.live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}})
	testkit.Eventually(t, "the account works", func() bool {
		_, err := r.live.Engine.Resolve(ctx, t1, "@a_channel")
		return err == nil && r.live.Ended(t1) == nil
	})
	if told != 1 {
		t.Errorf("told %d times", told)
	}
}

func TestAnAccountNobodySignedInSaysSo(t *testing.T) {
	r, _ := onDemand(t, time.Minute, func(l *gotd.Live) {
		l.OnEnded = func(*engine.LoginEnded) { t.Error("the owner was told of a login that never was") }
	})
	r.conn.signedIn = false
	_, err := r.live.Engine.Resolve(ctx, t1, "@a_channel")
	if e := endedOf(t, err); e.Reason != engine.NeverSignedIn || !strings.Contains(e.Advice(), "gramux login U1") {
		t.Errorf("%+v: %s", e, e.Advice())
	}
}

// A borrowed login is tried again after an hour: a ban can be lifted.
func TestABorrowedLoginIsTriedAgainLater(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	r, dials := onDemand(t, time.Minute, func(l *gotd.Live) {
		l.Light = map[engine.Account]bool{t1: true}
		l.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	r.conn.lost = "SESSION_REVOKED"
	if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); endedOf(t, err).Reason != "SESSION_REVOKED" {
		t.Error(err)
	}
	r.conn.mu.Lock()
	r.conn.lost = ""
	r.conn.mu.Unlock()
	// Not asked again before its hour is over.
	if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); err == nil || dials.Load() != 1 {
		t.Errorf("%v after %d connections", err, dials.Load())
	}
	mu.Lock()
	now = now.Add(61 * time.Minute)
	mu.Unlock()
	if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); err != nil {
		t.Errorf("an hour later: %v", err)
	}
}

// Between the end of a login and the end of its connection, nobody is told
// that the account is still signed in.
func TestAnEndedLoginIsNotTakenForAGoodOne(t *testing.T) {
	var r *liveRig
	got := make(chan engine.LoginState, 1)
	r, _ = onDemand(t, time.Minute, func(l *gotd.Live) {
		l.OnEnded = func(*engine.LoginEnded) { // runs while the connection is still up
			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			st, _ := l.StartLogin(short, t1)
			got <- st
		}
	})
	if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); err != nil {
		t.Fatal(err)
	}
	r.conn.mu.Lock()
	r.conn.signedIn, r.conn.revoked = false, true
	r.conn.mu.Unlock()
	_, _ = r.live.Engine.History(ctx, t1, "@a_channel", "")
	select {
	case st := <-got:
		if st.State == engine.LoginDone {
			t.Errorf("%+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the end was not told")
	}
}
