// Package audit keeps a durable record of what callers did and were refused:
// every write to Telegram or to the service host, and every refused call.
// It stores who, when, which account and chat, the outcome and the
// identifiers of what was sent, never the text: a payload is kept only as
// the hash the action journal computed.
package audit

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// DefaultRetention is how long entries are kept unless configured.
const DefaultRetention = 90 * 24 * time.Hour

// Entry is one audited call.
type Entry struct {
	At       time.Time `json:"at"`
	Tenant   string    `json:"tenant,omitempty"`
	Account  string    `json:"account"`
	Caller   string    `json:"caller"`
	Action   string    `json:"action"`
	Target   string    `json:"target,omitempty"`
	Outcome  string    `json:"outcome"`
	ActionID string    `json:"action_id,omitempty"`
	// PayloadHash is the journal's hash of the request, for writes that go
	// through the journal.
	PayloadHash string `json:"payload_hash,omitempty"`
	MessageIDs  string `json:"message_ids,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// Query selects entries, newest first.
type Query struct {
	Tenant, Caller, Account string // empty is any
	Since                   time.Time
	DeniedOnly              bool
	Limit                   int // default 50, at most 1000
}

// Store keeps entries in the service database.
type Store struct {
	db        *sqlite.DB
	now       func() time.Time
	retention time.Duration

	pruneMu sync.Mutex
	pruned  time.Time
}

// New returns a store that keeps entries for retention, or the default
// when retention is 0.
func New(db *sqlite.DB, now func() time.Time, retention time.Duration) *Store {
	if retention <= 0 {
		retention = DefaultRetention
	}
	return &Store{db: db, now: now, retention: retention}
}

// Record adds an entry, taking the payload hash from the action journal,
// and drops expired entries at most once an hour.
func (s *Store) Record(ctx context.Context, e Entry) error {
	if e.At.IsZero() {
		e.At = s.now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit
		(at, tenant, account, caller, action, target, outcome, action_id, payload_hash, message_ids, reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, COALESCE((SELECT request_hash FROM bot_action WHERE id = ? AND ? <> ''), ''), ?, ?)`,
		e.At.UnixMilli(), e.Tenant, e.Account, e.Caller, e.Action, e.Target, e.Outcome, e.ActionID,
		e.ActionID, e.ActionID, e.MessageIDs, e.Reason)
	if err != nil {
		return err
	}
	s.prune(ctx)
	return nil
}

func (s *Store) prune(ctx context.Context) {
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()
	now := s.now()
	if now.Sub(s.pruned) < time.Hour {
		return
	}
	s.pruned = now
	_, _ = s.db.ExecContext(ctx, `DELETE FROM audit WHERE at < ?`, now.Add(-s.retention).UnixMilli())
}

// List returns entries, newest first.
func (s *Store) List(ctx context.Context, q Query) ([]Entry, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 1000)
	var where []string
	var args []any
	add := func(clause string, v any) { where = append(where, clause); args = append(args, v) }
	if q.Tenant != "" {
		add("tenant = ?", q.Tenant)
	}
	if q.Caller != "" {
		add("caller = ?", q.Caller)
	}
	if q.Account != "" {
		add("account = ?", q.Account)
	}
	if !q.Since.IsZero() {
		add("at >= ?", q.Since.UnixMilli())
	}
	if q.DeniedOnly {
		add("outcome = ?", "forbidden")
	}
	sqlText := `SELECT at, tenant, account, caller, action, target, outcome, action_id, payload_hash, message_ids, reason FROM audit`
	if len(where) > 0 {
		sqlText += " WHERE " + strings.Join(where, " AND ")
	}
	sqlText += " ORDER BY at DESC, id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var at int64
		if err := rows.Scan(&at, &e.Tenant, &e.Account, &e.Caller, &e.Action, &e.Target, &e.Outcome, &e.ActionID,
			&e.PayloadHash, &e.MessageIDs, &e.Reason); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
