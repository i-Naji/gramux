package sqlite_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/i-Naji/gramux/internal/private/privatetest"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

// A copy made while the service writes is whole: it holds each transaction or
// none of it. It is private from its first moment.
func TestABackupIsMadeWhileTheServiceWrites(t *testing.T) {
	old := umask(0)
	defer umask(old)
	db := testkit.DB(t)
	if _, err := db.Exec(`INSERT INTO outbox (tenant, account, key, random_id, text, state)
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000) SELECT 't', 'a', i, i, hex(randomblob(500)), 'done' FROM n`); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "copy.db")

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	writes := 0
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Error(err)
				return
			}
			for _, q := range []string{
				`INSERT INTO job_source (job_id, idx, ref, state) VALUES ('j', ?, 'r', 's')`,
				`INSERT INTO catch_up_mark (tenant, caller, account, at) VALUES ('t', 'a', ?, 1)`,
			} {
				if _, err := tx.Exec(q, i); err != nil {
					t.Error(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Error(err)
			}
			writes++
		}
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := os.Stat(file); err == nil {
				privatetest.Want(t, file)
				return
			}
		}
	}()
	err := db.Backup(ctx, file)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if writes == 0 {
		t.Error("nothing was written meanwhile")
	}

	copied := testkit.DBAt(t, file)
	var sent, sources, gaps int
	if err := copied.QueryRow(`SELECT (SELECT count(*) FROM outbox), (SELECT count(*) FROM job_source), (SELECT count(*) FROM catch_up_mark)`).Scan(&sent, &sources, &gaps); err != nil {
		t.Fatal(err)
	}
	if sent != 5000 || sources != gaps || sources > writes {
		t.Errorf("the copy has %d messages, %d and %d rows of one transaction each, of %d written", sent, sources, gaps, writes)
	}
	if lost := sqlitetest.Missing(sqlitetest.Shape(t, copied.DB), sqlitetest.Shape(t, db.DB)); len(lost) > 0 {
		t.Errorf("the copy lacks %q", lost)
	}
}

func TestABackupNeverReplacesAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	db := testkit.DBAt(t, path)
	file := filepath.Join(filepath.Dir(path), "mine")
	if err := os.WriteFile(file, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(path), "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{file, link, path} {
		if err := db.Backup(ctx, to); err == nil || !strings.Contains(err.Error(), "never replaces a file") {
			t.Errorf("a backup to %s: %v", filepath.Base(to), err)
		}
	}
	if raw, _ := os.ReadFile(file); string(raw) != "precious" {
		t.Errorf("the file now holds %q", raw)
	}
}

func TestAFailedBackupLeavesNoFile(t *testing.T) {
	db := testkit.DB(t)
	file := filepath.Join(t.TempDir(), "copy.db")
	over, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.Backup(over, file); err == nil {
		t.Error("a cancelled backup succeeded")
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file: %v", err)
	}
	if err := db.Backup(ctx, filepath.Join(t.TempDir(), "none", "copy.db")); err == nil {
		t.Error("a backup into a folder that is not there succeeded")
	}
}

// The name of a file can hold what means something in an address.
func TestTheDatabaseMayHaveAnyName(t *testing.T) {
	folder, backup := "100% mine? #1 & co", "copy?.db"
	if runtime.GOOS == "windows" { // which has no such names
		folder, backup = "100% mine #1 & co", "copy#.db"
	}
	path := filepath.Join(t.TempDir(), folder, "a b.db")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, path)
	if err := db.Backup(ctx, filepath.Join(filepath.Dir(path), backup)); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"a b.db", backup} {
		if info, err := os.Stat(filepath.Join(filepath.Dir(path), name)); err != nil || info.Size() == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Files the database, its lock or its journal use would be emptied or
// deleted under a backup of that name.
func TestABackupIsNotNamedLikeAFileOfTheDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	db := testkit.DBAt(t, path)
	if err := db.Close(); err != nil { // so that it has no log now
		t.Fatal(err)
	}
	db = testkit.DBAt(t, path)
	dir := filepath.Dir(path)
	folder := filepath.Join(t.TempDir(), "folder")
	if err := os.Symlink(dir, folder); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(path+".lock", link); err != nil {
		t.Fatal(err)
	}
	files := []string{link, filepath.Join(folder, "service.db.lock"), filepath.Join(dir, "x", "..", "service.db-journal"), filepath.Join(dir, "Service.DB-WAL")}
	for _, end := range []string{".lock", "-journal", "-wal", "-shm"} {
		files = append(files, path+end)
	}
	before := namesIn(t, dir)
	for _, file := range files {
		if err := db.Backup(ctx, file); err == nil || !strings.Contains(err.Error(), "choose another") {
			t.Errorf("a backup to %s: %v", file, err)
		}
	}
	if after := namesIn(t, dir); !slices.Equal(before, after) {
		t.Errorf("the folder held %q and now %q", before, after)
	}
	// In another folder the names mean nothing.
	if err := db.Backup(ctx, filepath.Join(t.TempDir(), "service.db.v3-1700000000")); err != nil {
		t.Error(err)
	}
}

func namesIn(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	slices.Sort(got)
	return got
}
