// Package journal is the journal of what an account was told to do in a
// chat with a bot: every send and every press, written before it happens.
// It makes a repeated request return the first outcome instead of acting
// twice, and it is the record of who did what.
package journal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// States of an action.
const (
	// Reserved: written, and not over. Nothing was asked of Telegram while
	// Attempted is zero.
	Reserved  = "reserved"
	Done      = "done"
	Refused   = "refused"   // Telegram or a check refused it: nothing happened
	Uncertain = "uncertain" // nobody will know any more whether it happened
)

// States of a part.
const (
	Planned   = "planned"    // nothing was asked of Telegram that may have arrived
	Attempted = "attempted"  // asked, and no answer said what came of it
	Sent      = "sent"       // it arrived
	NoReceipt = "no_receipt" // it arrived, and its message id was lost
)

// New describes an action about to be taken.
type New struct {
	Tenant, Account, Caller string
	Key                     string // the caller's idempotency key, or empty
	Kind, Bot               string
	Request                 []byte // canonical request, compared on reuse of a key
	// ID, when set, is the action to go on with, whatever its key.
	ID string
}

// Action is a stored action.
type Action struct {
	ID       string
	Kind     string
	State    string
	RandomID int64 // the identifier a send goes out under, and its parts under those after it
	// Attempted is when Telegram was first asked for something that may have
	// happened, or zero.
	Attempted time.Time
	Result    []byte
}

// Part is one message of an action that sends several, or the whole of any
// other action.
type Part struct {
	Body      []byte // all that is sent, until the action is over
	State     string
	Attempted time.Time // the first time that nobody answered
	MessageID int
}

// Over reports whether a part arrived.
func (p Part) Over() bool { return p.State == Sent || p.State == NoReceipt }

// AnswerKept is how long Telegram is trusted to know an identifier again. After
// that a second request could make a second message, so there is none.
const AnswerKept = 24 * time.Hour

// Store keeps actions in the service database. One process has the database,
// and one Store of it the journal.
type Store struct {
	db  *sqlite.DB
	now func() time.Time

	mu   sync.Mutex
	held map[[4]string]*turn // by tenant, account, caller and key
}

// turn is a key in use. Whoever puts something in free holds it.
type turn struct {
	free    chan struct{}
	callers int
}

// NewStore returns the journal.
func NewStore(db *sqlite.DB, now func() time.Time) *Store {
	return &Store{db: db, now: now, held: map[[4]string]*turn{}}
}

