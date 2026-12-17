package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/i-Naji/gramux/internal/private"
)

// version is the schema written by this first public build.
const version = 1

// ErrNoDatabase is the error of a database file that is missing or empty.
var ErrNoDatabase = errors.New("no database yet")

// inspect reads the version of a database, whose file and log stay as they
// are. Blank is a file that is missing or has no tables.
func inspect(path string) (have int, blank bool, err error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0, true, nil
	} else if err != nil {
		return 0, false, err
	}
	db, err := reading(path)
	if err != nil {
		return 0, false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return look(db)
}

func look(db interface {
	QueryRow(query string, args ...any) *sql.Row
}) (have int, blank bool, err error) {
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil {
		return 0, false, err
	}
	var tables int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&tables); err != nil {
		return 0, false, err
	}
	return have, have == 0 && tables == 0, nil
}

func unsupportedVersion(path string, have int) error {
	return fmt.Errorf("%s has unsupported database version %d; this build reads version %d; leave the file unchanged and choose another database", path, have, version)
}

// create gives a missing or empty database the schema of this build.
func create(path string) (err error) {
	f, err := private.Create(path)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := private.Protect(path); err != nil {
		return err
	}
	db, err := writer(path, "immediate", nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, blank, err := look(tx); err != nil || !blank {
		return err
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if _, err := tx.Exec(`PRAGMA user_version = 1`); err != nil {
		return err
	}
	return tx.Commit()
}
