// Package sqlite keeps the one service database: it creates the
// schema, lets one process own the file, copies it, and opens it with
// its settings.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite" // pure-Go driver, no cgo

	"github.com/i-Naji/gramux/internal/filelock"
	"github.com/i-Naji/gramux/internal/private"
)

// readers is how many reads run side by side.
const readers = 4

// DB is the service database: one connection that writes, and a few that
// only read. In WAL mode a read goes on beside a write and sees what was
// committed before it began, so no read waits for a commit to reach the
// disk.
//
// QueryContext and QueryRowContext read; ExecContext, BeginTx and
// WriteRowContext write, as do the embedded methods that take no context.
// Statements are prepared once and kept: their texts are fixed.
type DB struct {
	*sql.DB // the writer
	reader  *sql.DB
	health  *health
	path    string

	reads, writes statements
}

// Open opens the database at path, in WAL mode with full synchronous commits
// and a 5 s busy timeout. A missing or empty file becomes a new database. A
// file with another schema version is refused and left unchanged.
func Open(path string) (*DB, error) {
	if err := ready(path); errors.Is(err, ErrNoDatabase) {
		if err := create(path); err != nil {
			return nil, fmt.Errorf("create %s: %w", path, err)
		}
	} else if err != nil {
		return nil, err
	}
	return open(path)
}

// open opens a database that is there and of this version. It makes none.
func open(path string) (*DB, error) {
	if err := private.Protect(path); err != nil {
		return nil, err
	}
	// The log beside it holds the same data.
	if err := private.Folder(filepath.Dir(path)); err != nil {
		return nil, err
	}
	h := &health{}
	w, err := writer(path, "", h)
	if err != nil {
		return nil, err
	}
	reader, err := pool(path, readers, nil, "query_only(ON)", "busy_timeout(5000)", "cache_size(-2048)")
	if err != nil {
		w.Close()
		return nil, err
	}
	return &DB{DB: w, reader: reader, health: h, path: path}, nil
}

// OpenExisting is Open for the commands beside the service: where Open would
// make a new database it fails with ErrNoDatabase.
func OpenExisting(path string) (*DB, error) {
	if err := ready(path); err != nil {
		return nil, err
	}
	return open(path)
}

// ready reports why the database at path cannot be opened as it is.
func ready(path string) error {
	have, blank, err := inspect(path)
	switch {
	case err != nil:
		return fmt.Errorf("open %s: %w", path, err)
	case blank:
		return fmt.Errorf("%s: %w", path, ErrNoDatabase)
	case have != version:
		return unsupportedVersion(path, have)
	}
	return nil
}

// writer is the one connection that writes. Its transactions begin with
// txlock, such as "immediate"; empty leaves it to SQLite.
func writer(path, txlock string, h *health) (*sql.DB, error) {
	var more url.Values
	if txlock != "" {
		more = url.Values{"_txlock": {txlock}}
	}
	return poolOf(h, path, 1, more, "journal_mode(WAL)", "synchronous(FULL)", "busy_timeout(5000)", "cache_size(-8192)", "foreign_keys(ON)")
}

// reading is one connection that only looks at a database and leaves the file
// and its log as they are. The last connection to close folds the log into
// the file, unless it is read-only. One that is read-only leaves an empty log
// and its index behind where there was none, so that is for a log with
// something in it, such as a crash leaves; then only the index is made anew.
func reading(path string) (*sql.DB, error) {
	path, err := filelock.Real(path)
	if err != nil {
		return nil, err
	}
	mode := "rw"
	if log, err := os.Stat(path + "-wal"); err == nil && log.Size() > 0 {
		mode = "ro"
	}
	return pool(path, 1, url.Values{"mode": {mode}}, "busy_timeout(5000)")
}

// address is the path as SQLite's URI, which for C:\x is file:///C:/x.
func address(path string) string {
	if filepath.VolumeName(path) == "" {
		return "file:" + (&url.URL{Path: path}).EscapedPath()
	}
	return "file://" + (&url.URL{Path: "/" + filepath.ToSlash(path)}).EscapedPath()
}

// pool is up to n connections to an existing file, each with the pragmas.
func pool(path string, n int, more url.Values, pragmas ...string) (*sql.DB, error) {
	return poolOf(nil, path, n, more, pragmas...)
}

// poolOf is pool whose transactions, when h is set, are reported to it.
func poolOf(h *health, path string, n int, more url.Values, pragmas ...string) (*sql.DB, error) {
	query := url.Values{"mode": {"rw"}, "_pragma": pragmas}
	for k, v := range more {
		query[k] = v
	}
	dsn := address(path) + "?" + query.Encode()
	var db *sql.DB
	var err error
	if h != nil {
		db, err = tracked(dsn, h)
	} else {
		db, err = sql.Open("sqlite", dsn)
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(n)
	db.SetMaxIdleConns(n)
	return db, nil
}

// statements are the prepared statements of one pool, by text.
type statements struct {
	mu sync.RWMutex
	m  map[string]*sql.Stmt
}

func (s *statements) get(ctx context.Context, db *sql.DB, query string) (*sql.Stmt, error) {
	s.mu.RLock()
	st := s.m[query]
	s.mu.RUnlock()
	if st != nil {
		return st, nil
	}
	st, err := db.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if first := s.m[query]; first != nil {
		st.Close()
		return first, nil
	}
	if s.m == nil {
		s.m = map[string]*sql.Stmt{}
	}
	s.m[query] = st
	return st, nil
}

// QueryContext reads rows.
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	st, err := d.reads.get(ctx, d.reader, query)
	if err != nil {
		return nil, err
	}
	return st.QueryContext(ctx, args...)
}

// QueryRowContext reads one row.
func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	st, err := d.reads.get(ctx, d.reader, query)
	if err != nil {
		return d.reader.QueryRowContext(ctx, query, args...) // carries the error
	}
	return st.QueryRowContext(ctx, args...)
}

// ExecContext writes.
func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	st, err := d.writes.get(ctx, d.DB, query)
	if err != nil {
		return nil, err
	}
	return st.ExecContext(ctx, args...)
}

// WriteRowContext writes and returns the one row the statement returns.
func (d *DB) WriteRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.DB.QueryRowContext(ctx, query, args...)
}

// Close closes both sides. The writer goes last: it folds the log back into
// the database file.
func (d *DB) Close() error { return errors.Join(d.reader.Close(), d.DB.Close()) }
