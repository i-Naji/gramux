// Package files keeps which chat each file that the service saved came from.
// Every access of an account shares one folder: the record says who may send a
// file on.
package files

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// File is a file the service saved.
type File struct {
	Name  string // in the account's managed folder
	Chat  string // whose message or photo it was
	Bytes int64
}

// Store keeps the records in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
}

// New returns a store.
func New(db *sqlite.DB, now func() time.Time) *Store { return &Store{db: db, now: now} }

// Add records a file, in place of one of the same name.
func (s *Store) Add(ctx context.Context, a engine.Account, f File) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO file (tenant, account, name, chat, bytes, created) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant, account, name) DO UPDATE SET chat = excluded.chat, bytes = excluded.bytes, created = excluded.created`,
		a.Tenant, a.User, f.Name, f.Chat, f.Bytes, s.now().Unix())
	return err
}

// Get returns the record of a file, if there is one.
func (s *Store) Get(ctx context.Context, a engine.Account, name string) (File, bool, error) {
	f := File{Name: name}
	err := s.db.QueryRowContext(ctx, `SELECT chat, bytes FROM file WHERE tenant = ? AND account = ? AND name = ?`, a.Tenant, a.User, name).Scan(&f.Chat, &f.Bytes)
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, false, nil
	}
	return f, err == nil, err
}
