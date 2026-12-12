package gotd_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/testkit"
)

// rig is an account that is Telegram user 77 from before, when was is true.
func identityRig(t *testing.T, was bool) (*gotd.Live, *identity.Store, *scriptedConn) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	ids := identity.New(l.DB)
	if was {
		if err := ids.Settle(ctx, t1, 77, identity.User, time.Unix(5, 0)); err != nil {
			t.Fatal(err)
		}
	}
	return &gotd.Live{Store: l.Store, Mirror: l.Mirror, Engine: gotd.New(), Now: time.Now}, ids, &scriptedConn{srv: l.Servers[t1]}
}

func TestTheFirstConnectionSaysWhoAnAccountIs(t *testing.T) {
	r := serve(t, true)
	testkit.Eventually(t, "the account became usable", r.usable)
	who, known, err := r.lane.Store.Identities().Get(ctx, t1)
	if err != nil || !known || who.ID != 1 || who.Kind != identity.User {
		t.Errorf("identity: %+v %v %v", who, known, err)
	}
	if kept, dropped := r.conn.counts(); kept != 1 || dropped != 0 {
		t.Errorf("kept %d, dropped %d", kept, dropped)
	}
}

func TestAnotherUsersSessionIsNotConnected(t *testing.T) {
	for _, light := range []bool{false, true} {
		live, ids, conn := identityRig(t, true)
		conn.signedIn = true
		if light {
			live.Light = map[engine.Account]bool{t1: true}
		}
		err := live.Serve(ctx, t1, conn)
		var other *engine.OtherUser
		if !errors.As(err, &other) || other.Was != 77 || other.Is != 1 || !strings.Contains(err.Error(), "gramux import --force") {
			t.Fatalf("light %v: %v", light, err)
		}
		if live.Engine.Connected(t1) {
			t.Error("the account is usable")
		}
		// Nothing but who it is was asked or kept.
		if calls := conn.srv.Calls(); len(calls) != 0 {
			t.Errorf("Telegram was asked for %v", calls)
		}
		if kept, dropped := conn.counts(); kept != 0 || dropped != 0 {
			t.Errorf("kept %d, dropped %d: a session that was stored is not ended", kept, dropped)
		}
		if who, _, _ := ids.Get(ctx, t1); who.ID != 77 || who.Seen.Unix() != 5 {
			t.Errorf("the identity is now %+v", who)
		}
		// Whoever wants the account hears why, at once.
		live.Idle, live.ConnectWait = time.Minute, 10*time.Second
		began := time.Now()
		if err := live.Demand(ctx, t1); !errors.As(err, &other) {
			t.Errorf("a call: %v", err)
		}
		if _, err := live.LoginStatus(ctx, t1); !errors.As(err, &other) {
			t.Errorf("the login: %v", err)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("they waited %s", took)
		}
	}
}

func TestALoginAsAnotherUserIsRefusedAndEnded(t *testing.T) {
	live, ids, conn := identityRig(t, true)
	done := make(chan error, 1)
	go func() { done <- live.Serve(ctx, t1, conn) }()
	testkit.Eventually(t, "a code was shown", func() bool {
		st, err := live.StartLogin(ctx, t1)
		return err == nil && st.State == engine.LoginScan
	})
	conn.mu.Lock()
	conn.scanned = true
	conn.mu.Unlock()
	if err := live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}}); err != nil {
		t.Fatal(err)
	}
	var other *engine.OtherUser
	select {
	case err := <-done:
		if !errors.As(err, &other) || other.Was != 77 || other.Is != 1 {
			t.Fatalf("the connection: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the connection went on")
	}
	if kept, dropped := conn.counts(); kept != 0 || dropped != 1 {
		t.Errorf("kept %d, dropped %d", kept, dropped)
	}
	if who, _, _ := ids.Get(ctx, t1); who.ID != 77 {
		t.Errorf("the account is now %+v", who)
	}
	// The one who scanned is told, once; then the right user can sign in.
	if st, err := live.LoginStatus(ctx, t1); !errors.As(err, &other) {
		t.Errorf("after the scan: %+v %v", st, err)
	}
	conn.mu.Lock()
	conn.user = 77
	conn.mu.Unlock()
	run, stop := context.WithCancel(ctx)
	go func() { done <- live.Serve(run, t1, conn) }()
	testkit.Eventually(t, "a new code was shown", func() bool {
		st, err := live.StartLogin(ctx, t1)
		return err == nil && st.State == engine.LoginScan
	})
	conn.mu.Lock()
	conn.scanned = true
	conn.mu.Unlock()
	_ = live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}})
	testkit.Eventually(t, "the right user is connected", func() bool { return live.Engine.Connected(t1) })
	if kept, _ := conn.counts(); kept != 1 {
		t.Errorf("kept %d times", kept)
	}
	stop()
	<-done
}

