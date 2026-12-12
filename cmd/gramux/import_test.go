package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/session"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

// telethonString builds a session string as Telethon writes one: version
// "1", then base64url of DC, IPv4 address, port and the 256-byte key.
func telethonString(t *testing.T, key byte) string {
	t.Helper()
	var b bytes.Buffer
	b.WriteByte(2)
	b.Write([]byte{149, 154, 167, 51})
	_ = binary.Write(&b, binary.BigEndian, uint16(443))
	b.Write(bytes.Repeat([]byte{key}, 256))
	return "1" + base64.URLEncoding.EncodeToString(b.Bytes())
}

func secretFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "session.txt")
	if err := os.WriteFile(p, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestASessionStringIsImportedForAnAccount(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	str := telethonString(t, 7)
	var out bytes.Buffer
	err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, str)}, &out, func(string) string { return "" })
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	loaded, loadErr := config.Load(path)
	if loadErr != nil || !loaded.Light()[engine.Account{Tenant: "T1", User: "U1"}] {
		t.Fatalf("import did not default to light: %v", loadErr)
	}
	file := filepath.Join(filepath.Dir(path), "sessions", "T1", "U1.session")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("no session file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the session file has mode %v", info.Mode().Perm())
	}
	data, err := (&session.Loader{Storage: &session.FileStorage{Path: file}}).Load(context.Background())
	if err != nil {
		t.Fatalf("the written session does not load: %v", err)
	}
	if data.DC != 2 || !bytes.Equal(data.AuthKey, bytes.Repeat([]byte{7}, 256)) {
		t.Errorf("imported DC %d, key %x...", data.DC, data.AuthKey[:4])
	}
	// The credential is never printed.
	if strings.Contains(out.String(), str[1:20]) || !strings.Contains(out.String(), "DC 2") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestAnImportDoesNotReplaceASessionUnlessAsked(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	env := func(string) string { return "" }
	first := []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 1))}
	if err := run(context.Background(), first, &bytes.Buffer{}, env); err != nil {
		t.Fatal(err)
	}
	second := []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 2))}
	if err := run(context.Background(), second, &bytes.Buffer{}, env); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("a second import replaced the session: %v", err)
	}
	loaded, loadErr := config.Load(path)
	if loadErr != nil || !loaded.Light()[engine.Account{Tenant: "T1", User: "U1"}] {
		t.Fatalf("import did not default to light: %v", loadErr)
	}
	file := filepath.Join(filepath.Dir(path), "sessions", "T1", "U1.session")
	// A file someone loosened stays private once replaced.
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), append(second, "--force"), &bytes.Buffer{}, env); err != nil {
		t.Fatalf("with --force: %v", err)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Errorf("after --force the file has mode %v", info.Mode().Perm())
	}
	data, err := (&session.Loader{Storage: &session.FileStorage{Path: file}}).Load(context.Background())
	if err != nil || data.AuthKey[0] != 2 {
		t.Errorf("after --force: %v", err)
	}
}

func TestABadImportIsRefusedAndWritesNothing(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	env := func(string) string { return "" }
	notTdata := t.TempDir()
	for name, args := range map[string][]string{
		"an account not in the configuration": {"--account", "U9", "--session-file", secretFile(t, telethonString(t, 1))},
		"no source":                           {"--account", "U1"},
		"two sources":                         {"--account", "U1", "--session-file", secretFile(t, telethonString(t, 1)), "--tdata", notTdata},
		"a string that is no session":         {"--account", "U1", "--session-file", secretFile(t, "hello")},
		"a folder that is no tdata":           {"--account", "U1", "--tdata", notTdata},
	} {
		err := run(context.Background(), append([]string{"import", "--config", path}, args...), &bytes.Buffer{}, env)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "sessions", "T1")); !os.IsNotExist(err) {
		t.Errorf("a refused import left files: %v", err)
	}
}

func TestAnAccountThatStaysConnectedIsAskedForToo(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd, map[string]any{"connection": map[string]any{"idle_minutes": 0}})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "h"}
	inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	if inst.live.Engine.Demand == nil {
		t.Error("tools cannot learn why it is not connected")
	}
}

