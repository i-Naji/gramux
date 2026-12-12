package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

// answers is what the running service says to a token.
func (w *world) answers(token string) int {
	w.t.Helper()
	req, _ := http.NewRequest("POST", "http://"+w.load().Listen+"/mcp?tools=all", strings.NewReader(listTools))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func (w *world) secret(name string) string {
	w.t.Helper()
	token, err := configfile.ReadToken(w.tokenFile(name))
	if err != nil {
		w.t.Fatal(err)
	}
	return token
}

func TestAnAccessCommandTakesEffectAtOnce(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	w.daemon(t)

	out := w.must("access", "add", "reader", "--config", w.cfg, "--account", "U1", "--chats", "user:1")
	contains(t, out, "takes effect now")
	first := w.secret("reader")
	if got := w.answers(first); got != 200 {
		t.Errorf("a new access: %d", got)
	}
	out = w.must("access", "add", "reader", "--config", w.cfg, "--account", "U1", "--chats", "user:1", "--rotate")
	contains(t, out, "takes effect now")
	second := w.secret("reader")
	if a, b := w.answers(first), w.answers(second); a != 401 || b != 200 {
		t.Errorf("after --rotate the old token gets %d, the new one %d", a, b)
	}
	contains(t, w.must("access", "revoke", "reader", "--config", w.cfg), "takes effect now")
	if got := w.answers(second); got != 401 {
		t.Errorf("a revoked token: %d", got)
	}

	// What else changed in the file does not count yet, and is named.
	raw, err := os.ReadFile(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.cfg, []byte(strings.Replace(string(raw), "{", `{"audit_retention_days": 7,`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	contains(t, w.must("access", "add", "reader", "--config", w.cfg, "--account", "U1", "--chats", "user:1"), "takes effect now", "audit_retention_days", "Restart")

	// Without an owner's token nobody can tell the service. The command says
	// that the old access still works.
	for _, tok := range w.load().Tokens {
		if access.IsOwner(tok) {
			if err := os.Remove(w.tokenFile(tok.Name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	third := w.secret("reader")
	out = w.must("access", "revoke", "reader", "--config", w.cfg)
	if contains(t, out, "still", "SIGHUP"); strings.Contains(out, "takes effect now") || w.answers(third) != 200 {
		t.Errorf("without a reload:\n%s", out)
	}
}

// The owner's own access can be revoked too, and is told with itself.
func TestAnOwnerAccessIsRevokedAtOnce(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	w.daemon(t)
	token := w.secret("owner")
	contains(t, w.must("access", "revoke", "owner", "--force", "--config", w.cfg), "takes effect now")
	if got := w.answers(token); got != 401 {
		t.Errorf("it: %d", got)
	}
}

// A service on the address can be one of another configuration.
func TestAServiceOfAnotherConfigurationIsNotTakenForThisOne(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	w.daemon(t)
	raw, err := os.ReadFile(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := newWorld(t)
	if err := os.MkdirAll(configfile.TokenDir(other.cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other.cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other.tokenFile("owner"), []byte(w.secret("owner")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := other.must("access", "add", "reader", "--config", other.cfg, "--account", "U1", "--chats", "user:1")
	if strings.Contains(out, "takes effect now") || !strings.Contains(out, w.cfg) {
		t.Errorf("another service read its own file:\n%s", out)
	}
}

// What cannot be revoked is found out before the registration is gone.
func TestMcpRemoveLooksTheAccessUpFirst(t *testing.T) {
	w := newWorld(t)
	state := w.fakeClient("claude")
	w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--live", "--config", w.cfg, "--account", "main", "--qr", "--chats", "user:1")
	w.must("account", "add", "guest", "--config", w.cfg, "--tenant", "work", "--qr")
	w.must("access", "add", "claude", "--config", w.cfg, "--account", "main", "--chats", "user:1")
	w.must("mcp", "add", "claude", "--config", w.cfg)
	raw, err := os.ReadFile(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(raw), `"tokens": [`, `"tokens": [
    {"name": "claude", "sha256": "`+config.Hash("gmx_other")+`", "tenant": "work", "accounts": ["guest"], "scopes": ["chats"]},`, 1)
	if err := os.WriteFile(w.cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	there := func() bool {
		_, _, ok := registered(t, state, "telegram")
		return ok
	}
	if !there() {
		t.Fatal("no registration to begin with")
	}
	for _, args := range [][]string{
		{"mcp", "remove", "claude", "--revoke"},
		{"mcp", "remove", "claude", "--revoke", "--access", "nobody"},
		{"mcp", "remove", "claude", "--revoke", "--tenant", "nowhere"},
	} {
		if out, err := w.run(append(args, "--config", w.cfg)...); err == nil || !there() {
			t.Errorf("%v: %v, and the registration is gone: %v\n%s", args, err, !there(), out)
		}
	}
	w.must("mcp", "remove", "claude", "--config", w.cfg, "--revoke", "--tenant", "home")
	left := w.load().Tokens
	for _, tok := range left {
		if tok.Name == "claude" && tok.Tenant == "home" {
			t.Error("home's access is still there")
		}
	}
	if there() {
		t.Error("the registration is still there")
	}
}

func TestAnImportTakesNoLeftoverArguments(t *testing.T) {
	path, file, count := replaced(t)
	before, _ := os.ReadFile(file)
	for _, args := range [][]string{{"--force", "session.txt"}, {"--force", "--", "--session-file", "x"}} {
		if err := run(t.Context(), append([]string{"import", "--config", path, "--account", "U1"}, args...), &strings.Builder{}, func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "unexpected") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) || count("job") != 1 {
		t.Error("something changed")
	}
}

func TestARepeatedForcedImportSetsTheSessionAsideOnce(t *testing.T) {
	path, file, _ := replaced(t)
	database := filepath.Join(filepath.Dir(path), "service.db")
	for _, f := range []string{database, database + "-wal", database + "-shm"} {
		_ = os.Remove(f)
	}
	sqlitetest.Old{Version: 2}.Write(t, database) // it cannot be cleared
	force := []string{"import", "--config", path, "--account", "U1", "--force"}
	for range 2 {
		err := run(t.Context(), force, &strings.Builder{}, func(string) string { return "" })
		made := asides(t, file)
		if len(made) != 1 || err == nil {
			t.Fatalf("%d copies: %v", len(made), err)
		}
		for name := range made {
			if !strings.Contains(err.Error(), filepath.Base(name)) {
				t.Errorf("%s is not named: %v", name, err)
			}
		}
	}
}

func TestAnImportNeedsAPlaceForSessions(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	if w.load().Sessions != "" {
		t.Fatal("the fixture's configuration has sessions")
	}
	here := t.TempDir()
	source := secretFile(t, telethonString(t, 3))
	t.Chdir(here)
	for _, args := range [][]string{{"--session-file", source}, {"--force"}} {
		if _, err := w.run(append([]string{"import", "--config", w.cfg, "--account", "U1"}, args...)...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if entries, _ := os.ReadDir(here); len(entries) != 0 {
		t.Errorf("it wrote %v where it was started", entries)
	}
}

func TestABackupTellsOfUnfinishedOnes(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	if err := os.MkdirAll(filepath.Dir(w.load().Database), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = testkit.DBAt(t, w.load().Database).Close()
	dir := t.TempDir()
	old := filepath.Join(dir, "gramux-yesterday.db.1234567.partial")
	for _, f := range []string{old, filepath.Join(dir, "thesis.partial")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := w.must("backup", filepath.Join(dir, "gramux-today.db"), "--config", w.cfg)
	if contains(t, out, old); strings.Contains(out, "thesis") {
		t.Errorf("it names a stranger's file:\n%s", out)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("it was deleted: %v", err)
	}
}
