// Package actions is the journal of what an account was told to do in a
// chat with a bot: every send and every press, written before it happens.
// It makes a repeated request return the first outcome instead of acting
// twice, and it is the record of who did what.
package actions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// ErrKeyReused means a key came back with another request.
var ErrKeyReused = errors.New("actions: the idempotency key was used for another request")

// States of an action.
const (
	Reserved = "reserved" // written; the outcome is not known yet
	Done     = "done"
	Refused  = "refused" // Telegram or a check refused it: nothing happened
)

// New describes an action about to be taken.
type New struct {
	Tenant, Account, Caller string
	Key                     string // the caller's idempotency key, or empty
	Kind, Bot               string
	Request                 []byte // canonical request, compared on reuse of a key
}

// Action is a stored action.
type Action struct {
	ID       string
	State    string
	RandomID int64 // the identifier a send goes out under
	// Attempted is true once a caller claimed the action to carry it out.
	Attempted bool
	Result    []byte
}

// Kept is how long an action, and so its key, is remembered.
const Kept = 30 * 24 * time.Hour

const claimed = "attempted"

// Store keeps actions in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time

	mu        sync.Mutex
	pruned    time.Time
	retention time.Duration
}

// NewStore returns the journal.
func NewStore(db *sqlite.DB, now func() time.Time) *Store {
	return NewStoreWithRetention(db, now, Kept)
}

// NewStoreWithRetention uses the default retry window when unset.
func NewStoreWithRetention(db *sqlite.DB, now func() time.Time, retention time.Duration) *Store {
	if retention <= 0 {
		retention = Kept
	}
	return &Store{db: db, now: now, retention: retention}
}

// prune checks the expiry index at most once an hour.
func (s *Store) prune(ctx context.Context) error {
	now := s.now()
	s.mu.Lock()
	due := now.Sub(s.pruned) >= time.Hour || now.Before(s.pruned)
	if due {
		s.pruned = now
	}
	s.mu.Unlock()
	if !due {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM bot_action WHERE created_at < ?`, now.Add(-s.retention).Unix())
	return err
}

func (s *Store) get(ctx context.Context, n New) (a Action, hash string, err error) {
	var result string
	err = s.db.QueryRowContext(ctx, `SELECT id, state, random_id, result, request_hash FROM bot_action
		WHERE tenant = ? AND account = ? AND caller = ? AND idem_key <> '' AND idem_key = ?`, n.Tenant, n.Account, n.Caller, n.Key).
		Scan(&a.ID, &a.State, &a.RandomID, &result, &hash)
	if a.State == Reserved {
		a.Attempted = result == claimed
	} else {
		a.Result = []byte(result)
	}
	return a, hash, err
}

// Known reports whether a caller used a key before for something that was
// not refused.
func (s *Store) Known(ctx context.Context, tenant, account, caller, key string) (known bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) > 0 FROM bot_action
		WHERE tenant = ? AND account = ? AND caller = ? AND idem_key <> '' AND idem_key = ? AND state <> ?`, tenant, account, caller, key, Refused).Scan(&known)
	return known, err
}

// Begin records an action, or returns the one already recorded under the
// same key of the same caller and account; again is true for the latter. A
// key is its caller's own: another caller cannot hold or guess it. An
// identical retry after a refusal starts a fresh attempt. A key that names a different request
// answers ErrKeyReused. Without a key every call is a new action.
func (s *Store) Begin(ctx context.Context, n New) (a Action, again bool, err error) {
	if err := s.prune(ctx); err != nil {
		return Action{}, false, err
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return Action{}, false, err
	}
	id := hex.EncodeToString(raw[:16])
	random := int64(binary.BigEndian.Uint64(raw[16:]) >> 1)
	sum := sha256.Sum256(append([]byte(n.Kind+"\x00"+n.Bot+"\x00"), n.Request...))
	hash := hex.EncodeToString(sum[:])
	res, err := s.db.ExecContext(ctx, `INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot,
		request_hash, random_id, state, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (tenant, account, caller, idem_key) WHERE idem_key <> '' DO NOTHING`,
		id, n.Tenant, n.Account, n.Caller, n.Key, n.Kind, n.Bot, hash, random, Reserved, s.now().Unix())
	if err != nil {
		return Action{}, false, err
	}
	if inserted, err := res.RowsAffected(); err != nil {
		return Action{}, false, err
	} else if inserted == 1 {
		return Action{ID: id, State: Reserved, RandomID: random}, false, nil
	}
	// The key is taken. If what holds it was refused, this request takes
	// it over; of two callers doing so at once, one wins.
	res, err = s.db.ExecContext(ctx, `UPDATE bot_action SET state = ?, result = '', kind = ?, bot = ?, request_hash = ?,
		random_id = ?, created_at = ?, finished_at = 0
		WHERE tenant = ? AND account = ? AND caller = ? AND idem_key <> '' AND idem_key = ? AND state = ? AND request_hash = ?`,
		Reserved, n.Kind, n.Bot, hash, random, s.now().Unix(), n.Tenant, n.Account, n.Caller, n.Key, Refused, hash)
	if err != nil {
		return Action{}, false, err
	}
	took, err := res.RowsAffected()
	if err != nil {
		return Action{}, false, err
	}
	a, stored, err := s.get(ctx, n)
	if err != nil {
		return Action{}, false, err
	}
	if stored != hash {
		return Action{}, false, ErrKeyReused
	}
	return a, took == 0, nil
}

// Claim marks an action as being carried out, and reports whether this
// caller is the one who may. It is for an action Telegram cannot tell from
// its repeat: whoever does not get the claim must not act.
func (s *Store) Claim(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE bot_action SET result = ? WHERE id = ? AND state = ? AND result = ''`,
		claimed, id, Reserved)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Finish records how an action ended. The first outcome stands: one that
// arrives after it changes nothing.
func (s *Store) Finish(ctx context.Context, id, state string, result []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE bot_action SET state = ?, result = ?, finished_at = ? WHERE id = ? AND state = ?`,
		state, string(result), s.now().Unix(), id, Reserved)
	return err
}

// Entry is one line of the record of who did what.
type Entry struct {
	ID, Caller, Key, Kind, Bot, State string
	// Result holds a compact receipt.
	Result   []byte
	Created  time.Time
	Finished time.Time // zero while the outcome is not known
}

// Recent lists an account's newest actions, newest first.
func (s *Store) Recent(ctx context.Context, tenant, account string, limit int) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, caller, idem_key, kind, bot, state, result, created_at, finished_at
		FROM bot_action WHERE tenant = ? AND account = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, tenant, account, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var result string
		var created, finished int64
		if err := rows.Scan(&e.ID, &e.Caller, &e.Key, &e.Kind, &e.Bot, &e.State, &result, &created, &finished); err != nil {
			return nil, err
		}
		e.Created = time.Unix(created, 0).UTC()
		if e.State != Reserved {
			e.Result = []byte(result)
		}
		if finished != 0 {
			e.Finished = time.Unix(finished, 0).UTC()
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
