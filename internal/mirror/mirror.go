// Package mirror retains message content the service has read, so evidence
// survives a restart and can be searched locally. Every operation is
// idempotent because gotd redelivers updates after the last checkpoint.
package mirror

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Mirror stores messages per account.
type Mirror struct{ db *sqlite.DB }

// New wraps an open database whose schema is already applied.
func New(db *sqlite.DB) *Mirror { return &Mirror{db: db} }

// Record is a stored message with its version and tombstone.
type Record struct {
	engine.Message
	Version int
	Deleted bool
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// Upsert stores a new message or an edit. A version is added only when the
// content changes and the incoming edit time is not older than the stored
// one, so a replayed original cannot revert an edit. A tombstone stays.
func (m *Mirror) Upsert(ctx context.Context, a engine.Account, msg engine.Message) error {
	_, err := m.upsert(ctx, a, msg)
	return err
}

func (m *Mirror) upsert(ctx context.Context, a engine.Account, msg engine.Message) (changed bool, err error) {
	fwdPeer, fwdID := "", 0
	if msg.Forward != nil {
		fwdPeer, fwdID = msg.Forward.Peer, msg.Forward.ID
	}
	sum := sha256.Sum256([]byte(msg.Text))
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Each (edit time, content) pair is applied once. Telegram's edit time
	// has one-second resolution, so the time alone cannot tell a replay of
	// an earlier edit from a newer one.
	res, err := tx.ExecContext(ctx, `INSERT INTO mirror_seen (tenant, account, peer, msg_id, edited, hash) VALUES (?,?,?,?,?,?)
		ON CONFLICT DO NOTHING`, a.Tenant, a.User, msg.Ref.Peer, msg.Ref.ID, unix(msg.Edited), hex.EncodeToString(sum[:]))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	res, err = tx.ExecContext(ctx, `
		INSERT INTO mirror_message (tenant, account, peer, msg_id, version, date, edited, text, norm, author, link, public, fwd_peer, fwd_id, reply_to)
		VALUES (?,?,?,?,1,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (tenant, account, peer, msg_id) DO UPDATE SET
			version = version + 1, edited = excluded.edited, text = excluded.text, norm = excluded.norm,
			author = excluded.author, link = excluded.link, public = excluded.public
		WHERE deleted = 0 AND excluded.edited >= edited AND excluded.text <> text`,
		a.Tenant, a.User, msg.Ref.Peer, msg.Ref.ID, unix(msg.Date), unix(msg.Edited), msg.Text,
		fixture.Normalize(msg.Text), msg.Author, msg.Link, msg.Public, fwdPeer, fwdID, msg.ReplyTo)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}

// Delete leaves a tombstone and drops the text, so a deleted post can no
// longer support a claim or leak through a cached read.
func (m *Mirror) Delete(ctx context.Context, a engine.Account, ref engine.MsgRef) error {
	_, err := m.delete(ctx, a, ref)
	return err
}

func (m *Mirror) delete(ctx context.Context, a engine.Account, ref engine.MsgRef) (changed bool, err error) {
	res, err := m.db.ExecContext(ctx, `
		INSERT INTO mirror_message (tenant, account, peer, msg_id, version, deleted, date, text, norm, author, link, public)
		VALUES (?,?,?,?,1,1,0,'','','','',0)
		ON CONFLICT (tenant, account, peer, msg_id) DO UPDATE SET
			deleted = 1, version = version + 1, text = '', norm = '', author = '', link = ''
		WHERE deleted = 0`, a.Tenant, a.User, ref.Peer, ref.ID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const cols = `peer, msg_id, version, deleted, date, edited, text, author, link, public, fwd_peer, fwd_id, reply_to`

func scan(row interface{ Scan(...any) error }) (Record, error) {
	var (
		r            Record
		date, edited int64
		fwdPeer      string
		fwdID        int
	)
	err := row.Scan(&r.Ref.Peer, &r.Ref.ID, &r.Version, &r.Deleted, &date, &edited, &r.Text, &r.Author, &r.Link, &r.Public, &fwdPeer, &fwdID, &r.ReplyTo)
	if err != nil {
		return r, err
	}
	r.Date = time.Unix(date, 0).UTC()
	if edited != 0 {
		r.Edited = time.Unix(edited, 0).UTC()
	}
	if fwdPeer != "" {
		r.Forward = &engine.MsgRef{Peer: fwdPeer, ID: fwdID}
	}
	return r, nil
}

// Get returns one record, including a tombstone.
func (m *Mirror) Get(ctx context.Context, a engine.Account, ref engine.MsgRef) (Record, bool, error) {
	r, err := scan(m.db.QueryRowContext(ctx, `SELECT `+cols+` FROM mirror_message
		WHERE tenant = ? AND account = ? AND peer = ? AND msg_id = ?`, a.Tenant, a.User, ref.Peer, ref.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, false, nil
	}
	return r, err == nil, err
}

// Search matches the normalized term against live messages of one peer,
// newest first. Tombstones never match. unverified is non-empty while the
// peer has an open gap: the hits may then include posts that were edited or
// deleted on Telegram, and must be rechecked before they support a claim.
func (m *Mirror) Search(ctx context.Context, a engine.Account, peer, term string) (hits []engine.Message, unverified string, err error) {
	unverified, _, err = m.Gap(ctx, a, peer)
	if err != nil {
		return nil, "", err
	}
	rows, err := m.db.QueryContext(ctx, `SELECT `+cols+` FROM mirror_message
		WHERE tenant = ? AND account = ? AND peer = ? AND deleted = 0 AND instr(norm, ?) > 0
		ORDER BY msg_id DESC`, a.Tenant, a.User, peer, fixture.Normalize(term))
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, "", err
		}
		hits = append(hits, r.Message)
	}
	return hits, unverified, rows.Err()
}

// MarkGap records that the mirror of a peer may be behind Telegram. The first
// reason is kept until the gap is closed, together with the highest message
// ID held at that moment: below it the mirror was complete, above it nothing
// is known, whatever is stored later.
func (m *Mirror) MarkGap(ctx context.Context, a engine.Account, peer, reason string) error {
	_, err := m.db.ExecContext(ctx, `INSERT INTO mirror_gap (tenant, account, peer, reason, upto)
		VALUES (?1, ?2, ?3, ?4, (SELECT COALESCE(MAX(msg_id), 0) FROM mirror_message WHERE tenant = ?1 AND account = ?2 AND peer = ?3))
		ON CONFLICT (tenant, account, peer) DO UPDATE SET gen = gen + 1`, a.Tenant, a.User, peer, reason)
	return err
}

// Gap returns the reason of an open gap.
func (m *Mirror) Gap(ctx context.Context, a engine.Account, peer string) (reason string, open bool, err error) {
	reason, _, _, open, err = m.gap(ctx, a, peer)
	return reason, open, err
}

func (m *Mirror) gap(ctx context.Context, a engine.Account, peer string) (reason string, upto, gen int, open bool, err error) {
	err = m.db.QueryRowContext(ctx, `SELECT reason, upto, gen FROM mirror_gap WHERE tenant = ? AND account = ? AND peer = ?`,
		a.Tenant, a.User, peer).Scan(&reason, &upto, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, 0, false, nil
	}
	return reason, upto, gen, err == nil, err
}

// held returns the live message IDs of a peer and the highest ID ever
// stored for it, tombstones included.
func (m *Mirror) held(ctx context.Context, a engine.Account, peer string) (live []engine.MsgRef, newest int, err error) {
	rows, err := m.db.QueryContext(ctx, `SELECT msg_id, deleted FROM mirror_message
		WHERE tenant = ? AND account = ? AND peer = ? ORDER BY msg_id DESC`, a.Tenant, a.User, peer)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var deleted bool
		if err := rows.Scan(&id, &deleted); err != nil {
			return nil, 0, err
		}
		newest = max(newest, id)
		if !deleted {
			live = append(live, engine.MsgRef{Peer: peer, ID: id})
		}
	}
	return live, newest, rows.Err()
}

// Source is the server read a reconcile needs. Every engine provides it.
type Source interface {
	History(ctx context.Context, a engine.Account, peer string, c engine.Cursor) (engine.Page, error)
	Fetch(ctx context.Context, a engine.Account, refs []engine.MsgRef) (found []engine.Message, gone []engine.MsgRef, err error)
}

// Bounds limits a reconcile.
type Bounds struct {
	Since    time.Time // records older than this are outside the retained window
	MaxPages int       // history reads allowed for the backfill
}

// Reconciled reports what a reconcile changed.
type Reconciled struct {
	Added, Edited, Deleted int
	Complete               bool
	Reason                 string // why it is not complete
}

// Reconcile brings the mirror of one peer back in line with Telegram after
// updates may have been lost. It pages history down to the newest record it
// already holds to add what is missing, then re-reads every record it held
// to pick up edits and deletions, which a history backfill alone never
// finds. The gap is closed only when both steps finished.
func (m *Mirror) Reconcile(ctx context.Context, src Source, a engine.Account, peer string, b Bounds) (Reconciled, error) {
	rep := Reconciled{Complete: true}
	live, newest, err := m.held(ctx, a, peer)
	if err != nil {
		return rep, err
	}
	// Page down to where the mirror was last known complete. With an open
	// gap that is the mark taken when the gap was reported, not the newest
	// record, which may have arrived during the gap.
	_, upto, gen, open, err := m.gap(ctx, a, peer)
	if err != nil {
		return rep, err
	}
	if open {
		newest = upto
	}
	apply := func(msg engine.Message) error {
		_, existed, err := m.Get(ctx, a, msg.Ref)
		if err != nil {
			return err
		}
		changed, err := m.upsert(ctx, a, msg)
		switch {
		case err != nil:
			return err
		case changed && existed:
			rep.Edited++
		case changed:
			rep.Added++
		}
		return nil
	}
	var cur engine.Cursor
	for pages := 0; ; pages++ {
		if pages >= b.MaxPages {
			rep.Complete, rep.Reason = false, "page_cap"
			break
		}
		page, err := src.History(ctx, a, peer, cur)
		if err != nil {
			return rep, err
		}
		reached := page.End
		for _, msg := range page.Messages {
			if msg.Date.Before(b.Since) {
				reached = true
				continue
			}
			if msg.Ref.ID <= newest {
				reached = true
			}
			if err := apply(msg); err != nil {
				return rep, err
			}
		}
		if reached {
			break
		}
		if page.Next == cur {
			rep.Complete, rep.Reason = false, "stalled_cursor"
			break
		}
		cur = page.Next
	}
	for len(live) > 0 {
		n := min(len(live), 100)
		found, gone, err := src.Fetch(ctx, a, live[:n])
		if err != nil {
			return rep, err
		}
		live = live[n:]
		for _, msg := range found {
			if err := apply(msg); err != nil {
				return rep, err
			}
		}
		for _, ref := range gone {
			changed, err := m.delete(ctx, a, ref)
			if err != nil {
				return rep, err
			}
			if changed {
				rep.Deleted++
			}
		}
	}
	if !rep.Complete {
		return rep, nil
	}
	// A gap reported while this ran raised the generation and stays open.
	_, err = m.db.ExecContext(ctx, `DELETE FROM mirror_gap WHERE tenant = ? AND account = ? AND peer = ? AND gen = ?`,
		a.Tenant, a.User, peer, gen)
	return rep, err
}
