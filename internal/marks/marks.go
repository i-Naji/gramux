// Package marks keeps where a caller's catch-up last ended, per account,
// so the next one starts there.
package marks

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Store keeps the marks.
type Store struct{ db *sqlite.DB }

// New wraps an open database whose schema is applied.
func New(db *sqlite.DB) *Store { return &Store{db: db} }

// Get is the caller's mark on the account, if it has one.
func (s *Store) Get(ctx context.Context, tenant, caller, account string) (time.Time, bool, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT at FROM catch_up_mark WHERE tenant = ? AND caller = ? AND account = ?`, tenant, caller, account).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return time.Unix(at, 0).UTC(), err == nil, err
}

// Set moves the caller's mark on the account.
func (s *Store) Set(ctx context.Context, tenant, caller, account string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO catch_up_mark (tenant, caller, account, at) VALUES (?,?,?,?)
		ON CONFLICT (tenant, caller, account) DO UPDATE SET at = excluded.at`, tenant, caller, account, at.Unix())
	return err
}
