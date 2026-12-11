package state

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// Owner is the person paired with a bot account: the one who drives it.
type Owner struct {
	ID       int64
	Name     string
	PairedAt time.Time
}

// BotOwner returns the owner paired with a bot account.
func (s *Store) BotOwner(ctx context.Context, a engine.Account) (Owner, bool, error) {
	var o Owner
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT owner_id, owner_name, paired_at FROM bot_owner WHERE tenant = ? AND account = ?`,
		a.Tenant, a.User).Scan(&o.ID, &o.Name, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Owner{}, false, nil
	}
	if err != nil {
		return Owner{}, false, err
	}
	o.PairedAt = time.Unix(at, 0).UTC()
	return o, true, nil
}

// SetBotOwner pairs a bot account with a person, replacing any owner.
func (s *Store) SetBotOwner(ctx context.Context, a engine.Account, o Owner) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO bot_owner (tenant, account, owner_id, owner_name, paired_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (tenant, account) DO UPDATE SET owner_id = excluded.owner_id, owner_name = excluded.owner_name, paired_at = excluded.paired_at`,
		a.Tenant, a.User, o.ID, o.Name, o.PairedAt.Unix())
	return err
}

// ClearBotOwner unpairs a bot account.
func (s *Store) ClearBotOwner(ctx context.Context, a engine.Account) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bot_owner WHERE tenant = ? AND account = ?`, a.Tenant, a.User)
	return err
}
