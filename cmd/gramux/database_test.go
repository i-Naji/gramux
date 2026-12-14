package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

// whileServing runs do while the service of a configuration runs, and
// returns what the service logged.
func whileServing(t *testing.T, cfg *config.Config, do func(base string)) string {
	t.Helper()
	var log bytes.Buffer
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	served := false
	err := serve(ctx, cfg, func(string) string { return "" }, slog.New(slog.NewTextHandler(&log, nil)), func(_ context.Context, base string) error {
		served = true
		do(base)
		stop()
		return nil
	})
	if err != nil || !served {
		t.Fatalf("serve: %v\n%s", err, log.String())
	}
	return log.String()
}

// oldWorld is a fixture installation whose database version 2 wrote.
func oldWorld(t *testing.T) (w *world, database string) {
	t.Helper()
	w = newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	database = w.load().Database
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	sqlitetest.Old{Version: 2}.Write(t, database)
	return w, database
}

func dirOf(t *testing.T, path string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.Type().IsRegular() {
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			out[e.Name()] = string(raw)
		}
	}
	return out
}

func equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if got, ok := b[k]; !ok || got != v {
			return false
		}
	}
	return true
}

func TestAuditDoesNotMigrateTheDatabase(t *testing.T) {
	t.Run("closed cleanly", func(t *testing.T) { auditChangesNothing(t, false) })
	t.Run("after a crash", func(t *testing.T) { auditChangesNothing(t, true) })
}

