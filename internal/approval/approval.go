// Package approval keeps writes that wait for the owner's approval. A
// request is stored with the hash of its exact payload and a secret nonce
// that only the approval card carries. Its payload is kept until it is
// denied, expires or has been carried out; then only the outcome stays.
package approval

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/notify"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// States of a request.
const (
	Pending  = "pending"
	Approved = "approved" // and nothing was done yet
	// CarryingOut: Telegram is asked, or was when the service stopped.
	CarryingOut = "carrying_out"
	Done        = "done"
	PartlySent  = "partly_sent" // some messages of several arrived
	PartlyDone  = "partly_done" // some steps of an operation were made
	Uncertain   = "uncertain"   // nobody knows whether it was done
	Failed      = "failed"      // nothing was done
	Denied      = "denied"
	Expired     = "expired"
)

// Reasons of requests that ended without an answer.
const (
	// AccessEnded: the access that asked is no longer what it was.
	AccessEnded = "access_ended"
	// Changed: what would have been done was not what was approved.
	Changed = "changed"
	// AskedAgain: an equal, newer request took its place in an upgrade. Its
	// card does not say so yet.
	AskedAgain = "asked_again"
)

// Request is a write waiting for, or decided by, the owner.
type Request struct {
	ID          string    `json:"approval_id"`
	Tenant      string    `json:"-"`
	Account     string    `json:"account"`
	Caller      string    `json:"caller"`
	Action      string    `json:"action"` // send, edit, delete, react
	Chat        string    `json:"chat"`
	Payload     string    `json:"-"` // the request, until it is over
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
	// ActionID is the action of the journal that carries it out, if one does.
	ActionID string `json:"-"`
}

// Open reports whether something is still to come of the request.
func (r Request) Open() bool {
	return r.State == Pending || r.State == Approved || r.State == CarryingOut
}

// Store keeps requests in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
	// Hub wakes the calls that wait for a request to end; see Key.
	Hub *notify.Hub
}

// Key is what a wait on a request listens to.
func Key(id string) string { return "approval/" + id }

// New returns a store.
func New(db *sqlite.DB, now func() time.Time) *Store {
	return &Store{db: db, now: now, Hub: &notify.Hub{}}
}

func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

const columns = `id, tenant, account, caller, action, chat, payload, payload_hash, grant_json, nonce,
	state, result, reason, created, expires, decided, card_account, card_chat, card_msg, credential, grant_digest, action_id`

func scan(row interface{ Scan(dest ...any) error }) (Request, error) {
	var r Request
	var created, expires, decided int64
	if err := row.Scan(&r.ID, &r.Tenant, &r.Account, &r.Caller, &r.Action, &r.Chat, &r.Payload, &r.PayloadHash, &r.Grant, &r.Nonce,
		&r.State, &r.Result, &r.Reason, &created, &expires, &decided, &r.CardAccount, &r.CardChat, &r.CardMessage,
		&r.Credential, &r.GrantDigest, &r.ActionID); err != nil {
		return Request{}, err
	}
	r.Created, r.Expires = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	if decided != 0 {
		r.Decided = time.Unix(decided, 0).UTC()
	}
	return r, nil
}

