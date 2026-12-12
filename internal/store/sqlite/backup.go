package sqlite

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/filelock"
)

// keepBackups is how many copies made by upgrades stay beside a database.
const keepBackups = 3

// partial ends the name of a copy that is not finished. Only a whole and
// checked copy gets the name it was asked for.
const partial = ".partial"

// Backup writes a copy of the database to file, which must not exist: whole,
// checked, and readable only by the owner. The service may go on reading and
// writing; the copy holds what was committed when it began. The file appears
// when the copy is complete. A copy that fails is removed; one that a kill
// cuts off stays as <file>.<number>.partial.
func (d *DB) Backup(ctx context.Context, file string) error {
	path, err := filelock.Real(d.path)
	if err != nil {
		return err
	}
	if file, err = filelock.Real(file); err != nil {
		return err
	}
	if reserved(path, file) {
		return fmt.Errorf("%s is a name that the database, its lock or its upgrades use, and what is there gets overwritten or deleted; choose another", file)
	}
	if _, err := os.Lstat(file); err == nil {
		return exists(file)
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*"+partial) // mode 0600
	if err != nil {
		return err
	}
	return copyTo(ctx, path, tmp, file)
}

func exists(file string) error {
	return fmt.Errorf("%s exists; a backup never replaces a file", file)
}

// reserved reports whether file is one that the database at path, its lock
// or its upgrades make beside it, however its name and folder are spelled.
func reserved(path, file string) bool {
	here, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return false
	}
	there, err := os.Stat(filepath.Dir(file))
	if err != nil || !os.SameFile(here, there) {
		return false
	}
	// Some file systems take capital and small letters for the same.
	end, ok := strings.CutPrefix(strings.ToLower(filepath.Base(file)), strings.ToLower(filepath.Base(path)))
	if !ok {
		return false
	}
	switch end {
	case ".lock", "-journal", "-wal", "-shm":
		return true
	}
	return automatic.MatchString(end) || unfinished.MatchString(end)
}

// backUp copies a database of version v to <database>.v<v>-<unix time>. The
// caller holds the database's lock.
func backUp(ctx context.Context, path string, v int) (file string, err error) {
	// The newest copy has the highest time, also after the clock went back.
	at := time.Now().Unix()
	if made := backups(path); len(made) > 0 && made[0].at >= at {
		at = made[0].at + 1
	}
	file = fmt.Sprintf("%s.v%d-%d", path, v, at)
	tmp, err := os.OpenFile(file+partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if err := copyTo(ctx, path, tmp, file); err != nil {
		return "", err
	}
	return file, nil
}

// copyTo copies the database at path into tmp, a new and empty file beside
// file, and checks the copy. When it has reached the disk it becomes file.
// VACUUM INTO accepts an empty file; made by the caller, it is private from
// its first moment and never someone else's.
func copyTo(ctx context.Context, path string, tmp *os.File, file string) (err error) {
	placed := false
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
			_ = os.Remove(tmp.Name() + "-journal")
			if placed {
				_ = os.Remove(file)
			}
		}
	}()
	if err := tmp.Close(); err != nil {
		return err
	}
	have, err := vacuumInto(ctx, path, tmp.Name())
	if err != nil {
		return err
	}
	if err := check(ctx, tmp.Name(), have); err != nil {
		return fmt.Errorf("the copy is not good: %w", err)
	}
	if err := flush(tmp.Name()); err != nil {
		return err
	}
	if err := place(tmp.Name(), file); err != nil {
		return err
	}
	placed = true
	return flushFolder(filepath.Dir(file))
}

// cutOff ends the name of a copy that Backup did not finish, and of its
// journal.
var cutOff = regexp.MustCompile(`\.[0-9]+\.partial(-journal)?$`)

