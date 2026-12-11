// Package outbox delivers each result part at most once. It stores the send
// identifier before the first attempt and settles an attempt whose reply was
// lost by asking Telegram again with the same identifier, inside a bounded
// window. It works the same over any engine.
package outbox

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Outcome states.
const (
	// Reserved: stored with its identifier and not settled yet.
	Reserved = "reserved"
	// Sent: Telegram returned the message ID.
	Sent = "sent"
	// AppliedNoReceipt: Telegram refused a retry because the identifier was
	// already used. One message exists; its ID is not known.
	AppliedNoReceipt = "applied_no_receipt"
	// Retryable: Telegram answered and did not apply the send.
	Retryable = "retryable"
	// Uncertain: no answer settles whether the message exists.
	Uncertain = "uncertain"
)

// Outcome is the delivery state of one part.
type Outcome struct {
	State  string
	MsgID  int
	Reason string
	Wait   time.Duration // for Retryable after a flood wait
}

// Sender is the part of an engine the outbox uses.
type Sender interface {
	Send(ctx context.Context, a engine.Account, id int64, text string) (int, error)
}

// Outbox keeps delivery state in the service database and nowhere else.
type Outbox struct {
	db     *sqlite.DB
	now    func() time.Time
	window time.Duration
}

// New builds an outbox. window is how long after a send with no reply the
// same identifier may still be retried. How long Telegram remembers an
// identifier is not documented, so the window must stay short.
func New(db *sqlite.DB, now func() time.Time, window time.Duration) *Outbox {
	return &Outbox{db: db, now: now, window: window}
}

func newID() (int64, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		if id := int64(binary.LittleEndian.Uint64(b[:])); id != 0 {
			return id, nil
		}
	}
}

// Enqueue stores a part inside the caller's transaction, so a result and its
// delivery exist together or not at all. A part already stored is kept.
func (o *Outbox) Enqueue(ctx context.Context, tx *sql.Tx, a engine.Account, key, text string) error {
	id, err := newID()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO outbox (tenant, account, key, random_id, text, state) VALUES (?,?,?,?,?,'reserved')
		ON CONFLICT (tenant, account, key) DO NOTHING`, a.Tenant, a.User, key, id, text)
	return err
}

// State returns what is stored for a part.
func (o *Outbox) State(ctx context.Context, a engine.Account, key string) (Outcome, bool, error) {
	var out Outcome
	err := o.db.QueryRowContext(ctx, `SELECT state, reason, msg_id FROM outbox WHERE tenant = ? AND account = ? AND key = ?`,
		a.Tenant, a.User, key).Scan(&out.State, &out.Reason, &out.MsgID)
	if errors.Is(err, sql.ErrNoRows) {
		return Outcome{}, false, nil
	}
	return out, err == nil, err
}

// Deliver sends the part stored under key, or reports the state it already
// reached. Calling it again is always safe.
func (o *Outbox) Deliver(ctx context.Context, s Sender, a engine.Account, key, text string) (Outcome, error) {
	id, err := newID()
	if err != nil {
		return Outcome{}, err
	}
	// The identifier is on disk before anything is sent.
	if _, err := o.db.ExecContext(ctx, `INSERT INTO outbox (tenant, account, key, random_id, text, state) VALUES (?,?,?,?,?,'reserved')
		ON CONFLICT (tenant, account, key) DO NOTHING`, a.Tenant, a.User, key, id, text); err != nil {
		return Outcome{}, err
	}
	load := func() (Outcome, int64, string, error) {
		var (
			out     Outcome
			doubt   int64
			payload string
		)
		err := o.db.QueryRowContext(ctx, `SELECT random_id, text, state, reason, msg_id, in_doubt_since FROM outbox
			WHERE tenant = ? AND account = ? AND key = ?`, a.Tenant, a.User, key).
			Scan(&id, &payload, &out.State, &out.Reason, &out.MsgID, &doubt)
		return out, doubt, payload, err
	}
	out, doubt, payload, err := load()
	if err != nil {
		return Outcome{}, err
	}
	if out.State != "reserved" {
		return out, nil
	}
	// set stores an outcome only over the states it may replace, so a late
	// answer for one attempt cannot erase what another attempt learned. A
	// receipt may replace "applied, no receipt"; nothing replaces a receipt.
	// It returns the stored outcome when the part is settled, else fallback.
	set := func(state, reason string, msgID int, inDoubt int64, fallback Outcome, from ...string) (Outcome, error) {
		args := []any{state, reason, msgID, inDoubt, a.Tenant, a.User, key}
		marks := make([]string, len(from))
		for i, f := range from {
			marks[i] = "?"
			args = append(args, f)
		}
		if _, err := o.db.ExecContext(ctx, `UPDATE outbox SET state = ?, reason = ?, msg_id = ?, in_doubt_since = ?
			WHERE tenant = ? AND account = ? AND key = ? AND state IN (`+strings.Join(marks, ",")+`)`, args...); err != nil {
			return Outcome{}, err
		}
		stored, _, _, err := load()
		if err != nil || stored.State != "reserved" {
			return stored, err
		}
		return fallback, nil
	}
	now := o.now().Unix()
	if doubt != 0 && now-doubt > int64(o.window/time.Second) {
		return set(Uncertain, "retry_window_passed", 0, doubt, Outcome{}, "reserved")
	}
	// Assume the worst before sending: if the process dies now, the next
	// start finds an attempt in doubt.
	since := doubt
	if since == 0 {
		since = now
	}
	if _, err := o.db.ExecContext(ctx, `UPDATE outbox SET attempts = attempts + 1, in_doubt_since = ?
		WHERE tenant = ? AND account = ? AND key = ? AND state = 'reserved'`, since, a.Tenant, a.User, key); err != nil {
		return Outcome{}, err
	}
	msgID, err := s.Send(ctx, a, id, payload)
	var flood engine.FloodWait
	switch {
	case err == nil:
		return set(Sent, "", msgID, 0, Outcome{}, "reserved", AppliedNoReceipt)
	case errors.Is(err, engine.ErrDuplicateSend):
		return set(AppliedNoReceipt, "identifier_refused_as_used", 0, 0, Outcome{}, "reserved")
	case errors.As(err, &flood), errors.Is(err, engine.ErrRejected), errors.Is(err, engine.ErrDenied),
		errors.Is(err, engine.ErrNotAuthorized):
		// This attempt was not applied. An earlier attempt in doubt stays
		// in doubt.
		reason := "rejected"
		switch {
		case flood.Wait > 0:
			reason = "flood_wait"
		case errors.Is(err, engine.ErrNotAuthorized):
			reason = "account_not_connected"
		}
		return set("reserved", "", 0, doubt, Outcome{State: Retryable, Reason: reason, Wait: flood.Wait}, "reserved")
	}
	stored, _, _, lerr := load()
	if lerr != nil || stored.State != "reserved" {
		return stored, lerr
	}
	return Outcome{State: Uncertain, Reason: "no_reply"}, nil
}