// The login says connected only when the account is the right one and its
// session is stored.
func TestALoginThatCannotBeStoredIsNotDone(t *testing.T) {
	live, _, conn := identityRig(t, false)
	conn.keepErr = errors.New("disk full")
	done := make(chan error, 1)
	go func() { done <- live.Serve(ctx, t1, conn) }()
	testkit.Eventually(t, "a code was shown", func() bool {
		st, err := live.StartLogin(ctx, t1)
		return err == nil && st.State == engine.LoginScan
	})
	conn.mu.Lock()
	conn.scanned = true
	conn.mu.Unlock()
	_ = live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}})
	if err := <-done; err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("the connection: %v", err)
	}
	if st, _ := live.LoginStatus(ctx, t1); st.State == engine.LoginDone {
		t.Errorf("the login: %+v", st)
	}
}

func TestABotsTokenSessionAndAccountMustAgree(t *testing.T) {
	for name, c := range map[string]struct {
		token    string
		was      int64 // who the account is from before
		signedIn bool
		signsIn  bool // whether the token is used at all
		dropped  int
	}{
		"the token of another bot than the saved session":   {"901:x", 0, true, false, 0},
		"the token of another bot than the account was":     {"900:x", 899, false, false, 0},
		"a saved session of another bot than the account":   {"900:x", 899, true, false, 0},
		"a token that signs in another bot than its number": {"901:x", 0, false, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			live, ids, _ := identityRig(t, false)
			file := filepath.Join(t.TempDir(), "bot.token")
			if err := os.WriteFile(file, []byte(c.token), 0o600); err != nil {
				t.Fatal(err)
			}
			live.Bots = map[engine.Account]gotd.BotAccount{t1: {TokenFile: file}}
			if c.was != 0 {
				if err := ids.Settle(ctx, t1, c.was, identity.Bot, time.Unix(5, 0)); err != nil {
					t.Fatal(err)
				}
			}
			conn := &botConn{signedIn: c.signedIn}
			err := live.Serve(ctx, t1, conn)
			var other *engine.OtherUser
			if !errors.As(err, &other) || strings.Contains(err.Error(), c.token) {
				t.Fatalf("the connection: %v", err)
			}
			if (len(conn.tokens) > 0) != c.signsIn || conn.kept != 0 || conn.dropped != c.dropped {
				t.Errorf("signed in with %d tokens, kept %d, dropped %d", len(conn.tokens), conn.kept, conn.dropped)
			}
			if _, err := live.StartLogin(ctx, t1); !errors.As(err, &other) {
				t.Errorf("pairing: %v", err)
			}
			if who, known, _ := ids.Get(ctx, t1); known != (c.was != 0) || who.ID != c.was {
				t.Errorf("the account is now %+v", who)
			}
		})
	}
	// A token that @BotFather renewed is still the same bot's.
	live, ids, _ := identityRig(t, false)
	file := filepath.Join(t.TempDir(), "bot.token")
	_ = os.WriteFile(file, []byte("900:renewed"), 0o600)
	live.Bots = map[engine.Account]gotd.BotAccount{t1: {TokenFile: file}}
	if err := ids.Settle(ctx, t1, 900, identity.Bot, time.Unix(5, 0)); err != nil {
		t.Fatal(err)
	}
	l := lane(t, filepath.Join(t.TempDir(), "svc2.db"))
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	conn := &botConn{signedIn: true, srv: l.Servers[t1]}
	go func() { done <- live.Serve(run, t1, conn) }()
	testkit.Eventually(t, "the bot connected", func() bool { return live.BotHealth(t1).Connected })
	stop()
	<-done
}

// scan has the code of the account's login scanned.
func scan(t *testing.T, live *gotd.Live, conn *scriptedConn) {
	t.Helper()
	testkit.Eventually(t, "a code was shown", func() bool {
		st, err := live.StartLogin(ctx, t1)
		return err == nil && st.State == engine.LoginScan
	})
	conn.mu.Lock()
	conn.scanned = true
	conn.mu.Unlock()
	if err := live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}}); err != nil {
		t.Fatal(err)
	}
}

