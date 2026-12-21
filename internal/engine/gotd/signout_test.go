package gotd_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/testkit"
)

// putSession stores a session with a key of its own for the account.
func putSession(t *testing.T, l *gotd.Live, key byte) {
	t.Helper()
	path := l.SessionPath(t1)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := &session.Data{DC: 2, Addr: "127.0.0.1:443", AuthKey: make([]byte, 256), AuthKeyID: []byte{key, 2, 3, 4, 5, 6, 7, 8}}
	if err := (&session.Loader{Storage: &session.FileStorage{Path: path}}).Save(ctx, data); err != nil {
		t.Fatal(err)
	}
}

// signIn makes a login by QR code.
func signIn(t *testing.T, r *liveRig) {
	t.Helper()
	testkit.Eventually(t, "a code to scan", func() bool {
		st, err := r.live.StartLogin(ctx, t1)
		return err == nil && st.State == engine.LoginScan
	})
	r.conn.mu.Lock()
	r.conn.scanned = true
	r.conn.mu.Unlock()
	if err := r.live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}}); err != nil {
		t.Fatal(err)
	}
	testkit.Eventually(t, "the account is connected", func() bool { return r.live.Engine.Connected(t1) })
}

func TestTheOwnerSignsOutALoginThatGramuxMade(t *testing.T) {
	told := 0
	r, _ := onDemand(t, time.Minute, func(l *gotd.Live) {
		l.Dir = t.TempDir()
		l.OnEnded = func(*engine.LoginEnded) { told++ }
		putSession(t, l, 1)
	})
	r.conn.mu.Lock()
	r.conn.signedIn = false
	r.conn.mu.Unlock()
	signIn(t, r)

	// Telegram does not answer: the login stays, and so does the note of it.
	r.conn.mu.Lock()
	r.conn.logOutErr = errors.New("connection reset")
	r.conn.mu.Unlock()
	if err := r.live.SignOut(ctx, t1); err == nil || r.live.Ended(t1) != nil || !r.live.Engine.Connected(t1) {
		t.Fatalf("without an answer: %v, ended %v", err, r.live.Ended(t1))
	}
	r.conn.mu.Lock()
	r.conn.logOutErr = nil
	r.conn.mu.Unlock()
	if err := r.live.SignOut(ctx, t1); err != nil {
		t.Fatal(err)
	}
	testkit.Eventually(t, "the account went away", func() bool { return !r.live.Engine.Connected(t1) })
	if e := r.live.Ended(t1); e == nil || e.Reason != engine.SignedOut {
		t.Errorf("ended: %v", e)
	}
	if err := r.live.SignOut(ctx, t1); endedOf(t, err).Reason != engine.SignedOut {
		t.Errorf("once more: %v", err)
	}
	if told != 0 {
		t.Error("the owner was told of what they did themselves")
	}
	// Signing in again works as before.
	r.conn.mu.Lock()
	r.conn.scanned = false
	r.conn.mu.Unlock()
	signIn(t, r)
	if r.live.Ended(t1) != nil {
		t.Error("the end outlived the new login")
	}
}

// An account that nobody used for a while has no connection. Signing it out
// makes one.
func TestAnIdleAccountIsSignedOut(t *testing.T) {
	r, _ := onDemand(t, 2*time.Second, func(l *gotd.Live) {
		l.Dir = t.TempDir()
		putSession(t, l, 1)
	})
	r.conn.mu.Lock()
	r.conn.signedIn = false
	r.conn.mu.Unlock()
	signIn(t, r)
	testkit.Eventually(t, "the account went idle", func() bool { return !r.live.Engine.Connected(t1) })
	r.conn.mu.Lock()
	r.conn.signedIn = true
	r.conn.mu.Unlock()
	if err := r.live.SignOut(ctx, t1); err != nil {
		t.Fatal(err)
	}
}

func TestALoginOfAnotherAppIsNotSignedOut(t *testing.T) {
	for name, edit := range map[string]func(t *testing.T, l *gotd.Live){
		"no note": func(t *testing.T, l *gotd.Live) { _ = os.Remove(l.SessionPath(t1) + gotd.OwnMark) },
		"imported": func(t *testing.T, l *gotd.Live) {
			if err := os.WriteFile(l.SessionPath(t1)+".imported", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"another session since": func(t *testing.T, l *gotd.Live) { putSession(t, l, 9) },
		"in place": func(_ *testing.T, l *gotd.Live) {
			l.Sources = map[engine.Account]gotd.AuthSource{t1: {StringFile: "x"}}
		},
		"a bot": func(_ *testing.T, l *gotd.Live) { l.Bots = map[engine.Account]gotd.BotAccount{t1: {}} },
	} {
		t.Run(name, func(t *testing.T) {
			l := &gotd.Live{Engine: gotd.New(), Now: time.Now, Dir: t.TempDir()}
			l.Register(t1)
			putSession(t, l, 1)
			if err := os.WriteFile(l.SessionPath(t1)+gotd.OwnMark, []byte("0102030405060708\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Before the edit it is refused only for want of a connection.
			if err := l.SignOut(ctx, t1); !errors.Is(err, engine.ErrNotAuthorized) {
				t.Fatalf("Gramux's own: %v", err)
			}
			edit(t, l)
			if err := l.SignOut(ctx, t1); !errors.Is(err, engine.ErrRejected) {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestAPhoneNumberSignsInAnAccountOnDemand(t *testing.T) {
	r, _ := onDemand(t, time.Minute, func(l *gotd.Live) { l.Dir = t.TempDir(); putSession(t, l, 1) })
	r.conn.mu.Lock()
	r.conn.signedIn = false
	r.conn.mu.Unlock()
	testkit.Eventually(t, "a code", func() bool {
		st, err := r.live.SubmitPhone(ctx, t1, "+442079460000")
		return err == nil && st.State == engine.LoginCode
	})
	if st, err := r.live.SubmitCode(ctx, t1, "54321"); err != nil || st.Reason != "code_invalid" {
		t.Fatalf("a wrong code: %+v %v", st, err)
	}
	if st, err := r.live.SubmitCode(ctx, t1, "12345"); err != nil || st.State != engine.LoginDone {
		t.Fatalf("the code: %+v %v", st, err)
	}
	testkit.Eventually(t, "the account is connected", func() bool { return r.live.Engine.Connected(t1) })
	// It is a login that Gramux made, so Gramux can end it.
	if err := r.live.SignOut(ctx, t1); err != nil {
		t.Fatal(err)
	}
	// The account stays the user it was.
	r.conn.mu.Lock()
	r.conn.user = 2
	_, before := r.conn.kept, r.conn.dropped
	r.conn.mu.Unlock()
	testkit.Eventually(t, "another code", func() bool {
		st, err := r.live.SubmitPhone(ctx, t1, "+442079460001")
		return err == nil && st.State == engine.LoginCode
	})
	if st, err := r.live.SubmitCode(ctx, t1, "12345"); err == nil {
		t.Fatalf("someone else signed in: %+v", st)
	}
	if _, dropped := r.conn.counts(); dropped != before+1 {
		t.Errorf("the login of someone else was ended %d times", dropped-before)
	}
}

func TestOnlyALoginOfItsOwnTakesAPhoneNumber(t *testing.T) {
	for name, l := range map[string]*gotd.Live{
		"a bot":    {Bots: map[engine.Account]gotd.BotAccount{t1: {}}},
		"in place": {Sources: map[engine.Account]gotd.AuthSource{t1: {StringFile: "x"}}},
	} {
		if _, err := l.SubmitPhone(ctx, t1, "+442079460000"); !errors.Is(err, engine.ErrRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