// Unfinished returns the files beside a backup that earlier ones left when they
// were killed.
func Unfinished(file string) []string {
	entries, _ := os.ReadDir(filepath.Dir(file))
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && cutOff.MatchString(e.Name()) {
			out = append(out, filepath.Join(filepath.Dir(file), e.Name()))
		}
	}
	return out
}

// place gives a finished copy its name, unless a file has it.
func place(tmp, file string) error {
	// A link, unlike a rename, never replaces a file.
	err := os.Link(tmp, file)
	switch {
	case err == nil:
		_ = os.Remove(tmp) // the copy is good; the next upgrade tries again
		return nil
	case errors.Is(err, os.ErrExist):
		return exists(file)
	}
	// This file system has no hard links. A rename that refuses to replace is
	// as good, where there is one.
	switch err := renameNew(tmp, file); {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrExist):
		return exists(file)
	}
	if _, err := os.Lstat(file); err == nil {
		return exists(file)
	}
	return os.Rename(tmp, file)
}

// vacuumInto copies the database and returns its version.
func vacuumInto(ctx context.Context, path, file string) (have int, err error) {
	db, err := reading(path)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&have); err != nil {
		return 0, err
	}
	_, err = db.ExecContext(ctx, `VACUUM INTO ?`, file)
	return have, err
}

// check reads a whole copy and compares its version.
func check(ctx context.Context, file string, want int) (err error) {
	db, err := pool(file, 1, nil, "query_only(ON)")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var found string // "ok", or the first fault
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&found); err != nil {
		return err
	}
	if found != "ok" {
		return errors.New(found)
	}
	var have int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	if have != want {
		return fmt.Errorf("it has version %d, not %d", have, want)
	}
	return nil
}

// flush sends a file to the disk: VACUUM INTO does not.
func flush(file string) error {
	f, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// flushFolder sends the names in a folder to the disk.
func flushFolder(name string) error {
	if runtime.GOOS == "windows" {
		return nil // a folder cannot be flushed there
	}
	dir, err := os.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// made is a copy that an upgrade made.
type made struct {
	file string
	at   int64
}

// What follows the database's name in that of a copy an upgrade made, and in
// those of a copy it did not finish.
var (
	automatic  = regexp.MustCompile(`^\.v[0-9]+-([0-9]+)$`)
	unfinished = regexp.MustCompile(`^\.v[0-9]+-[0-9]+\.partial(-journal)?$`)
)

// madeAt returns the time in the name of a copy that an upgrade of the
// database at path made; ok is false for any other name.
func madeAt(path, name string) (at int64, ok bool) {
	rest, ok := strings.CutPrefix(name, filepath.Base(path))
	if !ok {
		return 0, false
	}
	m := automatic.FindStringSubmatch(rest)
	if m == nil {
		return 0, false
	}
	at, err := strconv.ParseInt(m[1], 10, 64)
	return at, err == nil
}

// backups are the copies that upgrades of the database at path made, newest
// first.
func backups(path string) []made {
	entries, _ := os.ReadDir(filepath.Dir(path))
	var out []made
	for _, e := range entries {
		if at, ok := madeAt(path, e.Name()); ok && e.Type().IsRegular() {
			out = append(out, made{filepath.Join(filepath.Dir(path), e.Name()), at})
		}
	}
	slices.SortFunc(out, func(a, b made) int { return cmp.Compare(b.at, a.at) })
	return out
}

// prune deletes all but the newest finished copies that upgrades made. One
// that cannot be deleted stays until the next upgrade.
func prune(path string, keep int) {
	if list := backups(path); len(list) > keep {
		for _, old := range list[keep:] {
			_ = os.Remove(old.file)
		}
	}
}

// sweep deletes the copies that upgrades did not finish. The caller holds the
// database's lock, so nobody is making one.
func sweep(path string) {
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if end, ok := strings.CutPrefix(e.Name(), filepath.Base(path)); ok && unfinished.MatchString(end) && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(filepath.Dir(path), e.Name()))
		}
	}
}
