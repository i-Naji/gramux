package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeService stands for launchd, systemd or the Task Scheduler: loading it
// starts something that answers at listen, unless it is broken.
type fakeService struct {
	dir, listen string
	broken      bool
	up          bool
	onLoad      func()
	stops       int
	did         []string     // what control was asked, but status
	answer      http.Handler // what the service answers, nothing by default
	forgot      int
	plan        servicePlan
	hold        func() (func(), error) // takes the locks that the real one has
	free        func()
	srv         *http.Server
	ln          net.Listener
}

func (f *fakeService) path() (string, error) { return filepath.Join(f.dir, "gramux.unit"), nil }
func (f *fakeService) render(p servicePlan) []byte {
	f.plan = p
	return []byte(unitMark + "\n" + f.names(p.Config))
}
func (f *fakeService) logPath() string                      { return "" }
func (f *fakeService) logHint() string                      { return "the fake log" }
func (f *fakeService) names(config string) string           { return "config=" + config + ";" }
func (f *fakeService) conflict(context.Context, *cli) error { return nil }
func (f *fakeService) running(context.Context, *cli) bool   { return f.up }
func (f *fakeService) forget(context.Context, *cli) error   { f.forgot++; return nil }
func (f *fakeService) control(ctx context.Context, c *cli, action string) error {
	if action != "status" {
		f.stops++
		f.did = append(f.did, action)
	}
	switch action {
	case "stop":
		return f.unload(ctx, c)
	case "start":
		return f.load(ctx, c, "")
	}
	return nil
}

func (f *fakeService) load(ctx context.Context, _ *cli, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.up = true
	if f.onLoad != nil {
		f.onLoad()
	}
	if f.hold != nil {
		free, err := f.hold()
		if err != nil {
			return err
		}
		f.free = free
	}
	if f.broken {
		return nil
	}
	ln, err := net.Listen("tcp", f.listen)
	if err != nil {
		return err
	}
	// A test can change the answer while this runs.
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.answer != nil {
			f.answer.ServeHTTP(w, r)
		}
	})}
	f.srv, f.ln = srv, ln
	go func() { _ = srv.Serve(ln) }()
	return nil
}

