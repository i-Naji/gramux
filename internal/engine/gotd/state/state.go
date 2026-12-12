// Package state keeps what gotd needs to resume after a restart: the account
// and per-channel update checkpoints and the access hashes. gotd does not
// persist these itself; TDLib does, which is why this package sits under the
// gotd adapter and nowhere else.
package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/store/sqlite"

	"github.com/gotd/td/telegram/updates"
)

// Store implements gotd's update state and access hash storage on the
// service's SQLite database. Every row is keyed by the authorized user.
type Store struct{ db *sqlite.DB }

var (
	_ updates.StateStorage        = (*Store)(nil)
	_ updates.ChannelAccessHasher = (*Store)(nil)
	_ updates.UserAccessHasher    = (*Store)(nil)
)

// New wraps an open database whose schema is already applied.
func New(db *sqlite.DB) *Store { return &Store{db: db} }

// Identities are which Telegram user each account is, in the same database.
func (s *Store) Identities() *identity.Store { return identity.New(s.db) }

func (s *Store) GetState(ctx context.Context, userID int64) (updates.State, bool, error) {
	var st updates.State
	err := s.db.QueryRowContext(ctx, `SELECT pts, qts, date, seq FROM update_state WHERE user_id = ?`, userID).
		Scan(&st.Pts, &st.Qts, &st.Date, &st.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		return updates.State{}, false, nil
	}
	return st, err == nil, err
}

func (s *Store) SetState(ctx context.Context, userID int64, st updates.State) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO update_state (user_id, pts, qts, date, seq) VALUES (?,?,?,?,?)
		ON CONFLICT (user_id) DO UPDATE SET pts=excluded.pts, qts=excluded.qts, date=excluded.date, seq=excluded.seq`,
		userID, st.Pts, st.Qts, st.Date, st.Seq)
	return err
}

// set updates columns of an existing row and fails when there is none, which
// is how gotd tells "no state yet" from a stored value.
func (s *Store) set(ctx context.Context, userID int64, assign string, args ...any) error {
	res, err := s.db.ExecContext(ctx, `UPDATE update_state SET `+assign+` WHERE user_id = ?`, append(args, userID)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("state: no update state for user %d", userID)
	}
	return nil
}

func (s *Store) SetPts(ctx context.Context, userID int64, pts int) error {
	return s.set(ctx, userID, "pts = ?", pts)
}

func (s *Store) SetQts(ctx context.Context, userID int64, qts int) error {
	return s.set(ctx, userID, "qts = ?", qts)
}

func (s *Store) SetDate(ctx context.Context, userID int64, date int) error {
	return s.set(ctx, userID, "date = ?", date)
}

func (s *Store) SetSeq(ctx context.Context, userID int64, seq int) error {
	return s.set(ctx, userID, "seq = ?", seq)
}

func (s *Store) SetDateSeq(ctx context.Context, userID int64, date, seq int) error {
	return s.set(ctx, userID, "date = ?, seq = ?", date, seq)
}

func (s *Store) GetChannelPts(ctx context.Context, userID, channelID int64) (int, bool, error) {
	var pts int
	err := s.db.QueryRowContext(ctx, `SELECT pts FROM channel_state WHERE user_id = ? AND channel_id = ?`, userID, channelID).Scan(&pts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return pts, err == nil, err
}

func (s *Store) SetChannelPts(ctx context.Context, userID, channelID int64, pts int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_state (user_id, channel_id, pts) VALUES (?,?,?)
		ON CONFLICT (user_id, channel_id) DO UPDATE SET pts=excluded.pts`, userID, channelID, pts)
	return err
}

func (s *Store) ForEachChannels(ctx context.Context, userID int64, f func(ctx context.Context, channelID int64, pts int) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, pts FROM channel_state WHERE user_id = ? ORDER BY channel_id`, userID)
	if err != nil {
		return err
	}
	type row struct {
		id  int64
		pts int
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.pts); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	// A failed iteration must not pass for a short list: channels left out
	// here would not be resumed.
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	// Close before calling f: the pool has one connection and f may write.
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range all {
		if err := f(ctx, r.id, r.pts); err != nil {
			return err
		}
	}
	return nil
}

const upsertHash = `INSERT INTO access_hash (user_id, kind, id, hash) VALUES (?,?,?,?)
 ON CONFLICT (user_id, kind, id) DO UPDATE SET hash=excluded.hash WHERE hash<>excluded.hash`

func (s *Store) setHash(ctx context.Context, userID int64, kind string, id, hash int64) error {
	_, err := s.db.ExecContext(ctx, upsertHash, userID, kind, id, hash)
	return err
}

type PeerHash struct {
	Kind     string
	ID, Hash int64
}

// SaveHashes commits one Telegram response at a time, keeping FULL durability.
func (s *Store) SaveHashes(ctx context.Context, userID int64, hashes []PeerHash) error {
	if len(hashes) == 0 {
		return nil
	}
	if len(hashes) == 1 {
		h := hashes[0]
		return s.setHash(ctx, userID, h.Kind, h.ID, h.Hash)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, upsertHash)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, h := range hashes {
		if _, err = stmt.ExecContext(ctx, userID, h.Kind, h.ID, h.Hash); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) getHash(ctx context.Context, userID int64, kind string, id int64) (int64, bool, error) {
	var h int64
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM access_hash WHERE user_id = ? AND kind = ? AND id = ?`, userID, kind, id).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return h, err == nil, err
}

