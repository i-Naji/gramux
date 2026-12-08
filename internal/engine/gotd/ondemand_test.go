package gotd_test

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
)

// onDemand runs T1/U1 the way serve does with an idle limit: nothing
// connects until the account is used.
func onDemand(t *testing.T, idle time.Duration, configure ...func(*gotd.Live)) (*liveRig, *atomic.Int32) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	r := &liveRig{
		lane: l, conn: &scriptedConn{srv: l.Servers[t1], signedIn: true}, done: make(chan error, 1),
		live: &gotd.Live{Store: l.Store, Engine: gotd.New(), Now: time.Now,
			Idle: idle, IdleCheck: 5 * time.Millisecond, ConnectWait: 2 * time.Second},
	}
	r.live.Engine.Demand = r.live.Demand
	r.live.Register(t1)
	for _, c := range configure {
		c(r.live)
	}
	dials := new(atomic.Int32)
	run, cancel := context.WithCancel(ctx)
	r.stop = cancel
	go func() {
		r.live.Keep(run, t1, func(ctx context.Context) error {
			dials.Add(1)
			return r.live.Serve(ctx, t1, r.conn)
		})
		r.done <- nil
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Error("the account's connection did not end")
		}
	})
	return r, dials
}

// A pending login keeps the connection although nothing else uses it.
func TestALoginInProgressIsNotCutForIdleness(t *testing.T) {
	r, _ := onDemand(t, 80*time.Millisecond)
	r.conn.mu.Lock()
	r.conn.signedIn = false
	r.conn.mu.Unlock()
	st, err := r.live.StartLogin(ctx, t1)
	if err != nil || st.State != engine.LoginScan {
		t.Fatalf("start login: %+v %v", st, err)
	}
	time.Sleep(250 * time.Millisecond)
	if st, _ := r.live.LoginStatus(ctx, t1); st.State != engine.LoginScan {
		t.Errorf("the login was cut while waiting for the scan: %+v", st)
	}
}
