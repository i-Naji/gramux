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

func TestADatabaseFromBeforeTheBaselineIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.TooOld(t, path)
	before := files(t, path)
	_, open := sqlite.Open(path)
	_, existing := sqlite.OpenExisting(path)
	_, upgrade := sqlite.Migrate(ctx, path)
	for name, err := range map[string]error{"Open": open, "OpenExisting": existing, "Migrate": upgrade} {
		if !errors.Is(err, sqlite.ErrTooOld) || !strings.Contains(err.Error(), "has version 16") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after := files(t, path); !sameFiles(before, after) {
		t.Errorf("the files changed: %v, then %v", sizes(before), sizes(after))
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
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != sqlite.Baseline+len(sqlite.Migrations()) {
		t.Errorf("a new database has version %d, %v", v, err)
	}
	if backup, err := sqlite.Migrate(ctx, path); backup != "" || err != nil {
		t.Errorf("an upgrade of a new database: %q, %v", backup, err)
	}
}

// broken are the steps and one more, which does some work and then ends with end.
func broken(end func(tx *sql.Tx) error) []sqlite.Migration {
	steps := sqlite.Migrations()
	return append(steps, sqlite.Migration{Version: sqlite.Baseline + len(steps) + 1, Name: "break", Up: func(tx *sql.Tx) error {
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
		sqlite.NextVersion(t)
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

			if _, err := sqlite.Open(path); !errors.Is(err, sqlite.ErrOldVersion) || !strings.Contains(err.Error(), "version 17") {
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
	for _, name := range []string{".v16-100", ".v16-200", ".v17-300", ".v17-400", ".v17-mine", ".v17-100.old", ".before", "-v17-100"} {
		if err := os.WriteFile(path+name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(filepath.Dir(path), "other.db.v17-50")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := sqlite.Migrate(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`service\.db\.v17-[0-9]{10}$`).MatchString(backup) {
		t.Errorf("the backup is %s", backup)
	}
	var got []string
	for name := range files(t, path) {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{"service.db", "service.db-v17-100", "service.db.before", "service.db.v17-100.old", "service.db.v17-300", "service.db.v17-400", "service.db.v17-mine", filepath.Base(backup)}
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
	want := []string{path + ".v16-100", path + ".v16-200", path + ".v17-300"}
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
		if err := os.WriteFile(path+".v17-"+at, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := sqlite.Migrate(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(path + ".v17-*"); len(left) != 3 || filepath.Base(backup) != "service.db.v17-10000000000" || !slices.Contains(left, path+".v17-10000000000") {
		t.Errorf("backup %s, left %q", backup, left)
	}
}

// oldDatabase is a filled database that the steps of now would upgrade.
func oldDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Filled(t, path)
	sqlite.NextVersion(t)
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
