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

// Left are the chats that the caller's catch-ups did not read, each with the time
// from which it still has to be read.
func (s *Store) Left(ctx context.Context, tenant, caller, account string) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat, since FROM catch_up_left WHERE tenant = ? AND caller = ? AND account = ?`, tenant, caller, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var chat string
		var since int64
		if err := rows.Scan(&chat, &since); err != nil {
			return nil, err
		}
		out[chat] = time.Unix(since, 0).UTC()
	}
	return out, rows.Err()
}

// Set moves the caller's mark on the account, never back, forgets the chats that
// were read and keeps those that were left.
func (s *Store) Set(ctx context.Context, tenant, caller, account string, at time.Time, read []string, left map[string]time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO catch_up_mark (tenant, caller, account, at) VALUES (?,?,?,?)
		ON CONFLICT (tenant, caller, account) DO UPDATE SET at = max(at, excluded.at)`, tenant, caller, account, at.Unix()); err != nil {
		return err
	}
	for _, chat := range read {
		if _, err := tx.ExecContext(ctx, `DELETE FROM catch_up_left WHERE tenant = ? AND caller = ? AND account = ? AND chat = ?`, tenant, caller, account, chat); err != nil {
			return err
		}
	}
	for chat, since := range left {
		if _, err := tx.ExecContext(ctx, `INSERT INTO catch_up_left (tenant, caller, account, chat, since) VALUES (?,?,?,?,?)
			ON CONFLICT DO UPDATE SET since = min(since, excluded.since)`, tenant, caller, account, chat, since.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}
