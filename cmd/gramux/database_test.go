package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/private/privatetest"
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

// oldWorld is a fixture installation with an unsupported database version.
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

// One process has the database. What only looks, or revokes a client, works
// beside it.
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
		privatetest.Want(t, copied)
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

// A service that answers is found by its address, also when it does not hold
// the lock.
