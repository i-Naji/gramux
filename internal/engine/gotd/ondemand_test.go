package gotd_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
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

func telethon(key byte) string {
	var b bytes.Buffer
	b.WriteByte(2)
	b.Write([]byte{149, 154, 167, 51})
	_ = binary.Write(&b, binary.BigEndian, uint16(443))
	b.Write(bytes.Repeat([]byte{key}, 256))
	return "1" + base64.URLEncoding.EncodeToString(b.Bytes())
}

// An authorization used in place is read from its source on every
// connection and never written back.
func TestASessionStringIsUsedInPlaceAndNeverWritten(t *testing.T) {
	file := filepath.Join(t.TempDir(), "session.txt")
	if err := os.WriteFile(file, []byte(telethon(5)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(file)
	src := gotd.AuthSource{StringFile: file}
	st, err := src.Storage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := st.LoadSession(ctx)
	if err != nil || !bytes.Contains(raw, []byte("AuthKey")) {
		t.Fatalf("the storage holds %q, %v", raw, err)
	}
	// What the client writes back stays in memory.
	if err := st.StoreSession(ctx, []byte(`{"Version":1,"Data":{"DC":4}}`)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(file)
	if !bytes.Equal(before, after) {
		t.Error("the session string file was changed")
	}
	if got, _ := st.LoadSession(ctx); !bytes.Contains(got, []byte(`"DC":4`)) {
		t.Errorf("a write is not kept for the connection: %s", got)
	}
	if src.Describe() != "a session string" {
		t.Errorf("described as %q", src.Describe())
	}
	for name, bad := range map[string]gotd.AuthSource{
		"a string that is no session": {StringFile: writeTemp(t, "hello")},
		"a folder that is no tdata":   {TData: t.TempDir()},
		"nothing named":               {},
		"both kinds named":            {TData: t.TempDir(), StringFile: writeTemp(t, telethon(5))},
	} {
		if _, err := bad.Storage(ctx); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func writeTemp(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// An account that uses another app's authorization is not signed in here:
// a QR login would replace nothing and be lost.
func TestAnAccountUsingAnAuthorizationInPlaceIsNotSignedInHere(t *testing.T) {
	r, _ := onDemand(t, time.Minute)
	r.live.Sources = map[engine.Account]gotd.AuthSource{t1: {StringFile: "/nowhere"}}
	if _, err := r.live.StartLogin(ctx, t1); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a login for an account using a session string: %v", err)
	}
}
