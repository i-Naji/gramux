package sqlite_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"

	_ "modernc.org/sqlite"
)

// The journal as the first live database had it: the caller was folded into
// the key behind a zero byte, and neither the request nor the end time was
// kept.
const oldJournal = `
CREATE TABLE bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX bot_action_key ON bot_action (tenant, account, idem_key);`

func TestAnOlderDatabaseIsBroughtUpToDate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(oldJournal); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][]any{
		{"a1", "owner", "key:owner\x00rootvpn-start-1", "done"},
		{"a2", "owner", "auto:a2", "done"},
		{"a3", "owner", "auto:a3", "reserved"},
		{"a4", "agent/x", "key:agent/x\x00rootvpn-start-1", "refused"},
	} {
		if _, err := old.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at)
			VALUES (?, 'home', 'main', ?, ?, 'send', '@shop_bot', 'h', 1, ?, 100)`, r[0], r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	keys := func(db *sql.DB) map[string]string {
		t.Helper()
		rows, err := db.Query(`SELECT id, idem_key, length(idem_key) = length(CAST(idem_key AS BLOB)), finished_at FROM bot_action`)
		if err != nil {
			t.Fatalf("the journal after opening: %v", err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, key string
			var whole bool
			var finished int64
			if err := rows.Scan(&id, &key, &whole, &finished); err != nil {
				t.Fatal(err)
			}
			if !whole || finished != 0 {
				t.Errorf("%s: key %q whole=%v finished %d", id, key, whole, finished)
			}
			out[id] = key
		}
		return out
	}
	// Upgrading twice changes nothing the second time, also not keys that a
	// caller chose to look like the old form.
	for round := range 2 {
		if _, err := sqlite.Migrate(ctx, path); err != nil {
			t.Fatalf("upgrade: %v", err)
		}
		db, err := sqlite.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		got := keys(db.DB)
		want := map[string]string{"a1": "rootvpn-start-1", "a2": "", "a3": "", "a4": "rootvpn-start-1"}
		for id, key := range want {
			if got[id] != key {
				t.Errorf("%s has key %q, want %q", id, got[id], key)
			}
		}
		// A key is still one action per caller.
		_, err = db.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at)
			VALUES ('dup', 'home', 'main', 'owner', 'rootvpn-start-1', 'send', '@shop_bot', 'h', 1, 'reserved', 100)`)
		if err == nil {
			t.Error("a second action took a key its caller already used")
		}
		if round == 0 {
			for id, key := range map[string]string{"n1": "key:owner-chose-this", "n2": "auto:likewise"} {
				if _, err := db.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at)
					VALUES (?, 'home', 'main', 'owner', ?, 'send', '@shop_bot', 'h', 1, 'done', 100)`, id, key); err != nil {
					t.Fatal(err)
				}
			}
		} else if got["n1"] != "key:owner-chose-this" || got["n2"] != "auto:likewise" {
			t.Errorf("keys written by this build were rewritten on the next start: %q %q", got["n1"], got["n2"])
		}
		db.Close()
	}
}

// A database of light accounts had no chat list. The upgrade adds one that
// works, and keeps what was there.
func TestLightUpgradeToNormal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "light.db")
	sqlitetest.Old{Version: 2}.Write(t, path)
	old := sqlitetest.OpenFile(t, path)
	if _, err := old.Exec("INSERT INTO access_hash VALUES(1,'user',2,3)"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, path)
	if _, err := db.Exec("INSERT INTO chat(user_id,ns,peer_id,kind,unread) VALUES(1,'user',2,'user',5)"); err != nil {
		t.Fatal(err)
	}
	var unread int
	if err := db.QueryRow("SELECT unread FROM chat_counts JOIN access_hash USING(user_id,kind) WHERE hash=3").Scan(&unread); err != nil || unread != 1 {
		t.Fatal(unread, err)
	}
}

func TestV1ReceiptMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(oldJournal + `
 ALTER TABLE bot_action ADD COLUMN request TEXT DEFAULT '';
 ALTER TABLE bot_action ADD COLUMN finished_at INTEGER DEFAULT 0;
 INSERT INTO bot_action VALUES('id','home','main','owner','key:keep','send','target','hash',9,'done','{"message_id":12,"answer":{"text":"private"},"messages":[{}]}',0,'secret',1);
 PRAGMA user_version=1;`)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var receipt string
	if err = db.QueryRow("SELECT result FROM bot_action WHERE idem_key='key:keep' AND random_id=9").Scan(&receipt); err != nil || receipt != `{"message_id":12}` {
		t.Fatal(receipt, err)
	}
	if _, err = db.Exec("SELECT request FROM bot_action"); err == nil {
		t.Error("request column retained")
	}
}

func TestTheMigrationsAreNumberedWithoutGaps(t *testing.T) {
	for i, m := range sqlite.Migrations {
		if m.Version != i+1 || m.Name == "" || m.Up == nil {
			t.Errorf("migration %d is %d %q", i+1, m.Version, m.Name)
		}
	}
}

// Whatever an older build left, the upgrade ends with the tables, columns,
// indexes and triggers of a new database, and with the rows that were there.
func TestAnUpgradedDatabaseEqualsANewOne(t *testing.T) {
	fresh := sqlitetest.Shape(t, testkit.DB(t).DB)
	if len(fresh) < 200 {
		t.Fatalf("a new database has only %d columns and indexes", len(fresh))
	}
	var olds []sqlitetest.Old
	every := sqlitetest.EveryFeatures()
	for _, f := range every {
		olds = append(olds, sqlitetest.Old{Version: 1, Features: f}, sqlitetest.Old{Version: 2, Features: f})
	}
	for _, f := range []sqlitetest.Features{{}, every[len(every)-1]} {
		olds = append(olds, sqlitetest.Old{Version: 0, Features: f})
		for v := range 3 {
			olds = append(olds, sqlitetest.Old{Version: v, Features: f, NoAudit: true})
		}
	}
	for _, old := range olds {
		t.Run(old.String(), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "service.db")
			old.Write(t, path)
			before := sqlitetest.OpenFile(t, path)
			rows := sqlitetest.Contents(t, before)
			before.Close()
			if len(rows) < 12 {
				t.Fatalf("the old database holds only %q", rows)
			}

			backup, err := sqlite.Migrate(ctx, path)
			if err != nil || backup == "" {
				t.Fatalf("backup %q, %v", backup, err)
			}
			db := testkit.DBAt(t, path)
			shape := sqlitetest.Shape(t, db.DB)
			if lost, more := sqlitetest.Missing(shape, fresh), sqlitetest.Missing(fresh, shape); len(lost)+len(more) > 0 {
				t.Errorf("lacks\n%s\nhas beside them\n%s", strings.Join(lost, "\n"), strings.Join(more, "\n"))
			}
			rows = slices.DeleteFunc(rows, func(r string) bool {
				return strings.HasPrefix(r, "bot_action.request = ") || // version 2 drops it
					strings.HasPrefix(r, "mirror_") || // version 14 drops them
					strings.HasPrefix(r, "bot_action.request_hash = ") || // version 8 marks it
					strings.HasPrefix(r, "peer.pending = ") || // version 9 gives it words
					strings.HasPrefix(r, "oauth_token.revoked = ") || // version 4 revokes them all
					strings.HasPrefix(r, "oauth_request.nonce = ") // version 5 drops it
			})
			now := sqlitetest.Contents(t, db.DB)
			if lost := sqlitetest.Missing(now, rows); len(lost) > 0 {
				t.Errorf("lost rows: %q", lost)
			}
			var chats, counted int
			if err := db.QueryRow(`SELECT (SELECT count(*) FROM chat), (SELECT ifnull(sum(total), 0) FROM chat_counts)`).Scan(&chats, &counted); err != nil || chats != counted {
				t.Errorf("%d chats, counted %d, %v", chats, counted, err)
			}
			if again, err := sqlite.Migrate(ctx, path); again != "" || err != nil {
				t.Errorf("a second upgrade: backup %q, %v", again, err)
			}

			copied := sqlitetest.OpenFile(t, backup)
			var v int
			if err := copied.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != old.Version {
				t.Errorf("the backup has version %d, %v", v, err)
			}
			if lost := sqlitetest.Missing(sqlitetest.Contents(t, copied), rows); len(lost) > 0 {
				t.Errorf("the backup lacks %q", lost)
			}
		})
	}
}

// Older databases can hold the same write several times, from several
// moments, also from before there were credentials.
func TestTheUpgradeKeepsTheNewestOfEqualRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 2, Features: sqlitetest.Features{Normal: true, Bots: true}}.Write(t, path)
	if _, err := sqlite.MigrateWith(ctx, path, sqlite.Migrations[:4]); err != nil {
		t.Fatal(err)
	}
	old := sqlitetest.OpenFile(t, path)
	row := func(id, tenant, credential, hash, state string, created int) {
		t.Helper()
		if _, err := old.Exec(`INSERT INTO approval (id, tenant, account, caller, action, chat, payload, payload_hash, nonce, state, created, expires, credential)
			VALUES (?, ?, 'U', 'a', 'send', 'user:1', 'secret', ?, 'n', ?, ?, 99999999999, ?)`, id, tenant, hash, state, created, credential); err != nil {
			t.Fatal(err)
		}
	}
	row("first", "T", "", "h", "pending", 10)
	row("second", "T", "", "h", "pending", 30)
	row("third", "T", "", "h", "pending", 20)
	row("theirs", "T", "t:1", "h", "pending", 10)
	row("theirs again", "T", "t:1", "h", "pending", 10) // in the same second: the later row
	row("elsewhere", "T2", "", "h", "pending", 5)
	row("another", "T", "", "h2", "pending", 5)
	row("denied", "T", "", "h", "denied", 40)
	row("denied too", "T", "", "h", "denied", 41)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, path)
	for id, want := range map[string]string{"first": "failed", "second": "pending", "third": "failed", "theirs": "failed",
		"theirs again": "pending", "elsewhere": "pending", "another": "pending", "denied": "denied", "denied too": "denied"} {
		var state, reason, payload string
		var decided int64
		if err := db.QueryRow(`SELECT state, reason, payload, decided FROM approval WHERE id = ?`, id).Scan(&state, &reason, &payload, &decided); err != nil || state != want {
			t.Errorf("%s: %s %v, want %s", id, state, err, want)
		}
		if want == "failed" && (reason != "asked_again" || payload != "" || decided == 0) {
			t.Errorf("%s: %q, payload %q, decided %d", id, reason, payload, decided)
		}
	}
	if _, err := db.Exec(`INSERT INTO approval (id, tenant, account, caller, action, chat, payload_hash, nonce, state, created, expires)
		VALUES ('one more', 'T', 'U', 'a', 'send', 'user:1', 'h', 'n', 'pending', 1, 2)`); err == nil {
		t.Error("the same request waits twice")
	}
}

// Bots once kept chats under a negative user id; an upgrade from version 1
// removes them, as it always did.
func TestTheUpgradeRemovesTheOldChatsOfBots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 1, Features: sqlitetest.Features{Normal: true}}.Write(t, path)
	old := sqlitetest.OpenFile(t, path)
	if _, err := old.Exec(`INSERT INTO chat (user_id, ns, peer_id, kind) VALUES (-5, 'user', 1, 'user'), (5, 'user', 1, 'user')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	var negative, kept int
	if err := testkit.DBAt(t, path).QueryRow(`SELECT count(*) FILTER (WHERE user_id < 0), count(*) FROM chat`).Scan(&negative, &kept); err != nil || negative != 0 || kept != 2 {
		t.Errorf("%d chats of bots, %d chats, %v", negative, kept, err)
	}
}

