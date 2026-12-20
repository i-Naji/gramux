package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/session"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/private"
)

// sessionDatabase makes a .session file from its schema and rows.
func sessionDatabase(t *testing.T, script string, args ...any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "my account.session")
	if err := private.Write(path, nil); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(script, args...); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestASessionFileOfAnotherLibraryIsImported(t *testing.T) {
	key := bytes.Repeat([]byte{9}, 256)
	for name, c := range map[string]struct{ file, addr string }{
		"Telethon": {sessionDatabase(t, `CREATE TABLE version (version integer primary key);
			CREATE TABLE sessions (dc_id integer primary key, server_address text, port integer, auth_key blob, takeout_id integer);
			INSERT INTO sessions VALUES (4, '149.154.167.92', 443, ?, NULL)`, key), "149.154.167.92:443"},
		"Pyrogram": {sessionDatabase(t, `CREATE TABLE sessions (dc_id INTEGER PRIMARY KEY, api_id INTEGER, test_mode INTEGER, auth_key BLOB, date INTEGER NOT NULL, user_id INTEGER, is_bot INTEGER);
			INSERT INTO sessions VALUES (4, 1, 0, ?, 0, 5, 0)`, key), dcAddress(4)},
	} {
		t.Run(name, func(t *testing.T) {
			before, err := os.ReadFile(c.file)
			if err != nil {
				t.Fatal(err)
			}
			path, _ := writeConfig(t, config.EngineGotd)
			env := func(string) string { return "" }
			var out bytes.Buffer
			if err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--session-file", c.file}, &out, env); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			kept := filepath.Join(filepath.Dir(path), "sessions", "T1", "U1.session")
			data, err := (&session.Loader{Storage: &session.FileStorage{Path: kept}}).Load(context.Background())
			if err != nil || data.DC != 4 || data.Addr != c.addr || c.addr == "" || !bytes.Equal(data.AuthKey, key) || len(data.AuthKeyID) != 8 {
				t.Errorf("imported %+v: %v", data, err)
			}
			after, _ := os.ReadFile(c.file)
			if sha256.Sum256(after) != sha256.Sum256(before) {
				t.Error("the source was changed")
			}
			if left, _ := os.ReadDir(filepath.Dir(c.file)); len(left) != 1 {
				t.Errorf("files beside the source: %v", left)
			}
			// Its app writes to it, so it is not used in place.
			err = run(context.Background(), []string{"account", "add", "w", "--config", path, "--session-file", c.file}, &out, env)
			if err == nil || !strings.Contains(err.Error(), "gramux import --account w") {
				t.Errorf("in place: %v", err)
			}
		})
	}
}

func TestASessionFileWithoutALoginIsRefused(t *testing.T) {
	const telethon = `CREATE TABLE sessions (dc_id integer primary key, server_address text, port integer, auth_key blob, takeout_id integer);`
	path, _ := writeConfig(t, config.EngineGotd)
	for want, file := range map[string]string{
		"holds 0 logins":  sessionDatabase(t, telethon+`INSERT INTO sessions VALUES (2, 'x', 443, x'', NULL)`),
		"holds 2 logins":  sessionDatabase(t, telethon+`INSERT INTO sessions VALUES (2, 'x', 443, zeroblob(256), NULL), (3, 'y', 443, zeroblob(256), NULL)`),
		"not a session":   sessionDatabase(t, `CREATE TABLE notes (x)`),
		"test servers":    sessionDatabase(t, `CREATE TABLE sessions (dc_id, test_mode, auth_key); INSERT INTO sessions VALUES (2, 1, zeroblob(256))`),
		"holds neither a": secretFile(t, "hello"),
	} {
		err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--session-file", file}, &bytes.Buffer{}, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q: %v", want, err)
		}
	}
}