func TestTheLiveConnectorTakesTheConnectionSettings(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd, map[string]any{
		"connection": map[string]any{"idle_minutes": 5},
		"accounts":   []map[string]any{{"tenant": "T1", "id": "U1", "session": map[string]any{"string_file": "s.txt"}}},
	})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "h"}
	inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	if inst.live.Idle != 5*time.Minute || inst.live.Engine.Demand == nil {
		t.Errorf("idle %v, demand set %v", inst.live.Idle, inst.live.Engine.Demand != nil)
	}
	src, ok := inst.live.Sources[engine.Account{Tenant: "T1", User: "U1"}]
	if !ok || src.StringFile != filepath.Join(filepath.Dir(path), "s.txt") {
		t.Errorf("sources: %+v", inst.live.Sources)
	}
}

// replaced is an installation whose account U1 was Telegram user 501 and left
// a pending approval, an unfinished job and caches. It returns the session
// file too.
func replaced(t *testing.T) (path, file string, count func(query string) int) {
	t.Helper()
	path, _ = writeConfig(t, config.EngineGotd)
	dir := filepath.Dir(path)
	if err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 1))},
		&bytes.Buffer{}, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, filepath.Join(dir, "service.db"))
	for _, q := range []string{
		`INSERT INTO account_identity VALUES ('T1', 'U1', 501, 'user', 1)`,
		`INSERT INTO approval (id, tenant, account, caller, action, chat, payload_hash, nonce, state, created, expires) VALUES ('a', 'T1', 'U1', 'c', 'send', 'user:1', 'h', 'n', 'pending', 1, 2)`,
		`INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request, state, created_at, deadline_at, next_run_at) VALUES ('j', 'T1', 'U1', 'c', 'k', 'h', '{}', 'waiting', 1, 2, 3)`,
		`INSERT INTO access_hash VALUES (501, 'user', 7, 8)`,
		`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at) VALUES ('s', 'T1', 'U1', 'c', 'k', 'message', 'user:1', 'h', 1, 'done', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path, filepath.Join(dir, "sessions", "T1", "U1.session"), func(query string) (n int) {
		t.Helper()
		if err := sqlitetest.OpenFile(t, filepath.Join(dir, "service.db")).QueryRow(`SELECT count(*) FROM ` + query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

// What the old user left is gone; only the history stays.
func checkCleared(t *testing.T, count func(string) int) {
	t.Helper()
	for query, want := range map[string]int{
		"account_identity": 0, "job": 0, "access_hash": 0, "approval WHERE state = 'pending'": 0, "approval": 1, "bot_action": 1,
	} {
		if n := count(query); n != want {
			t.Errorf("%s: %d rows, want %d", query, n, want)
		}
	}
}

// asides are the sessions that were set aside, by their content.
func asides(t *testing.T, file string) map[string][]byte {
	t.Helper()
	found, err := filepath.Glob(file + ".old-*")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range found {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if info, _ := os.Stat(f); info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f, info.Mode().Perm())
		}
		if !strings.HasSuffix(f, ".imported") {
			out[f] = raw
		}
	}
	return out
}

func TestAForcedImportClearsWhatTheOldUserLeft(t *testing.T) {
	env := func(string) string { return "" }
	for name, source := range map[string][]string{
		"another session":       {"--session-file", secretFile(t, telethonString(t, 2))},
		"no session, to log in": nil,
	} {
		t.Run(name, func(t *testing.T) {
			path, file, count := replaced(t)
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0o644); err != nil { // loosened, and set aside private
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := run(context.Background(), append([]string{"import", "--config", path, "--account", "U1", "--force"}, source...), &out, env); err != nil {
				t.Fatal(err)
			}
			checkCleared(t, count)
			said := out.String()
			for _, want := range []string{"1 pending approval", "1 research job", "audit log", "Settings, Devices", filepath.Join("files", "T1", "U1"), "gramux serve"} {
				if !strings.Contains(said, want) {
					t.Errorf("the output does not say %q:\n%s", want, said)
				}
			}
			aside := asides(t, file)
			if len(aside) != 1 {
				t.Fatalf("set aside: %d sessions", len(aside))
			}
			for f, raw := range aside {
				if !bytes.Equal(raw, before) || !strings.Contains(said, f) {
					t.Errorf("%s is not the old session, or not named:\n%s", f, said)
				}
			}
			if source == nil {
				for _, f := range []string{file, file + ".imported"} {
					if _, err := os.Stat(f); !os.IsNotExist(err) {
						t.Errorf("%s is still there: %v", f, err)
					}
				}
				if !strings.Contains(said, "gramux login --account U1") {
					t.Errorf("output:\n%s", said)
				}
				return
			}
			if data, err := (&session.Loader{Storage: &session.FileStorage{Path: file}}).Load(context.Background()); err != nil || data.AuthKey[0] != 2 {
				t.Errorf("the session: %v", err)
			}
		})
	}
}

// A forgotten value must not turn one command into the other.
func TestAForcedImportWithAHalfSourceIsRefused(t *testing.T) {
	path, file, count := replaced(t)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{
		{"--session-file", ""}, {"--tdata", ""}, {"--session-file", "", "--tdata", ""},
		{"--tdata-account", "1"}, {"--tdata-account", "0"}, {"--passcode-file", "p"}, {"--passcode-file", ""},
	} {
		for _, force := range [][]string{{"--force"}, nil} {
			args := append(append([]string{"import", "--config", path, "--account", "U1"}, force...), extra...)
			if err := run(context.Background(), args, &bytes.Buffer{}, func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "--") {
				t.Errorf("%q %v: %v", extra, force, err)
			}
		}
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) || len(asides(t, file)) != 0 || count("job") != 1 {
		t.Errorf("something changed: %v", err)
	}
}

// Sessions that were set aside before stay.
func TestASessionSetAsideReplacesNoOther(t *testing.T) {
	path, file, _ := replaced(t)
	env := func(string) string { return "" }
	for i := range 3 {
		if err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--force", "--session-file", secretFile(t, telethonString(t, byte(10+i)))}, &bytes.Buffer{}, env); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(asides(t, file)); n != 3 {
		t.Errorf("%d sessions were set aside, want 3", n)
	}
}

// Who an account was is not on record right after the upgrade. The output
// does not claim what was not done.
func TestAForcedImportSaysWhatItCouldNotClear(t *testing.T) {
	path, _, count := replaced(t)
	db := sqlitetest.OpenFile(t, filepath.Join(filepath.Dir(path), "service.db"))
	if _, err := db.Exec(`DELETE FROM account_identity`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	var out bytes.Buffer
	if err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--force"}, &out, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if count("access_hash") != 1 || !strings.Contains(out.String(), "not on record") || strings.Contains(out.String(), ", its chat list") {
		t.Errorf("output:\n%s", out.String())
	}
}

// The clearing comes first. Whatever stops the import after it, no new
// session runs with what the old user left, and if the clearing fails
// nothing has changed.
func TestAForcedImportThatIsCutOffMixesNoUsers(t *testing.T) {
	env := func(string) string { return "" }
	path, file, count := replaced(t)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	force := []string{"import", "--config", path, "--account", "U1", "--force", "--session-file", secretFile(t, telethonString(t, 2))}
	// The mark of an import cannot be written: there is a folder in its place.
	if err := os.Remove(file + ".imported"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file+".imported", 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(context.Background(), force, &out, env); err == nil || !strings.Contains(out.String(), "1 pending approval") {
		t.Errorf("an import that cannot go on: %v\n%s", err, out.String())
	}
	checkCleared(t, count)
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the old user's session is not in its place: %v", err)
	}

	path, file, _ = replaced(t)
	if before, err = os.ReadFile(file); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(filepath.Dir(path), "service.db")
	for _, f := range []string{database, database + "-wal", database + "-shm"} {
		_ = os.Remove(f)
	}
	sqlitetest.Old{Version: 2}.Write(t, database)
	force[2] = path
	if err := run(context.Background(), force, &bytes.Buffer{}, env); err == nil || !strings.Contains(err.Error(), "gramux migrate") {
		t.Errorf("beside an old database: %v", err)
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the session was replaced all the same: %v", err)
	}
}

// An import that replaces no session leaves everything to the first
// connection, which compares.
func TestAnImportWithoutForceClearsNothing(t *testing.T) {
	path, file, count := replaced(t)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 2))},
		&bytes.Buffer{}, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if count("account_identity") != 1 || count("job") != 1 || count("approval WHERE state = 'pending'") != 1 {
		t.Error("something was cleared")
	}
}
