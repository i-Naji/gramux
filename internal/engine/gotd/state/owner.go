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

// ErrHasOwner means that a bot account is paired already. ClearBotOwner comes
// before another pairing.
var ErrHasOwner = errors.New("the bot has an owner already")

// SetBotOwner pairs a bot account with a person, unless it has an owner.
func (s *Store) SetBotOwner(ctx context.Context, a engine.Account, o Owner) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO bot_owner (tenant, account, owner_id, owner_name, paired_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (tenant, account) DO NOTHING`, a.Tenant, a.User, o.ID, o.Name, o.PairedAt.Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrHasOwner
	}
	return nil
}

// ClearBotOwner unpairs a bot account.
func (s *Store) ClearBotOwner(ctx context.Context, a engine.Account) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bot_owner WHERE tenant = ? AND account = ?`, a.Tenant, a.User)
	return err
}
