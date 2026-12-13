// Package identity keeps which Telegram user each account is. An account is
// a name in the configuration, and approvals, jobs and caches go by it; with
// another user's authorization under the same name they would become that
// user's.
package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Kinds of Telegram user.
const (
	User = "user"
	Bot  = "bot"
)

// Identity is the Telegram user of an account.
type Identity struct {
	ID   int64
	Kind string
	Seen time.Time // when it last connected
}

// Store keeps identities in the service database.
type Store struct{ db *sqlite.DB }

// New returns a store.
func New(db *sqlite.DB) *Store { return &Store{db: db} }

// Get returns who an account is. It is not known before the first
// connection.
func (s *Store) Get(ctx context.Context, a engine.Account) (Identity, bool, error) {
	var i Identity
	var seen int64
	err := s.db.QueryRowContext(ctx, `SELECT tg_id, kind, seen_at FROM account_identity WHERE tenant = ? AND account = ?`, a.Tenant, a.User).Scan(&i.ID, &i.Kind, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, false, nil
	}
	if err != nil {
		return Identity{}, false, err
	}
	i.Seen = time.Unix(seen, 0).UTC()
	return i, true, nil
}

// Settle says whether a connection is the account's. The first one makes the
// account its user's; one of another user is refused with *engine.OtherUser.
func (s *Store) Settle(ctx context.Context, a engine.Account, id int64, kind string, now time.Time) error {
	var was int64
	if err := s.db.WriteRowContext(ctx, `INSERT INTO account_identity (tenant, account, tg_id, kind, seen_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (tenant, account) DO UPDATE SET seen_at = CASE WHEN tg_id = excluded.tg_id THEN excluded.seen_at ELSE seen_at END
		RETURNING tg_id`, a.Tenant, a.User, id, kind, now.Unix()).Scan(&was); err != nil {
		return err
	}
	if was != id {
		return &engine.OtherUser{Account: a, Was: was, Is: id}
	}
	return nil
}

// Cleared is what Forget took away, besides caches.
type Cleared struct {
	Approvals, Jobs int
	// Known is whether the account's Telegram user was on record. If not,
	// what is kept by user, such as the chat list, could not be found and
	// stays.
	Known bool
}

// The tables that Forget empties: those of an account by its name, and those
// of its Telegram user. The journal of sends, the audit log and what counts
// against the caps stay: they say what was done.
var (
	byName = []string{"outbox", "mirror_gap", "mirror_seen", "mirror_message", "bot_message", "bot_chat", "bot_press", "bot_event", "bot_deleted", "bot_approval_press", "catch_up_left",
		"bot_owner", "catch_up_mark", "file", "account_identity"}
	byUser = []string{"access_hash", "peer", "source_alias", "bot_peer", "update_state", "channel_state", "chat", "chat_load_state", "chat_load",
		"chat_message", "chat_sync", "run_state", "chat_counts", "saved_sent", "saved_read"}
)

// Forget makes an account's name free for another user, in one step: it ends
// the approvals that wait for it, or on cards it sent, and removes its jobs,
// its caches, a bot's pairing with its owner, and who it was. bot says that the
// configuration has the account as one.
func (s *Store) Forget(ctx context.Context, a engine.Account, bot bool, now time.Time) (Cleared, error) {
	was, known, err := s.Get(ctx, a)
	if err != nil {
		return Cleared{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Cleared{}, err
	}
	defer func() { _ = tx.Rollback() }()
	n := Cleared{Known: known}
	exec := func(rows *int, query string, args ...any) {
		if err != nil {
			return
		}
		var res sql.Result
		if res, err = tx.ExecContext(ctx, query, args...); err == nil && rows != nil {
			var count int64
			count, err = res.RowsAffected()
			*rows += int(count)
		}
	}
	// An approved write without an outcome was cut off while it was made: its
	// card, too, is in a chat that the new user does not have.
	exec(&n.Approvals, `UPDATE approval SET state = ?, reason = 'account_replaced', payload = '', decided = ?
		WHERE tenant = ? AND (account = ? OR card_account = ?) AND state IN (?, ?, ?)`,
		approval.Failed, now.Unix(), a.Tenant, a.User, a.User, approval.Pending, approval.Approved, approval.CarryingOut)
	// The rest of a message that the old user began is not sent as the new one.
	exec(nil, `UPDATE bot_action SET state = ?, finished_at = ? WHERE tenant = ? AND account = ? AND state = ? AND attempted_at <> 0`,
		actions.Uncertain, now.Unix(), a.Tenant, a.User, actions.Reserved)
	const its = ` WHERE action_id IN (SELECT id FROM bot_action WHERE tenant = ? AND account = ? AND state = ?)`
	exec(nil, `UPDATE action_part SET body = ''`+its, a.Tenant, a.User, actions.Uncertain)
	exec(nil, `DELETE FROM action_part`+its, a.Tenant, a.User, actions.Reserved)
	for _, table := range []string{"job_source", "job_record"} {
		exec(nil, `DELETE FROM `+table+` WHERE job_id IN (SELECT id FROM job WHERE tenant = ? AND account = ?)`, a.Tenant, a.User)
	}
	exec(&n.Jobs, `DELETE FROM job WHERE tenant = ? AND account = ?`, a.Tenant, a.User)
	for _, table := range byName {
		exec(nil, `DELETE FROM `+table+` WHERE tenant = ? AND account = ?`, a.Tenant, a.User)
	}
	if known {
		// Unless the same person is here under another name.
		for _, table := range byUser {
			exec(nil, `DELETE FROM `+table+` WHERE user_id = ? AND NOT EXISTS (SELECT 1 FROM account_identity WHERE tg_id = ?)`, was.ID, was.ID)
		}
	}
	if bot || was.Kind == Bot {
		// Status messages are edited by their number in the chat with the bot.
		exec(nil, `DELETE FROM owner_status WHERE tenant = ?`, a.Tenant)
	}
	if err != nil {
		return Cleared{}, err
	}
	return n, tx.Commit()
}
