package gotd_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/testkit"
	"github.com/i-Naji/gramux/internal/usage"
)

// A light account is connected while an agent's session needs it, and let
// go soon after, also when the other accounts stay connected for ever.
func TestALightAccountIsConnectedWhileItsAgentWorks(t *testing.T) {
	r, dials := onDemand(t, 0, func(l *gotd.Live) {
		l.Light, l.Chats = map[engine.Account]bool{t1: true}, chats.New(testkit.DB(t), time.Now)
		l.LightWindows = usage.Windows{Plain: 100 * time.Millisecond, Open: 10 * time.Second, Closed: 60 * time.Millisecond}
	})
	s := usage.NewSession(time.Now)
	ask := func() {
		t.Helper()
		call, end := usage.Begin(ctx, s)
		defer end()
		if _, err := r.live.Engine.ResolveName(call, t1, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	ask()
	time.Sleep(300 * time.Millisecond) // longer than a plain use lasts
	ask()
	if n := dials.Load(); n != 1 {
		t.Errorf("%d connections for one session, want 1", n)
	}
	s.Close()
	testkit.Eventually(t, "the connection ended after the session", func() bool { return !r.live.Engine.Connected(t1) })

	// A call that runs on is not cut off.
	call, end := usage.Begin(ctx, nil)
	if _, err := r.live.Engine.ResolveName(call, t1, "alice"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if !r.live.Engine.Connected(t1) || dials.Load() != 2 {
		t.Errorf("the connection was cut during a call: %d connections", dials.Load())
	}
	end()
	testkit.Eventually(t, "the connection ended after the call", func() bool { return !r.live.Engine.Connected(t1) })
}

// An account that is not connected on demand answers at once that it is
// not there, as before.
func TestAnAccountThatStaysConnectedIsNotWaitedFor(t *testing.T) {
	r, _ := onDemand(t, 0)
	r.live.Register(engine.Account{Tenant: "T1", User: "U2"}) // known, and not connected
	soon, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	began := time.Now()
	if err := r.live.Demand(soon, engine.Account{Tenant: "T1", User: "U2"}); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("an account on its way up: %v", err)
	}
	if took := time.Since(began); took > 500*time.Millisecond {
		t.Errorf("waited %s for an account that connects by itself", took)
	}
}

// Signals left over from many calls at once make no connection that nobody
// asked for.
func TestNoConnectionIsMadeForAnOldSignal(t *testing.T) {
	r, dials := onDemand(t, 0, func(l *gotd.Live) {
		l.Light, l.Chats = map[engine.Account]bool{t1: true}, chats.New(testkit.DB(t), time.Now)
		l.LightWindows = usage.Windows{Plain: time.Millisecond, Open: time.Millisecond, Closed: time.Millisecond}
	})
	for want := int32(1); want <= 5; want++ {
		call, end := usage.Begin(ctx, nil)
		var all sync.WaitGroup
		for range 8 {
			all.Go(func() { r.live.Engine.ResolveName(call, t1, "alice") })
		}
		all.Wait()
		end()
		testkit.Eventually(t, "the connection ended", func() bool { return !r.live.Engine.Connected(t1) })
		time.Sleep(60 * time.Millisecond)
		if n := dials.Load(); n != want {
			t.Fatalf("%d connections for %d uses", n, want)
		}
	}
}
