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

	"github.com/gotd/td/telegram/updates"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/store/sqlite"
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

// SeedChannelPts records the positions of channels that have none yet, in one
// transaction. A position already there stays: it may be newer.
func (s *Store) SeedChannelPts(ctx context.Context, userID int64, pts map[int64]int) error {
	if len(pts) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for id, p := range pts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_state (user_id, channel_id, pts) VALUES (?,?,?)
			ON CONFLICT (user_id, channel_id) DO NOTHING`, userID, id, p); err != nil {
			return err
		}
	}
	return tx.Commit()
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

// What is known of an account and the request to join a channel.
const (
	JoinNone      = ""
	JoinMember    = "member"
	JoinRequested = "requested" // an admin has to approve it
	JoinUncertain = "uncertain" // it was sent, or is being sent, and has no answer
	JoinRefused   = "refused"
)

// Peer is a source the owner named, with what is known about it so far.
// ChannelID is zero until Telegram has revealed the channel, which for an
// invite awaiting approval is not before the request is accepted. A channel has
// one record for each user. Its other names are aliases of that.
type Peer struct {
	Name      string // the owner's label
	Ref       string // "@username" or "+invitehash"
	ChannelID int64
	Public    bool
	Join      string // see the states above
}

// joinRank orders the states by how much they say, for a channel of which two
// records turn out to be one.
const joinRank = `CASE %s WHEN 'member' THEN 4 WHEN 'requested' THEN 3 WHEN 'uncertain' THEN 2 WHEN 'refused' THEN 1 ELSE 0 END`

// moreSaid is the state of a record that is written again. A look at a channel
// can be answered late, so it takes nothing away from what is known of a request
// to join: only SetJoin and ClaimJoin do.
var moreSaid = `CASE WHEN ` + fmt.Sprintf(joinRank, "excluded.join_state") + ` > ` + fmt.Sprintf(joinRank, "join_state") + ` THEN excluded.join_state ELSE join_state END`

// SavePeer stores or replaces a source by name. If the channel has a record
// already, that one stays and the name becomes an alias of it.
func (s *Store) SavePeer(ctx context.Context, userID int64, p Peer) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(query string, args ...any) {
		if err == nil {
			_, err = tx.ExecContext(ctx, query, args...)
		}
	}
	var first string
	if p.ChannelID != 0 {
		err = tx.QueryRowContext(ctx, `SELECT name FROM peer WHERE user_id = ? AND channel_id = ? AND name <> ?`, userID, p.ChannelID, p.Name).Scan(&first)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = nil
	}
	if first != "" {
		exec(`UPDATE peer SET public = ?, join_state = CASE WHEN `+fmt.Sprintf(joinRank, "?")+` > `+fmt.Sprintf(joinRank, "join_state")+` THEN ? ELSE join_state END
			WHERE user_id = ? AND name = ?`, p.Public, p.Join, p.Join, userID, first)
		exec(`DELETE FROM peer WHERE user_id = ? AND name = ?`, userID, p.Name)
		exec(`UPDATE source_alias SET peer = ? WHERE user_id = ? AND peer = ?`, first, userID, p.Name)
		exec(`INSERT INTO source_alias (user_id, name, peer) VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET peer = excluded.peer`, userID, p.Name, first)
	} else if p.ChannelID == 0 {
		// Nothing is known of the channel, and perhaps no longer true by now.
		exec(`INSERT INTO peer (user_id, name, ref, join_state) SELECT ?1, ?2, ?3, ?4
			WHERE NOT EXISTS (SELECT 1 FROM source_alias WHERE user_id = ?1 AND name = ?2)
			ON CONFLICT (user_id, name) DO UPDATE SET join_state = `+moreSaid, userID, p.Name, p.Ref, p.Join)
	} else {
		exec(`DELETE FROM source_alias WHERE user_id = ? AND name = ?`, userID, p.Name)
		exec(`INSERT INTO peer (user_id, name, ref, channel_id, public, join_state) VALUES (?,?,?,?,?,?)
			ON CONFLICT (user_id, name) DO UPDATE SET ref=excluded.ref, channel_id=excluded.channel_id,
				public=excluded.public, join_state = `+moreSaid,
			userID, p.Name, p.Ref, p.ChannelID, p.Public, p.Join)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// theRecord finds the record of a name, which can be an alias.
const theRecord = ` user_id = ?1 AND name = ifnull((SELECT peer FROM source_alias WHERE user_id = ?1 AND name = ?2), ?2)`

// Peer returns a stored source by any of its names. Name is that of the record.
func (s *Store) Peer(ctx context.Context, userID int64, name string) (Peer, bool, error) {
	var p Peer
	err := s.db.QueryRowContext(ctx, `SELECT name, ref, channel_id, public, join_state FROM peer WHERE`+theRecord, userID, name).
		Scan(&p.Name, &p.Ref, &p.ChannelID, &p.Public, &p.Join)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, false, nil
	}
	return p, err == nil, err
}

// ClaimJoin records that a request to join is about to be sent, as uncertain
// until SetJoin says what came of it. Of several callers one gets the claim;
// the others send nothing. None does while a request waits or had no answer,
// or for a member.
func (s *Store) ClaimJoin(ctx context.Context, userID int64, name string) (bool, error) {
	return s.changeJoin(ctx, userID, name, JoinUncertain, ` AND join_state IN ('', 'refused')`)
}

// ClaimJoinAgain is ClaimJoin for a person who asks again although a request
// waits or had no answer, if that is still its state.
func (s *Store) ClaimJoinAgain(ctx context.Context, userID int64, name, was string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE peer SET join_state = ?3 WHERE`+theRecord+` AND join_state = ?4`, userID, name, JoinUncertain, was)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetJoin records what is known of a request to join. It reports whether there
// is such a source.
func (s *Store) SetJoin(ctx context.Context, userID int64, name, state string) (bool, error) {
	return s.changeJoin(ctx, userID, name, state, "")
}

// ClearMember records that the account is no longer in a channel, unless the
// record says something newer, such as another request to join.
func (s *Store) ClearMember(ctx context.Context, userID int64, name string) (bool, error) {
	return s.changeJoin(ctx, userID, name, JoinNone, ` AND join_state = 'member'`)
}

func (s *Store) changeJoin(ctx context.Context, userID int64, name, state, also string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE peer SET join_state = ?3 WHERE`+theRecord+also, userID, name, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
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
	rows, err := s.db.QueryContext(ctx, `SELECT name, ref, channel_id, public, join_state FROM peer WHERE user_id = ? ORDER BY name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Peer
	for rows.Next() {
		var p Peer
		if err := rows.Scan(&p.Name, &p.Ref, &p.ChannelID, &p.Public, &p.Join); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// BeginRun marks the user's update loop as running and reports whether the
// previous run never called EndRun. After such a crash a callback gotd makes
// after writing its checkpoint may have been lost, so nothing kept from updates can be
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