// The service connects again after a second, and the person who scanned asks
// every two.
func TestARefusedLoginIsToldAlsoAfterAReconnect(t *testing.T) {
	live, _, conn := identityRig(t, true)
	done := make(chan error, 1)
	go func() { done <- live.Serve(ctx, t1, conn) }()
	scan(t, live, conn)
	<-done
	run, stop := context.WithCancel(ctx)
	defer func() { stop(); <-done }()
	conn.mu.Lock()
	asked := conn.asked
	conn.mu.Unlock()
	go func() { done <- live.Serve(run, t1, conn) }()
	testkit.Eventually(t, "it reconnected", func() bool { conn.mu.Lock(); defer conn.mu.Unlock(); return conn.asked > asked })
	time.Sleep(50 * time.Millisecond)
	var other *engine.OtherUser
	if st, err := live.LoginStatus(ctx, t1); !errors.As(err, &other) {
		t.Errorf("the first question after it: %+v %v", st, err)
	}
	if st, err := live.StartLogin(ctx, t1); err != nil || st.State != engine.LoginScan {
		t.Errorf("the next: %+v %v", st, err)
	}
	// The right user's login leaves nothing of the refusal.
	conn.mu.Lock()
	conn.user, conn.scanned = 77, true
	conn.mu.Unlock()
	_ = live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}})
	testkit.Eventually(t, "it is connected", func() bool { return live.Engine.Connected(t1) })
	if st, err := live.LoginStatus(ctx, t1); err != nil || st.State != engine.LoginDone {
		t.Errorf("once connected: %+v %v", st, err)
	}
}

// Only another user is a lasting reason. A full disk is over some time.
func TestAPassingFaultDoesNotStick(t *testing.T) {
	live, _, conn := identityRig(t, false)
	conn.signedIn, conn.keepErr = true, errors.New("disk full")
	if err := live.Serve(ctx, t1, conn); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("the connection: %v", err)
	}
	conn.keepErr = nil
	live.Idle, live.ConnectWait = time.Minute, 5*time.Second
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	defer func() { stop(); <-done }()
	time.AfterFunc(100*time.Millisecond, func() { done <- live.Serve(run, t1, conn) })
	if err := live.Demand(ctx, t1); err != nil {
		t.Errorf("a later call: %v", err)
	}
}

// Telegram has accepted the login by then: whether the person's request is
// still there does not matter.
func TestALoginIsKeptWhenItsRequestIsGone(t *testing.T) {
	live, _, conn := identityRig(t, false)
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	defer func() { stop(); <-done }()
	go func() { done <- live.Serve(run, t1, conn) }()
	testkit.Eventually(t, "the login is there", func() bool {
		st, err := live.LoginStatus(ctx, t1)
		return err == nil && st.Reason != "connecting"
	})
	conn.mu.Lock()
	conn.scanned = true
	conn.mu.Unlock()
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if st, err := live.StartLogin(gone, t1); err != nil || st.State != engine.LoginDone {
		t.Errorf("the login: %+v %v", st, err)
	}
	if kept, dropped := conn.counts(); kept != 1 || dropped != 0 {
		t.Errorf("kept %d, dropped %d", kept, dropped)
	}
}

// The connection can end in the moment that a login is refused. The wrong
// user is signed out all the same.
func TestARefusedLoginIsEndedAlsoWhenTheConnectionEnds(t *testing.T) {
	for range 30 {
		live, _, conn := identityRig(t, true)
		run, stop := context.WithCancel(ctx)
		conn.onExport = stop // ends the connection as Telegram says who signed in
		done := make(chan error, 1)
		go func() { done <- live.Serve(run, t1, conn) }()
		testkit.Eventually(t, "the login is there", func() bool {
			st, err := live.LoginStatus(ctx, t1)
			return err == nil && st.Reason != "connecting"
		})
		conn.mu.Lock()
		conn.scanned = true
		conn.mu.Unlock()
		var other *engine.OtherUser
		if _, err := live.StartLogin(ctx, t1); !errors.As(err, &other) {
			t.Fatalf("the login: %v", err)
		}
		<-done
		if _, dropped := conn.counts(); dropped != 1 {
			t.Fatalf("dropped %d times", dropped)
		}
	}
}

// An account that stays connected, and a bot, are not connected on demand.
// Tools say why all the same.
func TestToolsSayThatAnAccountThatStaysConnectedIsAnotherUser(t *testing.T) {
	live, _, conn := identityRig(t, true)
	conn.signedIn = true
	live.Engine.Demand = live.Demand
	_ = live.Serve(ctx, t1, conn)
	var other *engine.OtherUser
	if _, err := live.Engine.Resolve(ctx, t1, "@a_channel"); !errors.As(err, &other) {
		t.Errorf("with idle_minutes 0: %v", err)
	}

	live, _, _ = identityRig(t, true)
	file := filepath.Join(t.TempDir(), "bot.token")
	if err := os.WriteFile(file, []byte(botToken), 0o600); err != nil {
		t.Fatal(err)
	}
	live.Bots = map[engine.Account]gotd.BotAccount{t1: {TokenFile: file}}
	_ = live.Serve(ctx, t1, &botConn{})
	if _, err := live.SendTo(ctx, t1, "user:501", 1, "x", engine.SendOptions{}); !errors.As(err, &other) {
		t.Errorf("a bot: %v", err)
	}
}
