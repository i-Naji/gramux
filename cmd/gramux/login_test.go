package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/transport/httpapi"
)

// safeBuffer is written by the login loop and read by the test.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type loginRig struct {
	inst *instance
	opts loginOptions
	out  *safeBuffer
	done chan error
}

var fixtureAccount = engine.Account{Tenant: "T1", User: "U1"}

// startLogin runs the login command against an instance on the fixture whose
// account is signed out.
func startLogin(t *testing.T, edit func(*loginRig)) *loginRig {
	t.Helper()
	path, token := writeConfig(t, config.EngineFixture)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(inst.handler)
	t.Cleanup(func() { srv.Close(); inst.close() })
	inst.fixture.Disconnect(fixtureAccount)
	r := &loginRig{inst: inst, out: &safeBuffer{}, done: make(chan error, 1)}
	r.opts = loginOptions{
		URL: srv.URL, Account: "U1", Token: token, Poll: 2 * time.Millisecond, Out: r.out,
		Password: func() (string, error) { return "", errors.New("no password was expected") },
	}
	if edit != nil {
		edit(r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	go func() { r.done <- login(ctx, r.opts) }()
	return r
}

func (r *loginRig) waitFor(t *testing.T, text string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if strings.Contains(r.out.String(), text) {
			return
		}
	}
	t.Fatalf("the command never printed %q:\n%s", text, r.out.String())
}

func TestTheLoginCommand(t *testing.T) {
	t.Run("by a scan", func(t *testing.T) {
		r := startLogin(t, nil)
		r.waitFor(t, "Link Desktop Device")
		if out := r.out.String(); !strings.Contains(out, "█") && !strings.Contains(out, "▀") {
			t.Fatalf("no QR code in the output:\n%s", out)
		}
		r.inst.fixture.Scan(fixtureAccount)
		if err := <-r.done; err != nil {
			t.Fatalf("login: %v\n%s", err, r.out.String())
		}
		out := r.out.String()
		if !strings.Contains(out, "U1 is connected") {
			t.Errorf("no confirmation:\n%s", out)
		}
		// The link is a credential while it is valid: it is drawn, not printed.
		if strings.Contains(out, "tg://login") {
			t.Errorf("the login link was printed as text")
		}
	})
	t.Run("with a password", func(t *testing.T) {
		asked := 0
		r := startLogin(t, func(r *loginRig) {
			r.inst.fixture.Passwords = map[engine.Account]string{fixtureAccount: "correct horse"}
			r.opts.Password = func() (string, error) {
				asked++
				if asked == 1 {
					return "wrong", nil
				}
				return "correct horse", nil
			}
		})
		r.waitFor(t, "Link Desktop Device")
		r.inst.fixture.Scan(fixtureAccount)
		if err := <-r.done; err != nil {
			t.Fatalf("login: %v\n%s", err, r.out.String())
		}
		out := r.out.String()
		if asked != 2 || !strings.Contains(out, "not the right password") || !strings.Contains(out, "U1 is connected") {
			t.Errorf("asked %d times:\n%s", asked, out)
		}
		if strings.Contains(out, "correct horse") {
			t.Error("the password was printed")
		}
	})
	t.Run("already connected", func(t *testing.T) {
		r := startLogin(t, func(r *loginRig) { r.inst.fixture.Connect(fixtureAccount) })
		if err := <-r.done; err != nil {
			t.Fatal(err)
		}
		if out := r.out.String(); !strings.Contains(out, "U1 is connected") || strings.Contains(out, "Link Desktop Device") {
			t.Errorf("output:\n%s", out)
		}
	})
}

func TestTheLoginCommandReportsARefusedToken(t *testing.T) {
	r := startLogin(t, func(r *loginRig) { r.opts.Token = "wrong" })
	if err := <-r.done; err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Errorf("login with a wrong token: %v", err)
	}
}

