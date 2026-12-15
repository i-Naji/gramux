package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/i-Naji/gramux/internal/filelock"
)

// Migration is one step of the schema. Up changes a database of the version
// before it into one of Version; PRAGMA user_version is set for it.
type Migration struct {
	Version int
	Name    string
	Up      func(*sql.Tx) error
}

// migrations are the steps in order, without gaps. The last one's version is
// the version this build reads and writes.
var migrations = []Migration{
	{1, "plain idempotency keys", plainKeys},
	{2, "compact receipts", compactReceipts},
	{3, "every table in every database", everyTable},
	{4, "credentials and account identities", credentials},
	{5, "one waiting approval for each request", oneApproval},
	{6, "where downloaded files came from", downloadedFiles},
	{7, "a code to compare on the consent card", consentCode},
	{8, "the parts of an action", actionParts},
	{9, "one record for a channel of several names", sourceAliases},
	{10, "revisions of the chat list", chatRevisions},
	{11, "each update of a bot once", botUpdatesOnce},
	{12, "what a catch-up left out", catchUpLeft},
	{13, "deletion by age", upkeep},
	{14, "no mirror of posts", noMirror},
	{15, "search terms done", termsDone},
	{16, "owner questions", func(tx *sql.Tx) error { _, err := tx.Exec(questionSchema); return err }},
	{17, "formatted owner cards", func(tx *sql.Tx) error { _, err := tx.Exec(questionCard); return err }},
}

// version is the schema version of this build.
var version = migrations[len(migrations)-1].Version

// ErrOldVersion is the error of opening a database that an older build wrote.
var ErrOldVersion = errors.New("stop the service and run gramux migrate, or start gramux serve: each makes a backup and upgrades it")

// ErrNoDatabase is the error of a database file that is missing or empty.
var ErrNoDatabase = errors.New("no database yet")

// Migrate brings an older database up to date and returns the path of the
// copy it made before; "" means that there was nothing to do. The copy is
// whole and checked before anything changes, and the steps are one
// transaction, so a failure leaves the database as it was. The caller holds
// Lock. A missing or empty database is ErrNoDatabase: Open makes a new one.
func Migrate(ctx context.Context, path string) (backup string, err error) {
	return migrate(ctx, path, migrations)
}

func migrate(ctx context.Context, path string, steps []Migration) (backup string, err error) {
	have, blank, err := inspect(path)
	if err != nil {
		return "", err
	}
	want := steps[len(steps)-1].Version
	switch {
	case blank:
		return "", fmt.Errorf("%s: %w", path, ErrNoDatabase)
	case have > want:
		return "", tooNew(path, have, want)
	case have == want:
		return "", nil
	}
	if path, err = filelock.Real(path); err != nil {
		return "", err
	}
	sweep(path)
	if backup, err = backUp(ctx, path, have); err != nil {
		return "", fmt.Errorf("the backup before the upgrade of %s failed, so it was not upgraded: %w", path, err)
	}
	// One more than is kept in the end: if the upgrade fails, the new one goes
	// and no older one was given up for it. Starts that are cut off after their
	// backup do not pile up copies either.
	prune(path, keepBackups+1)
	if err := upgrade(ctx, path, steps); err != nil {
		err = fmt.Errorf("upgrade %s from version %d to %d: %w", path, have, want, err)
		if now, _, look := inspect(path); look != nil || now != have {
			return backup, fmt.Errorf("%w; the database as it was is in %s", err, backup)
		}
		// Nothing changed, so the copy is of no use, and a service that is
		// started again and again would fill the disk with them.
		_ = os.Remove(backup)
		return "", fmt.Errorf("%w; the database is as it was", err)
	}
	prune(path, keepBackups)
	return backup, nil
}

// upgrade runs the steps that the database lacks in one transaction.
func upgrade(ctx context.Context, path string, steps []Migration) (err error) {
	db, err := writer(path, "immediate", nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil && ctx.Err() != nil {
			// It may say only that the transaction is over, or be the real fault.
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		err = errors.Join(err, db.Close())
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var have int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	for _, m := range steps {
		if m.Version <= have {
			continue
		}
		if err := m.Up(tx); err != nil {
			return fmt.Errorf("step %d (%s): %w", m.Version, m.Name, err)
		}
		if err := setVersion(tx, m.Version); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// create gives a missing or empty database the schema of today.
func create(path string) (err error) {
	// The file holds message text and access hashes. It is created private;
	// SQLite gives its journal files the mode of the database file.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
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
		return err // not blank: someone else made it in the meantime
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if err := setVersion(tx, version); err != nil {
		return err
	}
	return tx.Commit()
}

func setVersion(tx *sql.Tx, v int) error {
	_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", v))
	return err
}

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

func tooNew(path string, have, want int) error {
	return fmt.Errorf("%s: unsupported database version %d: this build knows versions up to %d; use a newer gramux, or restore a backup", path, have, want)
}
