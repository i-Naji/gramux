package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/diag"
)

// TestTheRealServiceManager installs a service of its own name with the launchd,
// systemd or Task Scheduler of this machine, and takes it away again. It runs
// only when GRAMUX_TEST_SERVICE names a built gramux; see docs/development.md.
func TestTheRealServiceManager(t *testing.T) {
	exe := os.Getenv("GRAMUX_TEST_SERVICE")
	if exe == "" {
		t.Skip("GRAMUX_TEST_SERVICE is not set")
	}
	const label = "gramux-selftest"
	w := newWorld(t)
	// Letters that no old code page has, a percent sign and a space.
	dir := filepath.Join(w.home, "پوشه 100%")
	w.cfg = filepath.Join(dir, "config.json")
	addr := freeAddr(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", addr)
	var m serviceManager
	switch runtime.GOOS {
	case "darwin":
		m = launchdManager{label: label, home: dir}
	case "linux":
		m = systemdManager{unit: label}
	case "windows":
		m = taskManager{task: label, dir: filepath.Join(dir, "service")}
	default:
		t.Skip("no service manager")
	}
	run := func(args ...string) string {
		t.Helper()
		c, out := w.cli("", false)
		c.exe = func() (string, error) { return exe, nil }
		c.runner = clients.System()
		c.services = func() (serviceManager, error) { return m, nil }
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := c.run(ctx, args); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out.String()
	}
	do := func(args ...string) string { t.Helper(); return run(append([]string{"service"}, args...)...) }
	base := diag.BaseURL(addr)
	answers := func(what string, want bool) {
		t.Helper()
		var last string
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			r := diag.Probe(context.Background(), base, "/readyz", time.Second)
			if last = r.Detail; (r.Status == diag.OK) == want {
				return
			}
		}
		log := ""
		if p := m.logPath(); p != "" {
			raw, _ := os.ReadFile(p)
			more, _ := os.ReadFile(p + ".start")
			log = string(raw) + string(more)
		}
		t.Fatalf("%s: answers should be %v: %s\n%s", what, want, last, log)
	}
	t.Cleanup(func() {
		c, _ := w.cli("", false)
		c.runner = clients.System()
		_ = m.unload(context.Background(), c)
		if unit, err := m.path(); err == nil {
			_ = os.Remove(unit)
		}
		_ = m.forget(context.Background(), c)
	})

	contains(t, do("install", "--config", w.cfg), "installed gramux", "ready:")
	answers("installed", true)
	do("status")
	// Over itself, twice: the old one has to be gone first.
	do("install", "--config", w.cfg)
	do("install", "--config", w.cfg)
	answers("installed again", true)
	do("restart")
	answers("restarted", true)
	do("stop")
	answers("stopped", false)
	do("restart") // starts one that is stopped
	answers("restarted after a stop", true)
	do("stop")
	do("start")
	answers("started", true)

	// An account is removed while it runs: it has the locks until it is gone.
	run("account", "add", "second", "--config", w.cfg)
	do("restart")
	contains(t, run("account", "remove", "second", "--yes", "--config", w.cfg), "Removed", "The background service runs again.")
	answers("without the account", true)

	// Killed, it comes back by itself.
	pid := serverOf(w.load().Database)
	if pid == 0 {
		t.Fatal("no process holds the database")
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		if now := serverOf(w.load().Database); now != 0 && now != pid {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("it did not come back after a kill (pid %d)", pid)
		}
	}
	answers("after a kill", true)
	if p := m.logPath(); p != "" && !strings.Contains(fileText(t, p), "msg=serving") {
		t.Errorf("its log is not in %s", p)
	}

	do("uninstall")
	answers("uninstalled", false)
	if unit, _ := m.path(); unit != "" {
		if _, err := os.Stat(unit); !os.IsNotExist(err) {
			t.Errorf("the unit is still there: %v", err)
		}
	}
	do("uninstall") // nothing there is no error
}