func TestANewAccountSignsInWithItsLocalOwnerOnly(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--config", w.cfg, "--fixture", "--non-interactive")
	cfg := w.load()
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	srv := httptest.NewServer(inst.handler)
	defer srv.Close()
	c, out := w.cli("", true)
	w.env["GRAMUX_TOKEN"] = "unrelated"
	account := cfg.AccountList[0]
	if err := c.ownerLogin(t.Context(), cfg, w.cfg, "owner", account, srv.URL, false); err != nil {
		t.Fatal(err)
	}
	contains(t, out.String(), "U1 is connected")
	account.Tenant = "other"
	if err := c.ownerLogin(t.Context(), cfg, w.cfg, "owner", account, srv.URL, false); err == nil {
		t.Fatal("used a different tenant's credentials")
	}
}

// Signing in as someone else is refused, and the owner is told what to do.
func TestALoginAsAnotherUserSaysHowToGiveTheAccountAway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p := app.Explain(&engine.OtherUser{Account: engine.Account{Tenant: "T1", User: "U1"}, Was: 5, Is: 6})
		w.WriteHeader(httpapi.Status(p.Code))
		_ = json.NewEncoder(w).Encode(map[string]any{"error": p})
	}))
	defer srv.Close()
	err := login(context.Background(), loginOptions{URL: srv.URL, Account: "U1", Token: "t", Poll: time.Millisecond, Out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "409 other_user") || !strings.Contains(err.Error(), "gramux import --force --account U1 --tenant T1") {
		t.Errorf("login: %v", err)
	}
}

// The owner's token and passwords go to no address that others can listen to,
// and the token of a configuration only to its own service.
func TestTheLoginCommandGuardsItsToken(t *testing.T) {
	path, _ := writeConfig(t, config.EngineFixture)
	for address, want := range map[string]string{
		"http://192.0.2.7:8787": "unencrypted",
		"http://example.com":    "unencrypted",
		"example.com":           "not an address",
		"ftp://127.0.0.1":       "not an address",
		"https://example.com":   "needs an owner token",
		"http://127.0.0.1:1":    "needs an owner token",
		"http://localhost:1":    "needs an owner token",
	} {
		err := run(t.Context(), []string{"login", "--config", path, "--account", "U1", "--url", address}, &bytes.Buffer{}, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", address, err, want)
		}
	}
}

// answers gives the login its answers in turn and notes the questions.
func (r *loginRig) answers(t *testing.T, all ...string) *[]string {
	asked := new([]string)
	r.opts.Phone = true
	r.opts.Ask = func(q string, hidden bool) (string, error) {
		if hidden != strings.HasPrefix(q, "Code") {
			t.Errorf("%q hidden: %v", q, hidden)
		}
		if len(all) == 0 {
			return "", errors.New("one question too many: " + q)
		}
		*asked = append(*asked, q)
		a := all[0]
		all = all[1:]
		return a, nil
	}
	return asked
}

func TestLoginByPhoneNumber(t *testing.T) {
	var asked *[]string
	r := startLogin(t, func(r *loginRig) {
		r.inst.fixture.Passwords = map[engine.Account]string{fixtureAccount: "secret"}
		asked = r.answers(t, "+44 20 7946 0000", "54321", "", fake.LoginCode)
		r.opts.Password = func() (string, error) { return "secret", nil }
	})
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("%v\n%s", err, r.out)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no end\n%s", r.out)
	}
	out := r.out.String()
	contains(t, out, "to your Telegram app", "It has 5 characters", "not the right code", "by SMS", "two-step verification", "U1 is connected.")
	if len(*asked) != 4 {
		t.Errorf("asked %q", *asked)
	}
	for _, secret := range []string{"7946", fake.LoginCode, "54321", "secret"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q is in the output:\n%s", secret, out)
		}
	}
}

func TestLoginByPhoneNumberOfAConnectedAccountAsksNothing(t *testing.T) {
	r := startLogin(t, func(r *loginRig) {
		r.answers(t)
		r.inst.fixture.Connect(fixtureAccount)
	})
	if err := <-r.done; err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	contains(t, r.out.String(), "U1 is connected.")
}

func TestThePhoneNumberNeedsATerminal(t *testing.T) {
	w, _ := atWork(t)
	for _, args := range [][]string{{"login", "main", "--phone"}, {"login", "main", "--phone", "--repair"}} {
		if out, err := w.run(append(args, "--config", w.cfg)...); err == nil || !strings.Contains(err.Error(), "--phone") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
}
