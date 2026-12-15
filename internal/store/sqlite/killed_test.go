package sqlite_test

import (
	"database/sql"
	"errors"
	"io/fs"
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
)

// ballast makes the copy of a database take long enough to be cut off.
const ballast = `CREATE TABLE ballast (x);
	INSERT INTO ballast WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 4000) SELECT zeroblob(12000) FROM n;`

// cutOff runs one of the tests below in a process of its own and kills it as
// soon as a new file in dir has something in it.
func cutOff(t *testing.T, dir, test string, env ...string) {
	t.Helper()
	known := map[string]time.Time{} // a later copy can have the name of one that was cut off
	for _, name := range namesIn(t, dir) {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil {
			known[name] = info.ModTime()
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	started := false
	for deadline := time.Now().Add(30 * time.Second); !started && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for _, name := range namesIn(t, dir) {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil || known[name].Equal(info.ModTime()) || strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm") || strings.HasSuffix(name, "-journal") {
				continue
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %v", name, info.Mode().Perm())
			}
			started = started || info.Size() > 0
		}
	}
	_ = cmd.Process.Kill()
	if err := cmd.Wait(); err == nil || !started {
		t.Fatalf("the copy was not cut off: started %v, %v", started, err)
	}
}

func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// good reports whether a file is a whole database of the old version.
func good(t *testing.T, file string) bool {
	t.Helper()
	var ok string
	var v int
	db := sqlitetest.OpenFile(t, file)
	defer db.Close()
	return db.QueryRow(`PRAGMA integrity_check`).Scan(&ok) == nil && ok == "ok" && db.QueryRow(`PRAGMA user_version`).Scan(&v) == nil && v == sqlite.Baseline
}

// However often a start is killed while it copies the database, the good
// copies stay, and nothing half done has the name of one.
func TestCopiesCutOffByAKillDoNotReplaceGoodOnes(t *testing.T) {
	if path := os.Getenv("GRAMUX_TEST_COPY"); path != "" {
		sqlite.NextVersion(t)
		_, err := sqlite.MigrateWith(ctx, path, broken(func(*sql.Tx) error {
			time.Sleep(time.Minute) // the kill came late: do not go further
			return nil
		}))
		t.Logf("not killed: %v", err)
		return
	}
	path := oldDatabase(t)
	dir := filepath.Dir(path)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	earlier := []string{"service.db.v17-100", "service.db.v17-200", "service.db.v17-300"}
	for _, name := range earlier {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db := sqlitetest.OpenFile(t, path)
	if _, err := db.Exec(ballast); err != nil {
		t.Fatal(err)
	}
	db.Close()
	// What a person keeps there is left alone, whatever it looks like.
	for _, name := range []string{"service.db.partial", "service.db.v17-mine.partial", "mine.partial"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	finished := regexp.MustCompile(`^service\.db\.v[0-9]+-[0-9]+$`)
	copies := func() []string {
		var out []string
		for _, name := range namesIn(t, dir) {
			if finished.MatchString(name) {
				out = append(out, name)
				if !good(t, filepath.Join(dir, name)) {
					t.Errorf("%s is not whole", name)
				}
			}
		}
		return out
	}
	for cut, tries := 0, 0; cut < 4; tries++ {
		cutOff(t, dir, "TestCopiesCutOffByAKillDoNotReplaceGoodOnes", "GRAMUX_TEST_COPY="+path)
		if got := copies(); len(got) == 4 && !t.Failed() && tries < 50 {
			// The kill came after the copy was complete: try again.
			for _, name := range got {
				if !slices.Contains(earlier, name) {
					if err := os.Remove(filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			continue
		}
		cut++
		if got := copies(); !slices.Equal(got, earlier) {
			t.Fatalf("after a kill the copies are %q", got)
		}
	}

	backup, err := sqlite.Migrate(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := copies(), []string{filepath.Base(backup), "service.db.v17-200", "service.db.v17-300"}; !sameNames(got, want) {
		t.Errorf("after the upgrade the copies are %q, want %q", got, want)
	}
	if got, want := namesIn(t, dir), []string{"service.db", filepath.Base(backup), "service.db.v17-200", "service.db.v17-300",
		"service.db.partial", "service.db.v17-mine.partial", "mine.partial"}; !sameNames(got, want) {
		t.Errorf("the folder holds %q, want %q", got, want)
	}
}

func sameNames(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func TestABackupCutOffByAKillHasNoFile(t *testing.T) {
	if path := os.Getenv("GRAMUX_TEST_COPY"); path != "" {
		t.Logf("not killed: %v", testkit.DBAt(t, path).Backup(ctx, os.Getenv("GRAMUX_TEST_FILE")))
		return
	}
	path := filepath.Join(t.TempDir(), "service.db")
	db := testkit.DBAt(t, path)
	if _, err := db.Exec(ballast); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "copy.db")
	for range 50 {
		cutOff(t, filepath.Dir(file), "TestABackupCutOffByAKillHasNoFile", "GRAMUX_TEST_COPY="+path, "GRAMUX_TEST_FILE="+file)
		if _, err := os.Stat(file); err != nil || rows(t, file) != 4000 {
			break
		}
		if err := os.Remove(file); err != nil { // complete before the kill: try again
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file of the backup that was cut off: %v", err)
	}
	if err := db.Backup(ctx, file); err != nil {
		t.Errorf("the next backup: %v", err)
	}
	if n := rows(t, file); n != 4000 {
		t.Errorf("the next backup has %d rows", n)
	}
}

// rows is how much ballast a copy has, -1 if it is not whole.
func rows(t *testing.T, file string) (n int) {
	t.Helper()
	db := sqlitetest.OpenFile(t, file)
	defer db.Close()
	if err := db.QueryRow(`SELECT count(*) FROM ballast`).Scan(&n); err != nil {
		return -1
	}
	return n
}