func (s *Store) SetChannelAccessHash(ctx context.Context, userID, channelID, accessHash int64) error {
	return s.setHash(ctx, userID, "channel", channelID, accessHash)
}

func (s *Store) GetChannelAccessHash(ctx context.Context, userID, channelID int64) (int64, bool, error) {
	return s.getHash(ctx, userID, "channel", channelID)
}

func (s *Store) SetUserAccessHash(ctx context.Context, userID, targetUserID, accessHash int64) error {
	return s.setHash(ctx, userID, "user", targetUserID, accessHash)
}

func (s *Store) GetUserAccessHash(ctx context.Context, userID, targetUserID int64) (int64, bool, error) {
	return s.getHash(ctx, userID, "user", targetUserID)
}

// Peer is a source the owner named, with what is known about it so far.
// ChannelID is zero until Telegram has revealed the channel, which for an
// invite awaiting approval is not before the request is accepted.
type Peer struct {
	Name      string // the owner's label
	Ref       string // "@username" or "+invitehash"
	ChannelID int64
	Public    bool
	Pending   bool // a join request is out; do not send another
}

// SavePeer stores or replaces a source by name.
func (s *Store) SavePeer(ctx context.Context, userID int64, p Peer) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO peer (user_id, name, ref, channel_id, public, pending) VALUES (?,?,?,?,?,?)
		ON CONFLICT (user_id, name) DO UPDATE SET ref=excluded.ref, channel_id=excluded.channel_id,
			public=excluded.public, pending=excluded.pending`,
		userID, p.Name, p.Ref, p.ChannelID, p.Public, p.Pending)
	return err
}

// Peer returns a stored source by name.
func (s *Store) Peer(ctx context.Context, userID int64, name string) (Peer, bool, error) {
	p := Peer{Name: name}
	err := s.db.QueryRowContext(ctx, `SELECT ref, channel_id, public, pending FROM peer WHERE user_id = ? AND name = ?`, userID, name).
		Scan(&p.Ref, &p.ChannelID, &p.Public, &p.Pending)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, false, nil
	}
	return p, err == nil, err
}

// PeerName returns the stored name of a channel for this user.
func (s *Store) PeerName(ctx context.Context, userID, channelID int64) (name string, public, found bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT name, public FROM peer WHERE user_id = ? AND channel_id = ?`, userID, channelID).Scan(&name, &public)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, nil
	}
	return name, public, err == nil, err
}

// Peers lists the user's sources by name.
func (s *Store) Peers(ctx context.Context, userID int64) ([]Peer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, ref, channel_id, public, pending FROM peer WHERE user_id = ? ORDER BY name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Peer
	for rows.Next() {
		var p Peer
		if err := rows.Scan(&p.Name, &p.Ref, &p.ChannelID, &p.Public, &p.Pending); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// BeginRun marks the user's update loop as running and reports whether the
// previous run never called EndRun. After such a crash a callback gotd makes
// after writing its checkpoint may have been lost, so nothing kept can be
// assumed current.
func (s *Store) BeginRun(ctx context.Context, userID int64) (unclean bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var running bool
	err = tx.QueryRowContext(ctx, `SELECT running FROM run_state WHERE user_id = ?`, userID).Scan(&running)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_state (user_id, running) VALUES (?, 1)
		ON CONFLICT (user_id) DO UPDATE SET running = 1`, userID); err != nil {
		return false, err
	}
	return running, tx.Commit()
}

// EndRun records a clean stop.
func (s *Store) EndRun(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE run_state SET running = 0 WHERE user_id = ?`, userID)
	return err
}

// Bot is a bot an account has talked to: what a request needs to address it.
type Bot struct {
	Username   string // "@name", lower case
	ID         int64
	AccessHash int64
	Title      string
}

// SaveBot stores or replaces a bot by username.
func (s *Store) SaveBot(ctx context.Context, userID int64, b Bot) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO bot_peer (user_id, username, bot_id, access_hash, title) VALUES (?,?,?,?,?)
		ON CONFLICT (user_id, username) DO UPDATE SET bot_id=excluded.bot_id, access_hash=excluded.access_hash, title=excluded.title`,
		userID, b.Username, b.ID, b.AccessHash, b.Title)
	return err
}

// Bot returns a stored bot by username.
func (s *Store) Bot(ctx context.Context, userID int64, username string) (Bot, bool, error) {
	b := Bot{Username: username}
	err := s.db.QueryRowContext(ctx, `SELECT bot_id, access_hash, title FROM bot_peer WHERE user_id = ? AND username = ?`,
		userID, username).Scan(&b.ID, &b.AccessHash, &b.Title)
	if errors.Is(err, sql.ErrNoRows) {
		return Bot{}, false, nil
	}
	return b, err == nil, err
}