func (f *fakeService) unload(ctx context.Context, _ *cli) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.up = false
	if f.free != nil {
		f.free()
		f.free = nil
	}
	if f.srv != nil {
		_ = f.srv.Close()
		_ = f.ln.Close() // also when Serve has not begun
		f.srv = nil
	}
	return nil
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func sessionStringFile(t *testing.T, w *world) string {
	t.Helper()
	p := filepath.Join(w.home, "session.txt")
	if err := os.WriteFile(p, []byte("1BQANOTAREALSESSION\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSetupInstallsTheServiceWithTheSavedCredentials(t *testing.T) {
	w := newWorld(t)
	addr := freeAddr(t)
	svc := &fakeService{dir: t.TempDir(), listen: addr}
	t.Cleanup(func() { _ = svc.unload(context.Background(), nil) })
	w.env["TELEGRAM_API_ID"] = "777"
	w.env["TELEGRAM_API_HASH"] = testAPIHash
	c, out := w.cli("", false)
	c.services = func() (serviceManager, error) { return svc, nil }
	err := c.run(t.Context(), []string{"setup", "--live", "--non-interactive", "--config", w.cfg, "--listen", addr,
		"--account", "main", "--session-file", sessionStringFile(t, w), "--chats", "me", "--service"})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out.String(), "installed gramux: it runs now and at every login", "ready:", "running in the background")
	if strings.Contains(out.String(), "start the service and keep it running") {
		t.Fatal("setup still tells the user to run gramux serve")
	}
	// The ID and the file of the hash are the configuration's, so the unit does
	// not pin them.
	if svc.plan.APIID != "" || svc.plan.HashFile != "" || svc.plan.Config != w.cfg {
		t.Fatalf("plan %+v", svc.plan)
	}
}

func TestServiceInstallNeedsNoEnvironmentOnceSetupSavedTheCredentials(t *testing.T) {
	w := newWorld(t)
	addr := freeAddr(t)
	w.env["TELEGRAM_API_ID"] = "777"
	w.env["TELEGRAM_API_HASH"] = testAPIHash
	w.must("setup", "--live", "--non-interactive", "--config", w.cfg, "--listen", addr, "--account", "main", "--session-file", sessionStringFile(t, w), "--chats", "me")
	delete(w.env, "TELEGRAM_API_ID")
	delete(w.env, "TELEGRAM_API_HASH")

	svc := &fakeService{dir: t.TempDir(), listen: addr}
	t.Cleanup(func() { _ = svc.unload(context.Background(), nil) })
	c, out := w.cli("", false)
	c.services = func() (serviceManager, error) { return svc, nil }
	if err := c.run(t.Context(), []string{"service", "install", "--config", w.cfg}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if svc.plan.APIID != "" || svc.plan.HashFile != "" {
		t.Fatalf("plan %+v", svc.plan)
	}

	// A service that never answers is reported, with where to look.
	broken := &fakeService{dir: t.TempDir(), listen: freeAddr(t), broken: true}
	old := serviceReadyWait
	serviceReadyWait = 300 * time.Millisecond
	t.Cleanup(func() { serviceReadyWait = old })
	_ = svc.unload(context.Background(), nil)
	c, out = w.cli("", false)
	c.services = func() (serviceManager, error) { return broken, nil }
	err := c.run(t.Context(), []string{"service", "install", "--config", w.cfg})
	if err == nil || !strings.Contains(err.Error(), "does not answer") || !strings.Contains(err.Error(), "the fake log") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func shortWait(t *testing.T) {
	old := serviceReadyWait
	serviceReadyWait = 300 * time.Millisecond
	t.Cleanup(func() { serviceReadyWait = old })
}

// installed is a live configuration and a service with a unit already there.
func installed(t *testing.T, unit string) (*world, *fakeService, string) {
	t.Helper()
	w := newWorld(t)
	addr := freeAddr(t)
	w.env["TELEGRAM_API_ID"], w.env["TELEGRAM_API_HASH"] = "777", testAPIHash
	w.must("setup", "--live", "--non-interactive", "--config", w.cfg, "--listen", addr, "--account", "main", "--session-file", sessionStringFile(t, w), "--chats", "me")
	svc := &fakeService{dir: t.TempDir(), listen: addr}
	t.Cleanup(func() { _ = svc.unload(context.Background(), nil) })
	file, _ := svc.path()
	if unit != "" {
		if err := os.WriteFile(file, []byte(unit), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return w, svc, file
}

func (w *world) service(ctx context.Context, svc serviceManager, args ...string) (string, error) {
	c, out := w.cli("", false)
	c.services = func() (serviceManager, error) { return svc, nil }
	err := c.run(ctx, append([]string{"service"}, args...))
	return out.String(), err
}

func TestAFailedReinstallBringsThePreviousServiceBack(t *testing.T) {
	previous := unitMark + "\nprevious\n"
	for name, up := range map[string]bool{"running": true, "stopped": false} {
		t.Run(name, func(t *testing.T) {
			w, svc, unit := installed(t, previous)
			shortWait(t)
			svc.broken, svc.up = true, up
			newer := "fedcba9876543210fedcba9876543210"
			w.env["TELEGRAM_API_HASH"] = newer
			hashes := []string{}
			svc.onLoad = func() {
				hashes = append(hashes, strings.TrimSpace(fileText(t, filepath.Join(filepath.Dir(w.cfg), "api_hash"))))
			}
			out, err := w.service(t.Context(), svc, "install", "--config", w.cfg)
			if !slices.Equal(hashes, []string{newer, testAPIHash}) {
				t.Errorf("each service started with the hash %q", hashes)
			}
			want := "the previous service runs again"
			if !up {
				want = "stopped as it was"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if got := fileText(t, unit); got != previous || svc.up != up {
				t.Fatalf("after the failed install: unit %q, running %v", got, svc.up)
			}
			if got := fileText(t, filepath.Join(filepath.Dir(w.cfg), "api_hash")); strings.TrimSpace(got) != testAPIHash {
				t.Errorf("the hash of the previous service was not put back: %q", got)
			}
		})
	}
}

// A service that is put back but does not answer is not said to run.
func TestAPreviousServiceThatDoesNotAnswerIsNotSaidToRun(t *testing.T) {
	w, svc, _ := installed(t, "")
	unit, _ := svc.path()
	if err := os.WriteFile(unit, svc.render(servicePlan{Config: w.cfg}), 0o644); err != nil {
		t.Fatal(err)
	}
	shortWait(t)
	svc.broken, svc.up = true, true
	if _, err := w.service(t.Context(), svc, "install", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "does not answer either") {
		t.Fatalf("err = %v", err)
	}
}

// Ctrl-C while install waits leaves no service running without its unit.
func TestCtrlCDuringInstallTakesTheNewServiceAway(t *testing.T) {
	w, svc, unit := installed(t, "")
	svc.broken = true
	ctx, cancel := context.WithCancel(t.Context())
	svc.onLoad = cancel
	if _, err := w.service(ctx, svc, "install", "--config", w.cfg); err == nil {
		t.Fatal("a cancelled install succeeded")
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) || svc.up || svc.forgot == 0 {
		t.Fatalf("left behind: unit %v, running %v", err, svc.up)
	}
}

func TestAServiceSomebodyElseMadeStaysAsItIs(t *testing.T) {
	const byHand = "[Service]\nExecStart=/opt/mine\n"
	w, svc, unit := installed(t, byHand)
	svc.up = true
	for _, args := range [][]string{{"install", "--config", w.cfg}, {"uninstall"}, {"stop"}, {"restart"}, {"start"}} {
		if _, err := w.service(t.Context(), svc, args...); err == nil || !strings.Contains(err.Error(), "not written by gramux") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if fileText(t, unit) != byHand || !svc.up || svc.stops != 0 {
		t.Error("the service made by hand was changed")
	}
}

// Another configuration's service is not the one to restart for this one.
func TestRestartAdviceIsForTheServiceOfThatConfiguration(t *testing.T) {
	w, svc, _ := installed(t, "")
	c, _ := w.cli("", false)
	c.services = func() (serviceManager, error) { return svc, nil }
	if got := c.restartHow(w.cfg); got != "Restart gramux serve" {
		t.Errorf("nothing installed: %s", got)
	}
	if _, err := w.service(t.Context(), svc, "install", "--config", w.cfg); err != nil {
		t.Fatal(err)
	}
	if a, b := c.restartHow(w.cfg), c.restartHow(w.cfg+"2"); a != "Run gramux service restart" || b != "Restart gramux serve" {
		t.Errorf("its own: %s; another: %s", a, b)
	}
}

func TestSetupWithoutATerminalLeavesTheQRCodeForLater(t *testing.T) {
	w := newWorld(t)
	addr := freeAddr(t)
	svc := &fakeService{dir: t.TempDir(), listen: addr}
	t.Cleanup(func() { _ = svc.unload(context.Background(), nil) })
	w.env["TELEGRAM_API_ID"] = "777"
	w.env["TELEGRAM_API_HASH"] = testAPIHash
	c, out := w.cli("", false)
	c.services = func() (serviceManager, error) { return svc, nil }
	done := make(chan error, 1)
	go func() {
		done <- c.run(t.Context(), []string{"setup", "--live", "--non-interactive", "--config", w.cfg, "--listen", addr,
			"--account", "main", "--qr", "--chats", "me", "--service"})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("setup without a terminal waited for a QR code")
	}
	contains(t, out.String(), "Connect main: gramux login main", "running in the background")
}
