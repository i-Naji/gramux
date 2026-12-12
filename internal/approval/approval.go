// Package approval keeps writes that wait for the owner's approval. A
// request is stored with the hash of its exact payload and a secret nonce
// that only the approval card carries; once decided, its payload is
// cleared and only the outcome stays.
package approval

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// States of a request.
const (
	Pending  = "pending"
	Approved = "approved" // carried out; see Result
	Failed   = "failed"   // approved, but carrying it out failed
	Denied   = "denied"
	Expired  = "expired"
)

// Request is a write waiting for, or decided by, the owner.
type Request struct {
	ID          string    `json:"approval_id"`
	Tenant      string    `json:"-"`
	Account     string    `json:"account"`
	Caller      string    `json:"caller"`
	Action      string    `json:"action"` // send, edit, delete, react
	Chat        string    `json:"chat"`
	Payload     string    `json:"-"` // the request, until decided
	PayloadHash string    `json:"-"`
	Grant       string    `json:"-"` // the caller's grant, to carry it out
	Nonce       string    `json:"-"`
	State       string    `json:"state"`
	Result      string    `json:"-"`
	Reason      string    `json:"reason,omitempty"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires_at"`
	Decided     time.Time `json:"decided_at,omitzero"`
	CardAccount string    `json:"-"`
	CardChat    string    `json:"-"`
	CardMessage int       `json:"-"`
	// Credential is who asked, and GrantDigest what it was allowed then.
	// Both are empty in a request from before they were kept.
	Credential  string `json:"-"`
	GrantDigest string `json:"-"`
}

// Store keeps requests in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
}

// New returns a store.
func New(db *sqlite.DB, now func() time.Time) *Store { return &Store{db: db, now: now} }

func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Add stores a new pending request, giving it an id and a nonce.
func (s *Store) Add(ctx context.Context, r Request) (Request, error) {
	id := make([]byte, 5)
	if _, err := rand.Read(id); err != nil {
		return Request{}, err
	}
	r.ID, r.Nonce, r.State, r.Created = hex.EncodeToString(id), random(12), Pending, s.now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO approval (id, tenant, account, caller, action, chat, payload, payload_hash,
		grant_json, nonce, state, created, expires, credential, grant_digest) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Tenant, r.Account, r.Caller, r.Action, r.Chat, r.Payload, r.PayloadHash, r.Grant, r.Nonce, r.State,
		r.Created.Unix(), r.Expires.Unix(), r.Credential, r.GrantDigest)
	return r, err
}

// Card records where the approval card was posted.
func (s *Store) Card(ctx context.Context, id, account, chat string, msg int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE approval SET card_account = ?, card_chat = ?, card_msg = ? WHERE id = ?`, account, chat, msg, id)
	return err
}

// ErrNotFound means there is no such request.
var ErrNotFound = errors.New("approval: no such request")

// Get returns a request.
func (s *Store) Get(ctx context.Context, id string) (Request, error) {
	var r Request
	var created, expires, decided int64
	err := s.db.QueryRowContext(ctx, `SELECT id, tenant, account, caller, action, chat, payload, payload_hash, grant_json, nonce,
		state, result, reason, created, expires, decided, card_account, card_chat, card_msg, credential, grant_digest FROM approval WHERE id = ?`, id).Scan(
		&r.ID, &r.Tenant, &r.Account, &r.Caller, &r.Action, &r.Chat, &r.Payload, &r.PayloadHash, &r.Grant, &r.Nonce,
		&r.State, &r.Result, &r.Reason, &created, &expires, &decided, &r.CardAccount, &r.CardChat, &r.CardMessage,
		&r.Credential, &r.GrantDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, err
	}
	r.Created, r.Expires = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	if decided != 0 {
		r.Decided = time.Unix(decided, 0).UTC()
	}
	return r, nil
}

// Decide moves a pending request to a state, once: it reports false when the
// request was already decided. The payload is cleared.
func (s *Store) Decide(ctx context.Context, id, state, reason string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE approval SET state = ?, reason = ?, decided = ?, payload = '' WHERE id = ? AND state = ?`,
		state, reason, s.now().Unix(), id, Pending)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Finish records what carrying out an approved request gave.
func (s *Store) Finish(ctx context.Context, id, state, result, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE approval SET state = ?, result = ?, reason = ? WHERE id = ?`, state, result, reason, id)
	return err
}

// Overdue returns pending requests past their expiry.
func (s *Store) Overdue(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM approval WHERE state = ? AND expires <= ?`, Pending, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Waiting finds the pending request of a credential for the same payload,
// made when it was allowed the same.
func (s *Store) Waiting(ctx context.Context, tenant, credential, digest, hash string) (Request, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM approval WHERE tenant = ? AND credential = ? AND grant_digest = ? AND payload_hash = ? AND state = ? AND expires > ?`,
		tenant, credential, digest, hash, Pending, s.now().Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, err
	}
	r, err := s.Get(ctx, id)
	return r, err == nil, err
}

// Unfinished returns approved requests decided before a time that have no
// outcome: the service stopped while carrying them out.
func (s *Store) Unfinished(ctx context.Context, before time.Time) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM approval WHERE state = ? AND result = '' AND reason = '' AND decided > 0 AND decided < ?`,
		Approved, before.Unix())
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	var out []Request
	for _, id := range ids {
		if r, err := s.Get(ctx, id); err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// PendingCards are the requests waiting for an answer whose card was sent.
func (s *Store) PendingCards(ctx context.Context) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM approval WHERE state = ? AND card_msg > 0`, Pending)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	var out []Request
	for _, id := range ids {
		if r, err := s.Get(ctx, id); err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}