// list are the requests that fit a condition.
func (s *Store) list(ctx context.Context, where string, args ...any) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM approval WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Request
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Ask makes a request wait, or returns the one that waits already for the same
// write of the same credential; made says which. One that cannot be approved
// any more, because its time is over or because the credential was allowed
// something else then, ends in the same step and is returned as ended.
func (s *Store) Ask(ctx context.Context, r Request) (got Request, made bool, ended *Request, err error) {
	id := make([]byte, 5)
	if _, err := rand.Read(id); err != nil {
		return Request{}, false, nil, err
	}
	r.ID, r.Nonce = hex.EncodeToString(id), random(12)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, false, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().Unix()
	insert := func() (Request, error) {
		// An update that changes nothing makes the statement return the row
		// that is in the way.
		return scan(tx.QueryRowContext(ctx, `INSERT INTO approval (id, tenant, account, caller, action, chat, payload, payload_hash,
			grant_json, nonce, state, created, expires, credential, grant_digest) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?)
			ON CONFLICT (tenant, credential, payload_hash) WHERE state = 'pending' DO UPDATE SET state = state RETURNING `+columns,
			r.ID, r.Tenant, r.Account, r.Caller, r.Action, r.Chat, r.Payload, r.PayloadHash, r.Grant, r.Nonce,
			now, r.Expires.Unix(), r.Credential, r.GrantDigest))
	}
	if got, err = insert(); err != nil {
		return Request{}, false, nil, err
	}
	over := got.Expires.Unix() <= now
	if got.ID != r.ID && (over || got.GrantDigest != r.GrantDigest) {
		old := got
		old.State, old.Reason, old.Payload = Failed, AccessEnded, ""
		if over {
			old.State, old.Reason = Expired, tooLate
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approval SET state = ?, reason = ?, decided = ?, payload = '' WHERE id = ?`, old.State, old.Reason, now, old.ID); err != nil {
			return Request{}, false, nil, err
		}
		if got, err = insert(); err != nil {
			return Request{}, false, nil, err
		}
		ended = &old
	}
	if err := tx.Commit(); err != nil {
		return Request{}, false, nil, err
	}
	return got, got.ID == r.ID, ended, nil
}

// Card records where the approval card was posted, and returns the request as
// it is then: it can be decided already.
func (s *Store) Card(ctx context.Context, id, account, chat string, msg int) (Request, error) {
	return scan(s.db.WriteRowContext(ctx, `UPDATE approval SET card_account = ?, card_chat = ?, card_msg = ? WHERE id = ? RETURNING `+columns, account, chat, msg, id))
}

// ErrNotFound means there is no such request.
var ErrNotFound = errors.New("approval: no such request")

// Get returns a request.
func (s *Store) Get(ctx context.Context, id string) (Request, error) {
	r, err := scan(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM approval WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	return r, err
}

// A request that waits is decided by Approve, Deny or Expire and by nothing
// else. Each is one statement that looks at the state and the time itself, so
// of several at once one changes it. They report whether this call did: only
// its caller acts on the decision.

// Approve approves a request whose time is not over and returns it, with the
// payload that is to be carried out.
func (s *Store) Approve(ctx context.Context, id string) (Request, bool, error) {
	return s.ApproveAt(ctx, id, s.now())
}

// ApproveAt is Approve for an answer that was given at a time and is read now.
func (s *Store) ApproveAt(ctx context.Context, id string, at time.Time) (Request, bool, error) {
	r, err := scan(s.db.WriteRowContext(ctx, `UPDATE approval SET state = 'approved', decided = ?
		WHERE id = ? AND state = 'pending' AND expires > ? RETURNING `+columns, s.now().Unix(), id, at.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	if err == nil {
		s.Hub.Notify(Key(id))
	}
	return r, err == nil, err
}

// Deny drops a request whose time is not over.
func (s *Store) Deny(ctx context.Context, id string) (bool, error) { return s.DenyAt(ctx, id, s.now()) }

// DenyAt is Deny for an answer that was given at a time and is read now.
func (s *Store) DenyAt(ctx context.Context, id string, at time.Time) (bool, error) {
	return s.change(ctx, id, `UPDATE approval SET state = 'denied', reason = 'the owner denied it', decided = ?, payload = ''
		WHERE id = ? AND state = 'pending' AND expires > ?`, s.now().Unix(), id, at.Unix())
}

const tooLate = "no decision in time"

// Expire drops a request whose time is over.
func (s *Store) Expire(ctx context.Context, id string) (bool, error) {
	now := s.now().Unix()
	return s.change(ctx, id, `UPDATE approval SET state = 'expired', reason = ?, decided = ?, payload = ''
		WHERE id = ? AND state = 'pending' AND expires <= ?`, tooLate, now, id, now)
}

// Drop ends a request that was never put before the owner.
func (s *Store) Drop(ctx context.Context, id string) (bool, error) { return s.End(ctx, id, noCard) }

// End ends a request that waits, for a reason that is not an answer.
func (s *Store) End(ctx context.Context, id, reason string) (bool, error) {
	return s.change(ctx, id, `UPDATE approval SET state = 'failed', reason = ?, decided = ?, payload = ''
		WHERE id = ? AND state = 'pending'`, reason, s.now().Unix(), id)
}

// CountWaiting is how many requests of a credential wait for an answer.
func (s *Store) CountWaiting(ctx context.Context, credential string) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM approval WHERE state = 'pending' AND credential = ? AND expires > ?`, credential, s.now().Unix()).Scan(&n)
	return n, err
}

// Waiting returns the requests that wait for an answer.
func (s *Store) Waiting(ctx context.Context) ([]Request, error) {
	return s.list(ctx, `state = 'pending'`)
}

// noCard is the reason of a request that was never put before the owner.
const noCard = "the approval card could not be sent"

// DropCardless ends the requests made before a time that have no card on
// record: the service stopped before it posted them.
func (s *Store) DropCardless(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE approval SET state = 'failed', reason = ?, decided = ?, payload = ''
		WHERE state = 'pending' AND card_msg = 0 AND created <= ?`, noCard, s.now().Unix(), before.Unix())
	return err
}

// CarryOut records that an approved request begins now, and the action of the
// journal that does it, or "" for a write without one. It reports whether the
// request was there to begin: only then may anything be done.
func (s *Store) CarryOut(ctx context.Context, id, action string) (bool, error) {
	return s.change(ctx, id, `UPDATE approval SET state = 'carrying_out', action_id = ? WHERE id = ? AND state IN ('approved', 'carrying_out')`, action, id)
}

// Finish records how an approved request ended. The first end stands.
func (s *Store) Finish(ctx context.Context, id, state, result, reason string) (bool, error) {
	return s.change(ctx, id, `UPDATE approval SET state = ?, result = ?, reason = ?, payload = ''
		WHERE id = ? AND state IN ('approved', 'carrying_out')`, state, result, reason, id)
}

func (s *Store) change(ctx context.Context, id, query string, args ...any) (bool, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 1 {
		s.Hub.Notify(Key(id))
	}
	return n == 1, err
}

// Overdue returns the requests that wait although their time is over.
func (s *Store) Overdue(ctx context.Context) ([]Request, error) {
	return s.list(ctx, `state = 'pending' AND expires <= ?`, s.now().Unix())
}

// Unfinished returns the requests that were approved and have not ended.
func (s *Store) Unfinished(ctx context.Context) ([]Request, error) {
	return s.list(ctx, `state IN ('approved', 'carrying_out')`)
}

// PendingCards are the requests waiting for an answer whose card was sent.
func (s *Store) PendingCards(ctx context.Context) ([]Request, error) {
	return s.list(ctx, `state = 'pending' AND card_msg > 0`)
}

// Cards in a person's own chat are answered by a reply, in the same chat that
// agents may write to. The records below tell the two apart. They go by the
// Telegram user: several accounts can be one person.

// KeepSent records messages that the service sent to a person's own chat.
func (s *Store) KeepSent(ctx context.Context, user int64, ids ...int) error {
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO saved_sent (user_id, msg_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, user, id); err != nil {
			return err
		}
	}
	return nil
}

// SentByUs reports whether the service sent a message of a person's own chat:
// for an agent's call, or as a part of a research result.
func (s *Store) SentByUs(ctx context.Context, user int64, id int) (sent bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM saved_sent WHERE user_id = ? AND msg_id = ?) OR EXISTS (
		SELECT 1 FROM outbox o JOIN account_identity i ON i.tenant = o.tenant AND i.account = o.account WHERE i.tg_id = ? AND o.msg_id = ?)`,
		user, id, user, id).Scan(&sent)
	return sent, err
}

// AnswersRead is the last message of a person's own chat that was looked at
// for answers, or 0.
func (s *Store) AnswersRead(ctx context.Context, user int64) (upTo int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT msg_id FROM saved_read WHERE user_id = ?`, user).Scan(&upTo)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return upTo, err
}

// SetAnswersRead moves that position on, never back. Call it once the answers
// up to there were acted on.
func (s *Store) SetAnswersRead(ctx context.Context, user int64, upTo int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO saved_read (user_id, msg_id) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET msg_id = MAX(msg_id, excluded.msg_id)`, user, upTo)
	return err
}
