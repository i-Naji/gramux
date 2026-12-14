// Package files keeps which chat each file that the service saved came from.
// Every access of an account shares one folder: the record says who may send a
// file on.
package files

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Lock holds off retention between recording a download and renaming it,
// and publication between checking a file and removing it.
func Lock() func() {
	managed.Lock()
	return managed.Unlock
}

var managed sync.Mutex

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

// Add records a file, in place of one of the same name. Two saves in the
// same second need distinct timestamps for retention's second look.
func (s *Store) Add(ctx context.Context, a engine.Account, f File) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO file (tenant, account, name, chat, bytes, created) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant, account, name) DO UPDATE SET chat = excluded.chat, bytes = excluded.bytes, created = max(file.created + 1, excluded.created)`,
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
