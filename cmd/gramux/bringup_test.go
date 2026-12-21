package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
)

// atWork is a live configuration whose background service runs. Its answer to
// a login is that the account is connected.
func atWork(t *testing.T) (*world, *fakeService) {
	t.Helper()
	w, svc, unit := installed(t, "")
	file, err := filepath.Abs(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, svc.render(servicePlan{Config: file}), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.answer = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") && r.Header.Get("Authorization") != "" {
			fmt.Fprint(rw, `{"state":"authorized"}`)
		}
	})
	svc.hold = func() (func(), error) { return claim(context.Background(), w.load(), nil) }
	if err := svc.load(t.Context(), nil, ""); err != nil {
		t.Fatal(err)
	}
	return w, svc
}

func (w *world) with(svc serviceManager, input string, interactive bool, args ...string) (string, error) {
	c, out := w.cli(input, interactive)
	c.services = func() (serviceManager, error) { return svc, nil }
	err := c.run(w.t.Context(), append(args, "--config", w.cfg))
	return out.String(), err
}

func TestAnAccountIsAddedAndSignedInAtOnce(t *testing.T) {
	w, svc := atWork(t)
	// QR, and yes to the restart.
	out, err := w.with(svc, "1\n\n", true, "account", "add", "second")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "How do you want to sign in?", "Restart Gramux now and sign in", "second is connected.", "gramux access add NAME --account second")
	if !slices.Equal(svc.did, []string{"restart"}) {
		t.Errorf("the service was asked to %v", svc.did)
	}
	// Whoever says no is told how to go on.
	out, err = w.with(svc, "n\n", true, "account", "add", "third", "--qr")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Later: gramux service restart, then gramux login third")
	// A script changes nothing that runs.
	out, err = w.with(svc, "", false, "account", "add", "fourth", "--qr")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Run gramux service restart to connect it", "gramux login fourth")
	if len(svc.did) != 1 {
		t.Errorf("the service was asked to %v", svc.did)
	}
	_ = svc.unload(context.Background(), nil)
	out, _ = w.with(svc, "", false, "account", "add", "fifth", "--qr")
	contains(t, out, "Start Gramux to connect it: gramux service start")
}