func auditChangesNothing(t *testing.T, crashed bool) {
	w, database := oldWorld(t)
	if crashed {
		sqlitetest.Crash(t, database, `INSERT INTO access_hash VALUES (7, 'user', 7, 7)`)
	}
	before := dirOf(t, database)
	for _, args := range [][]string{
		{"audit"}, {"oauth", "list"}, {"oauth", "revoke", "someone"}, {"backup", filepath.Join(w.home, "copy.db")},
	} {
		out, err := w.run(append(args, "--config", w.cfg)...)
		if err == nil || !strings.Contains(err.Error(), "run gramux migrate") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	for _, args := range [][]string{{"status"}, {"doctor"}} {
		_, _ = w.run(append(args, "--config", w.cfg)...) // they report that nothing serves
	}
	after := dirOf(t, database)
	if crashed {
		delete(after, filepath.Base(database)+"-shm") // the index of the log, which SQLite needs to read it
	}
	if !equal(before, after) {
		t.Errorf("the database folder changed")
	}
	if _, err := os.Stat(filepath.Join(w.home, "copy.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused backup left a file: %v", err)
	}
}

func TestACommandThatLooksDoesNotMakeADatabase(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	database := w.load().Database
	for _, args := range [][]string{
		{"audit"}, {"oauth", "list"}, {"oauth", "revoke", "someone"}, {"backup", filepath.Join(w.home, "copy.db")}, {"migrate"},
	} {
		_, err := w.run(append(args, "--config", w.cfg)...)
		if err == nil || !strings.Contains(err.Error(), "no database at "+database+" yet") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := os.Stat(filepath.Dir(database)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the database's folder: %v", err)
	}
}

func TestMigrateUpgradesAndNamesItsBackup(t *testing.T) {
	w, database := oldWorld(t)
	out := w.must("migrate", "--config", w.cfg)
	backup := regexp.MustCompile(regexp.QuoteMeta(filepath.Base(database)) + `\.v2-[0-9]+`).FindString(out)
	if _, err := os.Stat(filepath.Join(filepath.Dir(database), backup)); backup == "" || err != nil {
		t.Errorf("backup %q, %v\n%s", backup, err, out)
	}
	contains(t, w.must("migrate", "--config", w.cfg), "up to date")
	contains(t, w.must("audit", "--config", w.cfg, "--since", "1970-01-01"), "action of audit")
}

func TestServeUpgradesAfterABackupItLogs(t *testing.T) {
	w, database := oldWorld(t)
	log := whileServing(t, w.load(), func(string) {})
	m := regexp.MustCompile(`database upgraded.*backup="?([^"\n]+\.v2-[0-9]+)`).FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("log:\n%s", log)
	}
	var v int
	if err := sqlitetest.OpenFile(t, m[1]).QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 2 {
		t.Errorf("the backup has version %d, %v", v, err)
	}
	if rows := sqlitetest.Contents(t, testkit.DBAt(t, database).DB); !slices.Contains(rows, "audit.action = action of audit") {
		t.Errorf("the audit log is gone: %q", rows)
	}
	if log := whileServing(t, w.load(), func(string) {}); strings.Contains(log, "upgraded") {
		t.Errorf("the next start upgraded again:\n%s", log)
	}
}

func TestServeDoesNotStartWithoutABackup(t *testing.T) {
	w, database := oldWorld(t)
	raw, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Index(string(raw), "payload_hash of audit") &^ 4095
	copy(raw[page:], bytes.Repeat([]byte{0xff}, 64)) // a damaged page of the audit log
	if err := os.WriteFile(database, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.run("serve", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "so it was not upgraded") {
		t.Errorf("serve: %v", err)
	}
	after := dirOf(t, database)
	delete(after, filepath.Base(database)+".lock")
	if !equal(after, map[string]string{filepath.Base(database): string(raw)}) {
		t.Error("the database folder changed")
	}
}

// One process has the database. What only looks, or revokes a client, works
// beside it.
func TestOneProcessHasTheDatabase(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	cfg := w.load()
	inUse := fmt.Sprintf("in use by process %d", os.Getpid())
	whileServing(t, cfg, func(string) {
		second := *cfg
		second.Listen = freePort(t) // nothing answers there
		link := filepath.Join(w.home, "link.db")
		if err := os.Symlink(cfg.Database, link); err != nil {
			t.Fatal(err)
		}
		for _, database := range []string{cfg.Database, link} {
			second.Database = database
			if err := serve(t.Context(), &second, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil); err == nil || !strings.Contains(err.Error(), inUse) {
				t.Errorf("a second serve on %s: %v", database, err)
			}
		}
		if _, err := w.run("migrate", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), inUse) {
			t.Errorf("migrate: %v", err)
		}
		if _, err := w.run("import", "--config", w.cfg, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 1))); err == nil || !strings.Contains(err.Error(), inUse) {
			t.Errorf("import: %v", err)
		}
		db, err := openDatabase(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`INSERT INTO oauth_client (id, name, redirect_uris, created) VALUES ('c1', 'Claude', '[]', 1)`); err != nil {
			t.Fatal(err)
		}
		contains(t, w.must("oauth", "list", "--config", w.cfg), "c1", "Claude")
		contains(t, w.must("oauth", "revoke", "c1", "--config", w.cfg), "Revoked c1")
		contains(t, w.must("audit", "--config", w.cfg), "No entries.")
	})
	contains(t, w.must("migrate", "--config", w.cfg), "up to date")
}

// A session belongs to the service that uses it, also for one on another
// database.
func TestOneProcessHasASession(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	env := func(k string) string { return map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "x"}[k] }
	inst, err := build(t.Context(), cfg, env, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("session file of T1/U1: in use by process %d", os.Getpid())

	otherPath, _ := writeConfig(t, config.EngineGotd, map[string]any{"sessions": cfg.Sessions})
	other, err := config.Load(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := build(t.Context(), other, env, nil); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a second service: %v", err)
	}
	importIt := func() error {
		return run(t.Context(), []string{"import", "--config", otherPath, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 1))}, &bytes.Buffer{}, env)
	}
	if err := importIt(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("an import: %v", err)
	}
	if _, err := os.Stat(sessionFile(cfg, inst.accounts[0])); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused import wrote the session: %v", err)
	}
	if err := inst.close(); err != nil {
		t.Fatal(err)
	}
	// Those refused hold nothing, and the one closed nothing any more.
	if err := importIt(); err != nil {
		t.Errorf("an import after the service ended: %v", err)
	}
}