func TestOpeningAnOldDatabaseIsRefusedAndChangesNothing(t *testing.T) {
	path := oldDatabase(t)
	before := files(t, path)
	for name, open := range map[string]func(string) (*sqlite.DB, error){"Open": sqlite.Open, "OpenExisting": sqlite.OpenExisting} {
		_, err := open(path)
		if !errors.Is(err, sqlite.ErrOldVersion) || !strings.Contains(err.Error(), "run gramux migrate") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after := files(t, path); !sameFiles(before, after) {
		t.Errorf("the files changed: %v, then %v", sizes(before), sizes(after))
	}
}

// A process that died left its last writes in the log. Looking at the version
// reads them, and leaves the file and the log as they are.
func TestLookingAtACrashedOldDatabaseChangesNothing(t *testing.T) {
	path := oldDatabase(t)
	sqlitetest.Crash(t, path, `INSERT INTO audit (id, at, tenant, account, caller, action, outcome) VALUES (77, 1, 't', 'a', 'c', 'in the log', 'done')`)
	look := func() map[string][]byte {
		all := files(t, path)
		delete(all, "service.db-shm") // an index that SQLite makes again when it needs it
		return all
	}
	before := look()
	for name, open := range map[string]func(string) (*sqlite.DB, error){"Open": sqlite.Open, "OpenExisting": sqlite.OpenExisting} {
		if _, err := open(path); !errors.Is(err, sqlite.ErrOldVersion) {
			t.Errorf("%s: %v", name, err)
		}
		if after := look(); !sameFiles(before, after) {
			t.Fatalf("%s changed the files: %v, then %v", name, sizes(before), sizes(after))
		}
	}
	// The same goes for an upgrade that stops at its backup.
	over, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sqlite.Migrate(over, path); err == nil {
		t.Error("a cancelled upgrade succeeded")
	}
	if after := look(); !sameFiles(before, after) {
		t.Fatalf("the stopped upgrade changed the files: %v, then %v", sizes(before), sizes(after))
	}

	backup, err := sqlite.Migrate(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for name, db := range map[string]*sql.DB{"the database": testkit.DBAt(t, path).DB, "the backup": sqlitetest.OpenFile(t, backup)} {
		var action string
		if err := db.QueryRow(`SELECT action FROM audit WHERE id = 77`).Scan(&action); err != nil || action != "in the log" {
			t.Errorf("%s lost what was in the log: %q, %v", name, action, err)
		}
	}
}

// A cancellation does not hide what else went wrong.
func TestAFailedStepSaysWhyAlsoAfterACancellation(t *testing.T) {
	path := oldDatabase(t)
	over, cancel := context.WithCancel(ctx)
	full := errors.New("disk full")
	_, err := sqlite.MigrateWith(over, path, broken(func(*sql.Tx) error { cancel(); return full }))
	if !errors.Is(err, full) || !errors.Is(err, context.Canceled) {
		t.Errorf("the upgrade: %v", err)
	}
}

// A database that is moved away, as for a restore, is not made anew by a
// command that looks.
func TestOpeningAsItIsMakesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	if db, err := sqlite.OpenAsItIs(path); err == nil {
		db.Close()
		t.Error("a missing database was opened")
	}
	if got := files(t, path); len(got) != 0 {
		t.Errorf("there are now %v", sizes(got))
	}
}

func TestADatabaseOfANewerBuildIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	db := sqlitetest.OpenFile(t, path)
	if _, err := db.Exec(`CREATE TABLE later (x); PRAGMA user_version = 1000`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before := files(t, path)
	if _, err := sqlite.Open(path); err == nil || !strings.Contains(err.Error(), "unsupported database version 1000") {
		t.Errorf("open: %v", err)
	}
	if _, err := sqlite.Migrate(ctx, path); err == nil || !strings.Contains(err.Error(), "unsupported database version 1000") {
		t.Errorf("upgrade: %v", err)
	}
	if !sameFiles(before, files(t, path)) {
		t.Error("the files changed")
	}
}

func TestOnlyOpenMakesANewDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	for _, what := range []string{"missing", "empty"} {
		if _, err := sqlite.OpenExisting(path); !errors.Is(err, sqlite.ErrNoDatabase) {
			t.Errorf("%s: OpenExisting: %v", what, err)
		}
		if _, err := sqlite.Migrate(ctx, path); !errors.Is(err, sqlite.ErrNoDatabase) {
			t.Errorf("%s: Migrate: %v", what, err)
		}
		if what == "missing" {
			if len(files(t, path)) != 0 {
				t.Error("a database was made")
			}
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	db := testkit.DBAt(t, path)
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != len(sqlite.Migrations) {
		t.Errorf("a new database has version %d, %v", v, err)
	}
	if backup, err := sqlite.Migrate(ctx, path); backup != "" || err != nil {
		t.Errorf("an upgrade of a new database: %q, %v", backup, err)
	}
}

// broken are steps after the first two of which the last does some work and
// then ends with end.
func broken(end func(tx *sql.Tx) error) []sqlite.Migration {
	steps := slices.Clone(sqlite.Migrations)
	return append(steps, sqlite.Migration{Version: len(steps) + 1, Name: "break", Up: func(tx *sql.Tx) error {
		// More than fits the page cache, so that part of it reaches the log.
		if _, err := tx.Exec(`DROP TABLE audit; CREATE TABLE half (x);
			INSERT INTO half WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000) SELECT zeroblob(12000) FROM n`); err != nil {
			return err
		}
		return end(tx)
	}})
}

func TestAnInterruptedUpgradeLeavesTheOldDatabase(t *testing.T) {
	if path := os.Getenv("GRAMUX_TEST_UPGRADE"); path != "" {
		_, err := sqlite.MigrateWith(ctx, path, broken(func(*sql.Tx) error {
			fmt.Println("in the middle")
			time.Sleep(time.Minute) // until it is killed
			return errors.New("not killed")
		}))
		t.Fatal(err)
	}
	for name, interrupt := range map[string]func(t *testing.T, path string){
		"by an error": func(t *testing.T, path string) {
			backup, err := sqlite.MigrateWith(ctx, path, broken(func(*sql.Tx) error { return errors.New("no luck") }))
			if err == nil || !strings.Contains(err.Error(), "no luck") || !strings.Contains(err.Error(), "as it was") {
				t.Errorf("the upgrade: %v", err)
			}
			if left, _ := filepath.Glob(path + ".v*"); backup != "" || len(left) > 0 {
				t.Errorf("backups of an unchanged database: %q, %q", backup, left)
			}
		},
		"by a signal": func(t *testing.T, path string) {
			ctx, cancel := context.WithCancel(ctx)
			_, err := sqlite.MigrateWith(ctx, path, broken(func(*sql.Tx) error { cancel(); return nil }))
			if !errors.Is(err, context.Canceled) {
				t.Errorf("the upgrade: %v", err)
			}
		},
		"by a kill": func(t *testing.T, path string) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAnInterruptedUpgradeLeavesTheOldDatabase$")
			cmd.Env = append(os.Environ(), "GRAMUX_TEST_UPGRADE="+path)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var seen []byte
			for buf := make([]byte, 512); !bytes.Contains(seen, []byte("in the middle")); {
				n, err := out.Read(buf)
				if seen = append(seen, buf[:n]...); err != nil {
					t.Fatalf("the upgrade ended early: %v\n%s", err, seen)
				}
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if wal, err := os.Stat(path + "-wal"); err != nil || wal.Size() == 0 {
				t.Errorf("the kill left no half-written log: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := oldDatabase(t)
			db := sqlitetest.OpenFile(t, path)
			shape, rows := sqlitetest.Shape(t, db), sqlitetest.Contents(t, db)
			db.Close()

			interrupt(t, path)

			if _, err := sqlite.Open(path); !errors.Is(err, sqlite.ErrOldVersion) || !strings.Contains(err.Error(), "version 2") {
				t.Errorf("opening it afterwards: %v", err)
			}
			db = sqlitetest.OpenFile(t, path)
			if got := sqlitetest.Shape(t, db); !slices.Equal(got, shape) {
				t.Errorf("gone %q\nnew %q", sqlitetest.Missing(got, shape), sqlitetest.Missing(shape, got))
			}
			if got := sqlitetest.Contents(t, db); !slices.Equal(got, rows) {
				t.Errorf("gone %q\nnew %q", sqlitetest.Missing(got, rows), sqlitetest.Missing(rows, got))
			}
			db.Close()
			if backup, err := sqlite.Migrate(ctx, path); err != nil || backup == "" {
				t.Errorf("the next upgrade: %q, %v", backup, err)
			}
			testkit.DBAt(t, path)
		})
	}
}

// Nothing is changed unless there is a good copy of it.
func TestADatabaseThatCannotBeCopiedIsNotUpgraded(t *testing.T) {
	path := oldDatabase(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A row of the audit log, where its page is.
	at := bytes.Index(raw, []byte("payload_hash of audit"))
	if at < 4096 {
		t.Fatalf("the row is at %d", at)
	}
	page := at &^ 4095
	copy(raw[page:page+64], bytes.Repeat([]byte{0xff}, 64))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before := files(t, path)
	backup, err := sqlite.Migrate(ctx, path)
	if err == nil || backup != "" || !strings.Contains(err.Error(), "so it was not upgraded") {
		t.Errorf("backup %q, %v", backup, err)
	}
	if after := files(t, path); !sameFiles(before, after) {
		t.Errorf("the files changed: %v, then %v", sizes(before), sizes(after))
	}
}

func TestOnlyTheNewestUpgradeBackupsAreKept(t *testing.T) {
	path := oldDatabase(t)
	for _, name := range []string{".v1-100", ".v1-200", ".v2-300", ".v2-400", ".v2-mine", ".v2-100.old", ".before", "-v2-100"} {
		if err := os.WriteFile(path+name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(filepath.Dir(path), "other.db.v2-50")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := sqlite.Migrate(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`service\.db\.v2-[0-9]{10}$`).MatchString(backup) {
		t.Errorf("the backup is %s", backup)
	}
	var got []string
	for name := range files(t, path) {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{"service.db", "service.db-v2-100", "service.db.before", "service.db.v2-100.old", "service.db.v2-300", "service.db.v2-400", "service.db.v2-mine", filepath.Base(backup)}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("left %q\nwant %q", got, want)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another database's backup: %v", err)
	}
}

// The copy of a failed upgrade goes again, and no older one was deleted for it.
func TestAFailedUpgradeDeletesNoOlderBackup(t *testing.T) {
	path := oldDatabase(t)
	want := []string{path + ".v1-100", path + ".v1-200", path + ".v2-300"}
	for _, file := range want {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sqlite.MigrateWith(ctx, path, broken(func(*sql.Tx) error { return errors.New("no luck") })); err == nil {
		t.Error("the upgrade succeeded")
	}
	if left, _ := filepath.Glob(path + ".v*"); !slices.Equal(left, want) {
		t.Errorf("left %q", left)
	}
}

// After the clock went back, a new backup still counts as the newest.
func TestANewUpgradeBackupIsNotTheOneDeleted(t *testing.T) {
	path := oldDatabase(t)
	for _, at := range []string{"9999999997", "9999999998", "9999999999"} {
		if err := os.WriteFile(path+".v2-"+at, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := sqlite.Migrate(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(path + ".v2-*"); len(left) != 3 || filepath.Base(backup) != "service.db.v2-10000000000" || !slices.Contains(left, path+".v2-10000000000") {
		t.Errorf("backup %s, left %q", backup, left)
	}
}

// oldDatabase is a filled database of version 2 with every table it had.
func oldDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 2, Features: sqlitetest.Features{Normal: true, Research: true, Mirror: true, Bots: true, Join: true}}.Write(t, path)
	return path
}

// files are the database and everything named after it, by name.
func files(t *testing.T, path string) map[string][]byte {
	t.Helper()
	list, err := filepath.Glob(path + "*")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range list {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = raw
	}
	return out
}

func sameFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, raw := range a {
		if !bytes.Equal(raw, b[name]) {
			return false
		}
	}
	return true
}

func sizes(m map[string][]byte) map[string]int {
	out := map[string]int{}
	for name, raw := range m {
		out[name] = len(raw)
	}
	return out
}

// A source that was searched had read every term of its job.
func TestTheUpgradeCountsTheTermsOfSearchedSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 2, Features: sqlitetest.Features{Normal: true}}.Write(t, path)
	if _, err := sqlite.MigrateWith(ctx, path, sqlite.Migrations[:14]); err != nil { // everything before the step
		t.Fatal(err)
	}
	old := sqlitetest.OpenFile(t, path)
	for _, q := range []string{
		`INSERT INTO job (id,tenant,account,caller,idem_key,request_hash,request,state,created_at,deadline_at,next_run_at)
			VALUES ('j','T','U','c','k','h','{"terms":["a","b","c"]}','waiting',0,0,0)`,
		`INSERT INTO job_source (job_id,idx,ref,state,searched) VALUES ('j',0,'x','open',1), ('j',1,'y','open',0)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, path)
	var searched, unsearched int
	if err := db.QueryRow(`SELECT (SELECT terms_done FROM job_source WHERE idx = 0), (SELECT terms_done FROM job_source WHERE idx = 1)`).Scan(&searched, &unsearched); err != nil || searched != 3 || unsearched != 0 {
		t.Fatalf("terms done %d and %d, %v; want 3 and 0", searched, unsearched, err)
	}
}