func TestAnAccountIsRemovedWhileTheBackgroundServiceRuns(t *testing.T) {
	w, svc := atWork(t)
	if out, err := w.with(svc, "", false, "account", "add", "second", "--qr"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := w.with(svc, "", false, "account", "remove", "second", "--dry-run")
	if err != nil || len(svc.did) != 0 {
		t.Fatalf("a preview: %v, %v\n%s", err, svc.did, out)
	}
	contains(t, out, "Stop the background service for this")
	svc.onLoad = func() { // as it starts, the account is gone
		if slices.ContainsFunc(w.load().AccountList, func(a config.Account) bool { return a.ID == "second" }) {
			t.Error("the service started with the account")
		}
	}
	out, err = w.with(svc, "", false, "account", "remove", "second", "--yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Removed", "The background service runs again.")
	if !slices.Equal(svc.did, []string{"stop", "start"}) || !svc.up {
		t.Errorf("the service was asked to %v", svc.did)
	}
	// It runs again also after a removal that failed.
	if out, err := w.with(svc, "", false, "account", "add", "third", "--qr"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	svc.did, svc.onLoad = nil, nil
	files := filepath.Join(w.load().FilesDir(), "home", "third", "managed")
	if err := os.MkdirAll(filepath.Dir(files), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files, nil, 0o600); err != nil { // no folder
		t.Fatal(err)
	}
	if _, err := w.with(svc, "", false, "account", "remove", "third", "--yes"); err == nil {
		t.Skip("the removal did not fail")
	}
	if len(svc.did) > 0 && (!slices.Equal(svc.did, []string{"stop", "start"}) || !svc.up) {
		t.Errorf("after a failed removal the service was asked to %v", svc.did)
	}
}

func TestLoginFindsTheAccountItself(t *testing.T) {
	w, svc := atWork(t)
	// The only account uses a session in place.
	if _, err := w.with(svc, "", false, "login"); err == nil || !strings.Contains(err.Error(), "no account of this configuration signs in here") {
		t.Errorf("%v", err)
	}
	for _, id := range []string{"second", "third"} {
		if out, err := w.with(svc, "", false, "account", "add", id, "--qr"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		out, err := w.with(svc, "", false, "login")
		if id == "second" {
			if err != nil || !strings.Contains(out, "second is connected.") {
				t.Errorf("%v\n%s", err, out)
			}
		} else if err == nil || !strings.Contains(err.Error(), "gramux login second, or gramux login third") {
			t.Errorf("with two: %v", err)
		}
	}
	if out, err := w.with(svc, "", false, "login", "third"); err != nil || !strings.Contains(out, "third is connected.") {
		t.Errorf("%v\n%s", err, out)
	}
	_ = svc.unload(context.Background(), nil)
	if _, err := w.with(svc, "", false, "login", "third"); err == nil || !strings.Contains(err.Error(), "start Gramux first: gramux service start") {
		t.Errorf("without a service: %v", err)
	}
}

func TestAnAccountIsSignedOut(t *testing.T) {
	w, svc := atWork(t)
	if out, err := w.with(svc, "", false, "account", "add", "second", "--qr"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var asked []string
	refuse := true
	svc.answer = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/logout") {
			asked = append(asked, r.Method+" "+r.URL.Path)
			if refuse {
				rw.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(rw, `{"error":{"code":"unavailable","message":"no answer from Telegram"}}`)
				return
			}
			fmt.Fprint(rw, `{"state":"none","reason":"signed_out"}`)
		}
	})
	// What Telegram did not confirm removes nothing.
	out, err := w.with(svc, "", false, "account", "remove", "second", "--sign-out", "--yes")
	if err == nil || !strings.Contains(err.Error(), "nothing was removed") || len(svc.did) != 0 || len(w.load().AccountList) != 2 {
		t.Fatalf("a sign-out that failed: %v, service %v\n%s", err, svc.did, out)
	}
	refuse = false
	if out, err = w.with(svc, "", false, "logout"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "second is signed out of Telegram", "gramux login second")
	if out, err = w.with(svc, "", false, "account", "remove", "second", "--sign-out", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Signed home/second out at Telegram.", "Removed home/second")
	if want := "POST /admin/accounts/second/logout"; !slices.Equal(asked, []string{want, want, want}) {
		t.Errorf("asked %v", asked)
	}
	if out, err := w.with(svc, "", false, "account", "add", "third", "--qr"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	_ = svc.unload(context.Background(), nil)
	if _, err := w.with(svc, "", false, "account", "remove", "third", "--sign-out", "--yes"); err == nil || !strings.Contains(err.Error(), "gramux logout third") {
		t.Errorf("without the service: %v", err)
	}
	if _, err := w.with(svc, "", false, "account", "remove", "main", "--sign-out", "--yes"); err == nil || !strings.Contains(err.Error(), "another app's login") {
		t.Errorf("a login used in place: %v", err)
	}
}

func TestAnAccountIsAddedByPhoneNumber(t *testing.T) {
	w, svc := atWork(t)
	var bodies []string
	state := `{"state":"none"}`
	svc.answer = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/login") {
			return
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) > 0 {
			bodies = append(bodies, r.URL.Path+" "+string(body))
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/phone"):
			state = `{"state":"code_needed","sent":"app","length":5}`
		case strings.HasSuffix(r.URL.Path, "/code"):
			state = `{"state":"authorized"}`
		}
		fmt.Fprint(rw, state)
	})
	// By phone number, yes to the restart, the number and the code.
	out, err := w.with(svc, "2\n\n+44 20 7946 0000\n12345\n", true, "account", "add", "second")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Phone number (Telegram sends you a code)", "second is connected.")
	want := []string{`/admin/accounts/second/login/phone {"phone":"+44 20 7946 0000"}`, `/admin/accounts/second/login/code {"code":"12345"}`}
	if !slices.Equal(bodies, want) {
		t.Errorf("sent %q", bodies)
	}
	if raw, _ := os.ReadFile(w.cfg); strings.Contains(string(raw), "7946") {
		t.Error("the configuration holds the number")
	}
	out, err = w.with(svc, "n\n", true, "account", "add", "third", "--phone")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "then gramux login third --phone")
}

// An owner's token says whose account it is, so with the same ID in two
// tenants a guess could sign out the wrong one.
func TestAnAccountOfTwoTenantsIsNotGuessed(t *testing.T) {
	w, svc := atWork(t)
	if out, err := w.with(svc, "", false, "account", "add", "main", "--tenant", "work", "--qr"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, args := range [][]string{{"logout", "main"}, {"login", "main"}} {
		if _, err := w.with(svc, "", false, args...); err == nil || !strings.Contains(err.Error(), "several tenants") {
			t.Errorf("%v: %v", args, err)
		}
	}
	cfg := w.load()
	home, work := ownerToken(cfg.File(), cfg, engine.Account{Tenant: "home", User: "main"}), ownerToken(cfg.File(), cfg, engine.Account{Tenant: "work", User: "main"})
	if home == "" || work == "" || home == work {
		t.Errorf("each tenant has an owner: %t %t, same %t", home != "", work != "", home == work)
	}
}

func TestAnAccountHasOneWayToSignIn(t *testing.T) {
	w, svc := atWork(t)
	if _, err := w.with(svc, "", false, "account", "add", "second", "--qr", "--phone"); err == nil || !strings.Contains(err.Error(), "choose one way") {
		t.Errorf("%v", err)
	}
}
