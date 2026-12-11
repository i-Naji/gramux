package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"sync"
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

	reads, writes statements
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