// An account that uses another app's authorization in place has no session
// file here, and nothing is put beside the other app's.
func TestAnAuthorizationUsedInPlaceIsNotLocked(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd, map[string]any{
		"accounts": []map[string]any{{"tenant": "T1", "id": "U1", "session": map[string]any{"string_file": "s.txt"}}},
	})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	env := func(k string) string { return map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "x"}[k] }
	inst, err := build(t.Context(), cfg, env, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	var locks []string
	_ = filepath.WalkDir(filepath.Dir(path), func(p string, _ os.DirEntry, _ error) error {
		if strings.HasSuffix(p, ".lock") {
			locks = append(locks, filepath.Base(p))
		}
		return nil
	})
	if !slices.Equal(locks, []string{"service.db.lock"}) {
		t.Errorf("locks: %q", locks)
	}
}

// A start that fails gives up what it took.
func TestAFailedStartHoldsNothing(t *testing.T) {
	path, _ := writeConfig(t, config.EngineFixture, map[string]any{
		"webhooks": []map[string]any{{"name": "n", "url": "http://127.0.0.1:1/x", "secret_file": "none", "account": "U1", "chats": []string{"*"}}},
	})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := build(t.Context(), cfg, func(string) string { return "" }, nil); err == nil || !strings.Contains(err.Error(), "secret_file") {
			t.Errorf("build: %v", err)
		}
	}
}

func TestABackupMadeWhileServingServes(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t),
		"--profile", "reply", "--chats", "user:501", "--send-to", "user:501")
	cfg := w.load()
	send := func(base, key string) string {
		t.Helper()
		answers, err := w.stdio(t, nil, append(mcpHello,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send","arguments":{"chat":"user:501","text":"hello","idempotency_key":"`+key+`"}}}`,
		), "--url", base+"/mcp", "--token-file", w.tokenFile("agent"), "--tools", "core", "--account", "U1")
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(answers[3])
	}
	copied := filepath.Join(w.home, "copy of it.db")
	whileServing(t, cfg, func(base string) {
		send(base, "before")
		contains(t, w.must("backup", copied, "--config", w.cfg), copied)
		if m := mode(t, copied); m != 0o600 {
			t.Errorf("the copy has mode %v", m)
		}
		if _, err := w.run("backup", "--config", w.cfg, copied); err == nil || !strings.Contains(err.Error(), "never replaces a file") {
			t.Errorf("a second backup to one file: %v", err)
		}
		send(base, "after")
	})

	// Restore as the guide says.
	for _, end := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(cfg.Database+end, cfg.Database+end+".aside"); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Database, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	whileServing(t, w.load(), func(base string) {
		// The copy knows the send made before it, and none after.
		if rows := strings.Count(w.must("audit", "--config", w.cfg), "chat send"); rows != 1 {
			t.Errorf("the restored audit has %d sends, want 1", rows)
		}
		if got := send(base, "later"); strings.Contains(got, "isError:true") {
			t.Errorf("a send on the restored database: %s", got)
		}
	})
}

func TestBackupNeedsAFile(t *testing.T) {
	w := newWorld(t)
	if _, err := w.run("backup", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "FILE") {
		t.Errorf("backup without a file: %v", err)
	}
	contains(t, w.must("help", "backup"), "To restore")
	contains(t, w.must("help"), "gramux backup FILE", "gramux migrate")
}

// Builds from before the lock do not take it; one that still answers is
// found by its address.
func TestAnOlderServiceThatAnswersIsNotDisturbed(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd, map[string]any{"listen": freePort(t)})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	database := cfg.Database
	sqlitetest.Old{Version: 2}.Write(t, database)
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	before := dirOf(t, database)
	for _, args := range [][]string{{"serve"}, {"migrate"}, {"compact"}, {"account", "remove", "U1", "--dry-run"}, {"account", "remove", "U1", "--yes"}, {"import", "--account", "U1", "--session-file", secretFile(t, telethonString(t, 1))}} {
		err := run(t.Context(), append(args, "--config", path), &bytes.Buffer{}, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), "already answers") {
			t.Errorf("%s: %v", args[0], err)
		}
	}
	after := dirOf(t, database)
	delete(after, filepath.Base(database)+".lock")
	if !equal(before, after) {
		t.Error("the database folder changed")
	}
	if _, err := os.Stat(sessionFile(cfg, engine.Account{Tenant: "T1", User: "U1"})); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the session file: %v", err)
	}
}