// lock takes a key for one caller. Another waits, until its context ends.
func (s *Store) lock(ctx context.Context, n New) (release func(), err error) {
	if n.Key == "" {
		return func() {}, nil
	}
	key := [4]string{n.Tenant, n.Account, n.Caller, n.Key}
	s.mu.Lock()
	t := s.held[key]
	if t == nil {
		t = &turn{free: make(chan struct{}, 1)}
		s.held[key] = t
	}
	t.callers++
	s.mu.Unlock()
	leave := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if t.callers--; t.callers == 0 {
			delete(s.held, key)
		}
	}
	select {
	case t.free <- struct{}{}:
		return func() { <-t.free; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// Settle ends the actions that had no answer for too long to be sent again, and
// forgets their texts. Run it now and then.
func (s *Store) Settle(ctx context.Context) error {
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// A request without an answer is not sent again after AnswerKept, so
		// what it would have sent is not needed any more. What stopped between
		// two messages can still go on.
		if _, err := tx.ExecContext(ctx, `UPDATE bot_action SET state = ?1, finished_at = ?2 WHERE state = ?3 AND attempted_at <> 0
			AND (EXISTS (SELECT 1 FROM action_part p WHERE p.action_id = id AND p.state = ?4 AND p.attempted_at < ?5)
				OR attempted_at < ?5 AND NOT EXISTS (SELECT 1 FROM action_part p WHERE p.action_id = id))`,
			Uncertain, now.Unix(), Reserved, Attempted, now.Add(-AnswerKept).Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE action_part SET body = '' WHERE body <> '' AND action_id IN (SELECT id FROM bot_action WHERE state = ?)`, Uncertain)
		return err
	})
}

func (s *Store) inTx(ctx context.Context, do func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Known reports whether a caller used a key before for something that was
// not refused.
func (s *Store) Known(ctx context.Context, tenant, account, caller, key string) (known bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) > 0 FROM bot_action
		WHERE tenant = ? AND account = ? AND caller = ? AND idem_key <> '' AND idem_key = ? AND state <> ?`, tenant, account, caller, key, Refused).Scan(&known)
	return known, err
}

// Over reports whether the key of a request has its outcome: the action is done,
// or nobody will know any more. request gives the canonical request, and is
// asked only if the key was used. A key that names a different request answers
// jobs.ErrKeyReused.
func (s *Store) Over(ctx context.Context, n New, request func() ([]byte, error)) (bool, error) {
	a, bot, stored, _, err := find(ctx, s.db, `tenant = ? AND account = ? AND caller = ? AND idem_key <> '' AND idem_key = ?`, n.Tenant, n.Account, n.Caller, n.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if n.Request, err = request(); err != nil {
		return false, err
	}
	if !n.names(a, bot, stored) {
		return false, jobs.ErrKeyReused
	}
	return a.State == Done || a.State == Uncertain, nil
}

// hash is the digest of a request as it is stored.
func (n New) hash() string {
	sum := sha256.Sum256(append([]byte(n.Kind+"\x00"+n.Bot+"\x00"), n.Request...))
	return "v2:" + hex.EncodeToString(sum[:])
}

// names reports whether a stored action is of this request. Of one from before
// database version 8 it can tell only the kind and the target.
func (n New) names(a Action, bot, stored string) bool {
	if strings.HasPrefix(stored, oldForm) {
		return a.Kind == n.Kind && bot == n.Bot
	}
	return stored == n.hash()
}

// querier is a database or a transaction.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// find reads an action, and its parts if it has any.
func find(ctx context.Context, q querier, where string, args ...any) (a Action, bot, hash string, parts []Part, err error) {
	var result string
	var attempted int64
	err = q.QueryRowContext(ctx, `SELECT id, kind, state, random_id, attempted_at, result, bot, request_hash FROM bot_action WHERE `+where, args...).
		Scan(&a.ID, &a.Kind, &a.State, &a.RandomID, &attempted, &result, &bot, &hash)
	if err != nil {
		return Action{}, "", "", nil, err
	}
	a.Attempted, a.Result = at(attempted), []byte(result)
	rows, err := q.QueryContext(ctx, `SELECT body, state, attempted_at, msg_id FROM action_part WHERE action_id = ? ORDER BY idx`, a.ID)
	if err != nil {
		return Action{}, "", "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Part
		var body string
		var attempted int64
		if err := rows.Scan(&body, &p.State, &attempted, &p.MessageID); err != nil {
			return Action{}, "", "", nil, err
		}
		p.Body, p.Attempted = []byte(body), at(attempted)
		parts = append(parts, p)
	}
	return a, bot, hash, parts, rows.Err()
}

// at is a time as it is stored: seconds, and 0 for none.
func at(unix int64) time.Time {
	if unix == 0 {
		return time.Time{}
	}
	return time.Unix(unix, 0).UTC()
}

// Look returns an action with its parts, as they are on record. Its error is
// sql.ErrNoRows if there is none.
func (s *Store) Look(ctx context.Context, id string) (Action, []Part, error) {
	a, _, _, parts, err := find(ctx, s.db, `id = ?`, id)
	if err == nil && len(parts) == 0 {
		parts = []Part{whole(a)}
	}
	return a, parts, err
}

// whole is the only part of an action that has none on record.
func whole(a Action) Part {
	p := Part{State: Planned, Attempted: a.Attempted}
	switch {
	case a.State == Done:
		p.State = NoReceipt
	case !a.Attempted.IsZero():
		p.State = Attempted
	}
	return p
}

// Held is an action that one caller is at. Nobody else gets its key until
// Release.
type Held struct {
	Action
	// Again is true when the key was used before for the same request, and not
	// refused.
	Again bool

	s       *Store
	release func()
	parts   []Part
	stored  bool         // the parts are on record
	first   map[int]bool // the parts whose first attempt is this caller's, and the last it made
}

// oldForm marks the digest of a request from before database version 8, which
// left out some of its fields.
const oldForm = "v1:"

// Begin records an action, or returns the one already recorded under the same
// key of the same caller and account. It locks the key before it reads or
// changes anything: a second caller waits, within its context, and then sees
// the outcome. A key is its caller's own: another caller cannot hold or guess
// it. An identical retry after a refusal starts a fresh attempt. A key that
// names a different request answers jobs.ErrKeyReused. Without a key every
// call is a new action.
func (s *Store) Begin(ctx context.Context, n New) (_ *Held, err error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(raw[:16])
	random := int64(binary.BigEndian.Uint64(raw[16:]) >> 1)
	hash := n.hash()
	release, err := s.lock(ctx, n)
	if err != nil {
		return nil, err
	}
	h := &Held{s: s, release: sync.OnceFunc(release), first: map[int]bool{}}
	defer func() {
		if err != nil {
			h.Release()
		}
	}()
	return h, s.inTx(ctx, func(tx *sql.Tx) error {
		where, args := `id = ?`, []any{n.ID}
		if n.ID == "" {
			where, args = `tenant = ? AND account = ? AND caller = ? AND idem_key <> '' AND idem_key = ?`, []any{n.Tenant, n.Account, n.Caller, n.Key}
		}
		a, bot, stored, parts, err := find(ctx, tx, where, args...)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			h.Action = Action{ID: id, Kind: n.Kind, State: Reserved, RandomID: random}
			_, err := tx.ExecContext(ctx, `INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot,
				request_hash, random_id, state, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
				id, n.Tenant, n.Account, n.Caller, n.Key, n.Kind, n.Bot, hash, random, Reserved, s.now().Unix())
			return err
		case err != nil:
			return err
		case !n.names(a, bot, stored):
			return jobs.ErrKeyReused
		}
		if a.State != Refused {
			h.Action, h.Again, h.parts, h.stored = a, true, parts, len(parts) > 0
			return nil
		}
		h.Action = Action{ID: a.ID, Kind: a.Kind, State: Reserved, RandomID: random}
		if _, err := tx.ExecContext(ctx, `UPDATE bot_action SET state = ?, result = '', request_hash = ?, random_id = ?, created_at = ?, finished_at = 0, attempted_at = 0
			WHERE id = ?`, Reserved, hash, random, s.now().Unix(), a.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM action_part WHERE action_id = ?`, a.ID)
		return err
	})
}

// Plan puts the parts of an action on record, whole, or returns those that are
// there already: a retry sends what the first try would have. Without parts
// the action is a single one, which needs no record of its own.
func (h *Held) Plan(ctx context.Context, parts []Part) ([]Part, error) {
	if len(h.parts) == 0 {
		if len(parts) == 0 || !h.Attempted.IsZero() {
			h.parts = []Part{whole(h.Action)}
			return h.Parts(), nil
		}
		if err := h.s.inTx(ctx, func(tx *sql.Tx) error {
			for i, p := range parts {
				if _, err := tx.ExecContext(ctx, `INSERT INTO action_part (action_id, idx, body, state) VALUES (?, ?, ?, ?)`, h.ID, i, string(p.Body), Planned); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
		for _, p := range parts {
			h.parts = append(h.parts, Part{Body: p.Body, State: Planned})
		}
		h.stored = true
	}
	return h.Parts(), nil
}

// Parts are the parts as they stand.
func (h *Held) Parts() []Part { return slices.Clone(h.parts) }

// Attempt records that a part is about to be asked of Telegram. Call it
// directly before each request; idx is 0 for an action that is a single one.
// After an error nothing may be asked.
func (h *Held) Attempt(ctx context.Context, idx int) error {
	if h.State != Reserved {
		return fmt.Errorf("actions: %s is over", h.ID)
	}
	if len(h.parts) == 0 {
		h.parts = []Part{whole(h.Action)}
	}
	p := &h.parts[idx]
	if p.State == Attempted {
		h.first[idx] = false // an earlier request may have arrived
		return nil
	}
	now := h.s.now().UTC().Truncate(time.Second)
	if err := h.s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE bot_action SET attempted_at = CASE WHEN attempted_at = 0 THEN ? ELSE attempted_at END WHERE id = ? AND state = ?`,
			now.Unix(), h.ID, Reserved)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, fmt.Errorf("actions: %s is not open", h.ID))
		}
		return h.keep(ctx, tx, idx, Part{State: Attempted, Attempted: now})
	}); err != nil {
		return err
	}
	if h.Attempted.IsZero() {
		h.Attempted = now
	}
	p.State, p.Attempted, h.first[idx] = Attempted, now, true
	return nil
}

// keep writes where a part stands, if the parts are on record.
func (h *Held) keep(ctx context.Context, tx *sql.Tx, idx int, p Part) error {
	if !h.stored {
		return nil
	}
	var attempted int64
	if !p.Attempted.IsZero() {
		attempted = p.Attempted.Unix()
	}
	_, err := tx.ExecContext(ctx, `UPDATE action_part SET state = ?, attempted_at = ?, msg_id = ? WHERE action_id = ? AND idx = ?`,
		p.State, attempted, p.MessageID, h.ID, idx)
	return err
}

// PartDone records that a part arrived, as msgID, or 0 when its receipt was
// lost. The part counts as arrived for this caller also when that cannot be
// written down; the next one asks Telegram again, under the same identifier.
func (h *Held) PartDone(ctx context.Context, idx, msgID int) error {
	p := &h.parts[idx]
	p.State, p.MessageID = Sent, msgID
	if msgID == 0 {
		p.State = NoReceipt
	}
	if !h.stored {
		return nil // the action's own end says it
	}
	return h.s.inTx(ctx, func(tx *sql.Tx) error { return h.keep(ctx, tx, idx, *p) })
}

// Unanswered says that nobody knows what came of the last request for a part:
// a refusal of the next one is not the whole story then.
func (h *Held) Unanswered(idx int) { h.first[idx] = false }

// Refuse records that the last request for a part did nothing, or that none
// was made. If nothing else was ever asked for the action, nothing happened:
// it is over as Refused, and an identical request starts anew.
func (h *Held) Refuse(ctx context.Context, idx int) (over bool, err error) {
	if len(h.parts) == 0 {
		h.parts = []Part{whole(h.Action)}
	}
	p := &h.parts[idx]
	taken := p.State == Attempted && h.first[idx]
	if taken {
		p.State, p.Attempted = Planned, time.Time{}
	}
	if !slices.ContainsFunc(h.parts, func(p Part) bool { return p.State != Planned }) {
		return true, h.Finish(ctx, Refused, nil)
	}
	if !taken {
		return false, nil
	}
	return false, h.s.inTx(ctx, func(tx *sql.Tx) error { return h.keep(ctx, tx, idx, *p) })
}

// Finish records how an action ended, and forgets the text of its parts. The
// first outcome stands: one that arrives after it changes nothing.
func (h *Held) Finish(ctx context.Context, state string, result []byte) error {
	if h.State != Reserved {
		return nil
	}
	h.State, h.Result = state, result
	return h.s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE bot_action SET state = ?, result = ?, finished_at = ? WHERE id = ? AND state = ?`,
			state, string(result), h.s.now().Unix(), h.ID, Reserved)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE action_part SET body = '' WHERE action_id = ?`, h.ID)
		return err
	})
}

// Release gives the key to the next caller. Calling it again does nothing.
func (h *Held) Release() { h.release() }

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

// openEnded are the actions of which nobody knows whether they arrived, or that
// were sent in part. What was asked of Telegram just now may still get its answer.
const openEnded = ` (state = 'uncertain' OR state = 'reserved' AND attempted_at <> 0 AND attempted_at < ?1)`

// openAge is how long ago the last attempt of an open action has to be.
const openAge = 10 * time.Minute

// Open is an action that is kept for ever, because its end is not known.
type Open struct {
	ID, Tenant, Account, Caller, Kind, Target, Key, State string
	Created                                               time.Time
	Parts, Arrived                                        int
}

// Opens lists them, the newest first.
func (s *Store) Opens(ctx context.Context) ([]Open, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, tenant, account, caller, kind, bot, idem_key, state, created_at,
		(SELECT count(*) FROM action_part p WHERE p.action_id = id), (SELECT count(*) FROM action_part p WHERE p.action_id = id AND p.state IN (?2, ?3))
		FROM bot_action WHERE`+openEnded+` ORDER BY created_at DESC, id`, s.now().Add(-openAge).Unix(), Sent, NoReceipt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Open
	for rows.Next() {
		var o Open
		var at int64
		if err := rows.Scan(&o.ID, &o.Tenant, &o.Account, &o.Caller, &o.Kind, &o.Target, &o.Key, &o.State, &at, &o.Parts, &o.Arrived); err != nil {
			return nil, err
		}
		o.Created = time.Unix(at, 0).UTC()
		out = append(out, o)
	}
	return out, rows.Err()
}

// Forget removes one of them. It reports whether there was one: none whose
// outcome is known, that is under way, or that an approval still goes on with.
func (s *Store) Forget(ctx context.Context, id string) (gone bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM bot_action WHERE id = ?2 AND`+openEnded+`
			AND NOT EXISTS (SELECT 1 FROM approval WHERE action_id = ?2 AND state IN ('approved', 'carrying_out'))`, s.now().Add(-openAge).Unix(), id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		gone = true
		_, err = tx.ExecContext(ctx, `DELETE FROM action_part WHERE action_id = ?`, id)
		return err
	})
	return gone, err
}
