package sqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

var ctx = context.Background()

// The database holds post text and access hashes: only its owner reads it.
func TestTheDatabaseFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	old := umask(0o022)
	defer umask(old)
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO outbox (tenant, account, key, random_id, text, state) VALUES ('t','a','k',1,'x','reserved')`); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(path + "*")
	if len(files) == 0 {
		t.Fatal("no database file")
	}
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode&0o077 != 0 {
			t.Errorf("%s has mode %o", filepath.Base(f), mode)
		}
	}
}

// A read goes by while a write is being made, and sees what was committed
// before it. The write's own outcome is seen by the next read.
func TestAReadDoesNotWaitForAWrite(t *testing.T) {
	db := testkit.DB(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO run_state (user_id, running) VALUES (1, 0)`); err != nil {
		t.Fatal(err)
	}
	running := func() (n int, err error) {
		soon, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		err = db.QueryRowContext(soon, `SELECT running FROM run_state WHERE user_id = ?`, 1).Scan(&n)
		return n, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE run_state SET running = 1`); err != nil {
		t.Fatal(err)
	}
	if n, err := running(); err != nil || n != 0 {
		t.Errorf("a read during a write: %d %v, want the state before it", n, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n, err := running(); err != nil || n != 1 {
		t.Errorf("a read after the write: %d %v", n, err)
	}
}

// Reads run side by side.
func TestReadsDoNotWaitForEachOther(t *testing.T) {
	db := testkit.DB(t)
	open := make([]*sql.Rows, 3)
	for i := range open {
		soon, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		rows, err := db.QueryContext(soon, `SELECT value FROM json_each('[1,2,3]')`)
		if err != nil {
			t.Fatalf("read %d with %d open: %v", i+1, i, err)
		}
		defer rows.Close()
		rows.Next()
		open[i] = rows
	}
}

// A write sent down the reading side is an error, not a second writer.
func TestAReadCannotWrite(t *testing.T) {
	db := testkit.DB(t)
	var id int
	if err := db.QueryRowContext(ctx, `INSERT INTO run_state (user_id, running) VALUES (7, 0) RETURNING user_id`).Scan(&id); err == nil {
		t.Error("a read wrote to the database")
	}
	if err := db.WriteRowContext(ctx, `INSERT INTO run_state (user_id, running) VALUES (7, 0) RETURNING user_id`).Scan(&id); err != nil || id != 7 {
		t.Errorf("a write that returns a row: %d %v", id, err)
	}
}

// A write that fails for a reason of the database shows in the ping, until a
// write works again. A constraint says nothing about the database.
func TestThePingShowsAFailedWriteUntilTheNextOneWorks(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const insert = `INSERT INTO outbox (tenant, account, key, random_id, text, state) VALUES ('t','a','k',1,'x','reserved')`
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("a new database: %v", err)
	}
	if _, err := db.Exec(insert); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(insert); err == nil { // the same key twice
		t.Fatal("a constraint was not enforced")
	}
	if err := db.PingContext(ctx); err != nil {
		t.Errorf("after a constraint error: %v", err)
	}
	if _, err := db.Exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM outbox`); err == nil {
		t.Fatal("a read-only database took a write")
	}
	if err := db.PingContext(ctx); err == nil {
		t.Error("the ping hides a failed write")
	}
	if _, err := db.Exec(`PRAGMA query_only = OFF`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(ctx); err != nil {
		t.Errorf("after a write that worked: %v", err)
	}
}
