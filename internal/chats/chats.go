// Package chats keeps an account's chat list: what TDLib calls the chat
// list, with each chat's newest message, unread count and read position.
// It is loaded once from Telegram and kept current from updates, so listing
// chats costs no request.
package chats

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Kinds of chat.
const (
	User       = "user"       // a private chat with a person
	Bot        = "bot"        // a private chat with a bot
	Group      = "group"      // a basic group
	Supergroup = "supergroup" // a large group, which Telegram keeps as a channel
	Channel    = "channel"    // a broadcast channel
)

// space is the ID space a kind of chat lives in. A bot and a person share
// one; a supergroup and a channel share another.
func space(kind string) string {
	switch kind {
	case User, Bot:
		return "user"
	case Group:
		return "chat"
	}
	return "channel"
}

// Chat is one entry of the list.
type Chat struct {
	Kind     string
	PeerID   int64
	Title    string
	Username string
	// TopID and TopDate are the newest message.
	TopID   int
	TopDate time.Time
	Unread  int
	// Mentions counts unread messages that mention the account.
	Mentions int
	// ReadIn and ReadOut are the newest message read by the account and
	// by the other side.
	ReadIn, ReadOut int
	Pinned          bool
	Folder          int // 1 is the archive
	// Marked is the owner's "mark as unread".
	Marked     bool
	MutedUntil time.Time
}

// Message is a new message as an update reports it.
type Message struct {
	Kind    string
	PeerID  int64
	ID      int
	Date    time.Time
	Out     bool
	Mention bool
}

// Query selects chats.
type Query struct {
	Kind     string
	Unread   bool // only chats with unread messages
	Archived bool // include the archive
	// NotMutedAt leaves out the chats that are muted at that time.
	NotMutedAt time.Time
	Limit      int
}

// Status says whether the list can be trusted.
type Status struct {
	Loaded bool
	// Stale is set when updates may have been missed: the list is to be
	// loaded again before it is used.
	Stale   bool
	Updated time.Time
	// Loading is set while a load that stopped part way waits to go on.
	Loading bool
}

// Cursor is where a load of the list stands: the folder being read and the
// last chat of the last page read from it. A zero Cursor is the start; a
// Folder past the last one means everything was read.
type Cursor struct {
	Folder int
	Date   int
	ID     int
	Kind   string
	PeerID int64
}

// Store keeps the lists of all accounts in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
	tx  *sql.Tx // set in a Batch: writes join it
}

// w is where writes go: the batch's transaction, or the database.
func (s *Store) w() execer {
	if s.tx != nil {
		return s.tx
	}
	return s.db
}

// Batch runs f with a store whose writes are one transaction, committed
// when f returns nil and dropped when it fails. Reads of that store are not
// part of it.
func (s *Store) Batch(ctx context.Context, f func(*Store) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(&Store{db: s.db, now: s.now, tx: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// New returns the store.
func New(db *sqlite.DB, now func() time.Time) *Store { return &Store{db: db, now: now} }

const columns = `kind, peer_id, title, username, top_id, top_date, unread, mentions, read_in, read_out, pinned, folder, marked, muted_until`

func scan(rows *sql.Rows) (Chat, error) {
	var c Chat
	var date, muted int64
	err := rows.Scan(&c.Kind, &c.PeerID, &c.Title, &c.Username, &c.TopID, &date, &c.Unread, &c.Mentions,
		&c.ReadIn, &c.ReadOut, &c.Pinned, &c.Folder, &c.Marked, &muted)
	c.TopDate = time.Unix(date, 0).UTC()
	if muted > 0 {
		c.MutedUntil = time.Unix(muted, 0).UTC()
	}
	return c, err
}

// upsert writes a chat as Telegram described it.
func upsert(ctx context.Context, tx *sql.Tx, userID int64, c Chat) error {
	muted := int64(0)
	if !c.MutedUntil.IsZero() {
		muted = c.MutedUntil.Unix()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO chat (user_id, ns, `+columns+`, repair) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)
		ON CONFLICT (user_id, ns, peer_id) DO UPDATE SET
			kind = excluded.kind, title = excluded.title, username = excluded.username,
			pinned = excluded.pinned, folder = excluded.folder, marked = excluded.marked,
			muted_until = excluded.muted_until, repair = 0, rev = rev + 1,
			read_out = max(read_out, excluded.read_out),
			top_id = excluded.top_id, top_date = excluded.top_date, unread = excluded.unread, mentions = excluded.mentions,
			read_in = max(read_in, excluded.read_in)`,
		userID, space(c.Kind), c.Kind, c.PeerID, c.Title, c.Username, c.TopID, c.TopDate.Unix(), c.Unread, c.Mentions,
		c.ReadIn, c.ReadOut, c.Pinned, c.Folder, c.Marked, muted)
	if err != nil || space(c.Kind) == "channel" || c.TopID == 0 {
		return err
	}
	return index(ctx, tx, userID, c.TopID, c.Kind, c.PeerID)
}

// id names a chat as its ID space and number, "user:501".
func id(kind string, peerID int64) string {
	return space(kind) + ":" + strconv.FormatInt(peerID, 10)
}

// Revs are the revisions of an account's chats, by id. Each change of a chat
// raises its revision. Read them before asking Telegram: an answer says nothing
// about a chat that has changed since.
func (s *Store) Revs(ctx context.Context, userID int64) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ns || ':' || peer_id, rev FROM chat WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var chat string
		var rev int64
		if err := rows.Scan(&chat, &rev); err != nil {
			return nil, err
		}
		out[chat] = rev
	}
	return out, rows.Err()
}

// apply writes what Telegram said about a chat, if the chat is as it was when
// Telegram was asked. If not, it is marked for repair.
func apply(ctx context.Context, tx *sql.Tx, userID int64, c Chat, asked int64, wasThere bool) error {
	var now int64
	err := tx.QueryRowContext(ctx, `SELECT rev FROM chat WHERE user_id = ? AND ns = ? AND peer_id = ?`, userID, space(c.Kind), c.PeerID).Scan(&now)
	if err == sql.ErrNoRows {
		return upsert(ctx, tx, userID, c)
	}
	if err != nil {
		return err
	}
	if wasThere && now == asked {
		return upsert(ctx, tx, userID, c)
	}
	_, err = tx.ExecContext(ctx, `UPDATE chat SET repair = 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`, userID, space(c.Kind), c.PeerID)
	return err
}

// execer is a database or a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// index remembers which chat a message of a private chat or a basic group is
// in: their message IDs are the account's, and Telegram reports a deletion
// by ID alone. Channel messages are numbered per channel and are not kept.
func index(ctx context.Context, db execer, userID int64, msgID int, kind string, peerID int64) error {
	_, err := db.ExecContext(ctx, `INSERT INTO chat_message (user_id, msg_id, ns, peer_id) VALUES (?,?,?,?)
		ON CONFLICT (user_id, msg_id) DO NOTHING`, userID, msgID, space(kind), peerID)
	if err == nil && msgID%1000 == 0 {
		// The index keeps the account's newest messages only.
		_, err = db.ExecContext(ctx, `DELETE FROM chat_message WHERE user_id = ? AND msg_id < ?`, userID, msgID-keptMessages)
	}
	return err
}

// keptMessages is how many message IDs back the index reaches.
const keptMessages = 50_000

// Replace puts a freshly loaded list in place of the stored one.
func (s *Store) Replace(ctx context.Context, userID int64, list []Chat) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS chat_keep (ns TEXT, peer_id INTEGER)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM temp.chat_keep`); err != nil {
		return err
	}
	for _, c := range list {
		if err := upsert(ctx, tx, userID, c); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO temp.chat_keep VALUES (?, ?)`, space(c.Kind), c.PeerID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat WHERE user_id = ?
		AND (ns, peer_id) NOT IN (SELECT ns, peer_id FROM temp.chat_keep)`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_sync (user_id, loaded_at, stale) VALUES (?, ?, 0)
		ON CONFLICT (user_id) DO UPDATE SET loaded_at = excluded.loaded_at, stale = 0`, userID, s.now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// BeginLoad starts reading the list from Telegram, or returns where a load
// that stopped part way stands.
func (s *Store) BeginLoad(ctx context.Context, userID int64) (Cursor, error) {
	var c Cursor
	err := s.db.QueryRowContext(ctx, `SELECT folder, date, msg_id, kind, peer_id FROM chat_load_state WHERE user_id = ?`, userID).
		Scan(&c.Folder, &c.Date, &c.ID, &c.Kind, &c.PeerID)
	if err == nil {
		return c, nil
	}
	if err != sql.ErrNoRows {
		return c, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_load WHERE user_id = ?`, userID); err != nil {
		return c, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_load_state (user_id, folder, date, msg_id, kind, peer_id, stale_gen)
		VALUES (?1, 0, 0, 0, '', 0, ifnull((SELECT stale_gen FROM chat_sync WHERE user_id = ?1), 0))`, userID); err != nil {
		return c, err
	}
	return Cursor{}, tx.Commit()
}

// SavePage stores one page of a load and where the next one starts, in one
// transaction. asked are the revisions from before the page was asked for.
func (s *Store) SavePage(ctx context.Context, userID int64, page []Chat, next Cursor, asked map[string]int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range page {
		rev, wasThere := asked[id(c.Kind, c.PeerID)]
		if err := apply(ctx, tx, userID, c, rev, wasThere); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_load (user_id, ns, peer_id) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, userID, space(c.Kind), c.PeerID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_load_state SET folder = ?, date = ?, msg_id = ?, kind = ?, peer_id = ?
		WHERE user_id = ?`, next.Folder, next.Date, next.ID, next.Kind, next.PeerID, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// EndLoad finishes a load: chats it did not see are no longer the
// account's, and the list is current, unless updates were missed since it began.
func (s *Store) EndLoad(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var began int64
	if err := tx.QueryRowContext(ctx, `SELECT stale_gen FROM chat_load_state WHERE user_id = ?`, userID).Scan(&began); err != nil {
		return err
	}
	for _, stmt := range []string{
		`DELETE FROM chat WHERE user_id = ?1 AND (ns, peer_id) NOT IN (SELECT ns, peer_id FROM chat_load WHERE user_id = ?1)`,
		`DELETE FROM chat_load WHERE user_id = ?1`,
		`DELETE FROM chat_load_state WHERE user_id = ?1`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, userID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_sync (user_id, loaded_at, stale) VALUES (?, ?, 0)
		ON CONFLICT (user_id) DO UPDATE SET loaded_at = excluded.loaded_at, stale = stale_gen <> ?`, userID, s.now().Unix(), began); err != nil {
		return err
	}
	return tx.Commit()
}

// Repair marks a chat whose counts or newest message are no longer known
// locally. It is corrected from Telegram, one request for all such chats,
// before the list is next used.
func (s *Store) Repair(ctx context.Context, userID int64, kind string, peerID int64) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET repair = 1, rev = rev + 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		userID, space(kind), peerID)
	return err
}

// Repair names a chat to correct, and its revision when that was read.
type Repair struct {
	Chat string // "user:501"
	Rev  int64
}

// Repairs lists the chats waiting to be corrected.
func (s *Store) Repairs(ctx context.Context, userID int64) ([]Repair, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ns || ':' || peer_id, rev FROM chat WHERE user_id = ? AND repair = 1 ORDER BY ns, peer_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Repair
	for rows.Next() {
		var r Repair
		if err := rows.Scan(&r.Chat, &r.Rev); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Repaired stores what Telegram said about the chats asked for. A chat it
// did not describe is gone from the account's list. A chat that has changed
// since it was asked about keeps waiting.
func (s *Store) Repaired(ctx context.Context, userID int64, found []Chat, asked []Repair) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revs, have := map[string]int64{}, map[string]bool{}
	for _, r := range asked {
		revs[r.Chat] = r.Rev
	}
	for _, c := range found {
		rev, wasThere := revs[id(c.Kind, c.PeerID)]
		if err := apply(ctx, tx, userID, c, rev, wasThere); err != nil {
			return err
		}
		have[id(c.Kind, c.PeerID)] = true
	}
	for _, r := range asked {
		if have[r.Chat] {
			continue
		}
		ns, peer, _ := strings.Cut(r.Chat, ":")
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat WHERE user_id = ? AND ns = ? AND peer_id = CAST(? AS INTEGER) AND rev = ?`,
			userID, ns, peer, r.Rev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Deleted applies a deletion of messages of private chats and basic groups:
// the chats they were in are repaired.
func (s *Store) Deleted(ctx context.Context, userID int64, ids []int) error {
	return s.byMessages(ctx, userID, ids, "", true)
}

// ContentsRead applies messages whose mentions or contents were read: chats
// with unread mentions among them are repaired.
func (s *Store) ContentsRead(ctx context.Context, userID int64, ids []int) error {
	return s.byMessages(ctx, userID, ids, "AND mentions > 0", false)
}

func (s *Store) byMessages(ctx context.Context, userID int64, ids []int, also string, forget bool) error {
	tx, commit := s.w(), func() error { return nil }
	if s.tx == nil {
		t, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer t.Rollback()
		tx, commit = t, t.Commit
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE chat SET repair = 1, rev = rev + 1 WHERE user_id = ? `+also+`
			AND (ns, peer_id) IN (SELECT ns, peer_id FROM chat_message WHERE user_id = ? AND msg_id = ?)`, userID, userID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chat SET repair = 1, rev = rev + 1 WHERE user_id = ? `+also+`
			AND ns <> 'channel' AND top_id = ?`, userID, id); err != nil {
			return err
		}
		if forget {
			if _, err := tx.ExecContext(ctx, `DELETE FROM chat_message WHERE user_id = ? AND msg_id = ?`, userID, id); err != nil {
				return err
			}
		}
	}
	return commit()
}

// DeletedInChannel applies a deletion in a supergroup or channel.
func (s *Store) DeletedInChannel(ctx context.Context, userID, channelID int64, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	return s.Repair(ctx, userID, Channel, channelID)
}

// Mark sets or clears the owner's "mark as unread".
func (s *Store) Mark(ctx context.Context, userID int64, kind string, peerID int64, marked bool) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET marked = ?, rev = rev + 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		marked, userID, space(kind), peerID)
	return err
}

// Mute records until when a chat is muted; a zero time unmutes it.
func (s *Store) Mute(ctx context.Context, userID int64, kind string, peerID int64, until time.Time) error {
	v := int64(0)
	if !until.IsZero() {
		v = until.Unix()
	}
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET muted_until = ?, rev = rev + 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		v, userID, space(kind), peerID)
	return err
}

// Message applies a new message. An update may be delivered again after a
// restart; a message that is not newer than the chat's newest changes
// nothing, so it is counted once. known describes the chat when the update
// carried it; without it a chat that is not in the list is not added, and
// the list is marked for reloading.
func (s *Store) Message(ctx context.Context, userID int64, m Message, known *Chat) error {
	unread, mention := 0, 0
	if !m.Out {
		unread = 1
		if m.Mention {
			mention = 1
		}
	}
	res, err := s.w().ExecContext(ctx, `UPDATE chat SET top_id = ?, top_date = ?, rev = rev + 1,
		unread = unread + CASE WHEN ? > read_in THEN ? ELSE 0 END,
		mentions = mentions + CASE WHEN ? > read_in THEN ? ELSE 0 END
		WHERE user_id = ? AND ns = ? AND peer_id = ? AND top_id < ?`,
		m.ID, m.Date.Unix(), m.ID, unread, m.ID, mention, userID, space(m.Kind), m.PeerID, m.ID)
	if err != nil {
		return err
	}
	if space(m.Kind) != "channel" {
		if err := index(ctx, s.w(), userID, m.ID, m.Kind, m.PeerID); err != nil {
			return err
		}
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 1 {
		return s.duringLoad(ctx, userID, m)
	}
	// Not newer than what is stored, or a chat not in the list. A chat that
	// the update does not describe is added to be repaired: Telegram has its
	// name and counts.
	c, repair := Chat{Kind: m.Kind, PeerID: m.PeerID}, 1
	if known != nil {
		c, repair = *known, 0
	}
	_, err = s.w().ExecContext(ctx, `INSERT INTO chat (user_id, ns, `+columns+`, repair) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (user_id, ns, peer_id) DO NOTHING`,
		userID, space(m.Kind), c.Kind, m.PeerID, c.Title, c.Username, m.ID, m.Date.Unix(), unread, mention, 0, 0, false, 0, false, 0, repair)
	if err != nil {
		return err
	}
	return s.duringLoad(ctx, userID, m)
}

// duringLoad keeps the chat of a message that comes while the list is read: the
// load may have passed the place where the chat is now. Its counts are asked for
// afterwards.
func (s *Store) duringLoad(ctx context.Context, userID int64, m Message) error {
	res, err := s.w().ExecContext(ctx, `INSERT INTO chat_load (user_id, ns, peer_id) SELECT ?1, ?2, ?3
		WHERE EXISTS (SELECT 1 FROM chat_load_state WHERE user_id = ?1) ON CONFLICT DO UPDATE SET peer_id = peer_id`, userID, space(m.Kind), m.PeerID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return s.Repair(ctx, userID, m.Kind, m.PeerID)
}

// ReadInbox records that the account read up to maxID; still is the number
// Telegram reports as left unread. An older position changes nothing.
func (s *Store) ReadInbox(ctx context.Context, userID int64, kind string, peerID int64, maxID, still int) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET read_in = ?, unread = ?, marked = 0, rev = rev + 1,
		mentions = CASE WHEN ? = 0 THEN 0 ELSE mentions END
		WHERE user_id = ? AND ns = ? AND peer_id = ? AND read_in <= ?`,
		maxID, still, still, userID, space(kind), peerID, maxID)
	return err
}

// ReadTo records that the account itself read up to maxID. How many messages
// are left is known only if nothing newer is there; otherwise the chat is
// repaired.
func (s *Store) ReadTo(ctx context.Context, userID int64, kind string, peerID int64, maxID int) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET read_in = ?1, marked = 0, rev = rev + 1,
		unread = CASE WHEN top_id <= ?1 THEN 0 ELSE unread END,
		mentions = CASE WHEN top_id <= ?1 THEN 0 ELSE mentions END,
		repair = CASE WHEN top_id <= ?1 THEN repair ELSE 1 END
		WHERE user_id = ?2 AND ns = ?3 AND peer_id = ?4 AND read_in <= ?1`, maxID, userID, space(kind), peerID)
	return err
}

// ReadOutbox records that the other side read up to maxID.
func (s *Store) ReadOutbox(ctx context.Context, userID int64, kind string, peerID int64, maxID int) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET read_out = max(read_out, ?), rev = rev + 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		maxID, userID, space(kind), peerID)
	return err
}

// Pin pins or unpins a chat.
func (s *Store) Pin(ctx context.Context, userID int64, kind string, peerID int64, pinned bool) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET pinned = ?, rev = rev + 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		pinned, userID, space(kind), peerID)
	return err
}

// Fold moves a chat to a folder; 1 is the archive, 0 the main list.
func (s *Store) Fold(ctx context.Context, userID int64, kind string, peerID int64, folder int) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET folder = ?, rev = rev + 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		folder, userID, space(kind), peerID)
	return err
}

// Rename records a chat's new title and username. A chat that is not in the
// list is not added.
func (s *Store) Rename(ctx context.Context, userID int64, kind string, peerID int64, title, username string) error {
	_, err := s.w().ExecContext(ctx, `UPDATE chat SET title = ?1, username = ?2, rev = rev + 1
		WHERE user_id = ?3 AND ns = ?4 AND peer_id = ?5 AND (title <> ?1 OR username <> ?2)`,
		title, username, userID, space(kind), peerID)
	return err
}

// MarkStale says updates may have been missed.
func (s *Store) MarkStale(ctx context.Context, userID int64) error {
	_, err := s.w().ExecContext(ctx, `INSERT INTO chat_sync (user_id, loaded_at, stale, stale_gen) VALUES (?, 0, 1, 1)
		ON CONFLICT (user_id) DO UPDATE SET stale = 1, stale_gen = stale_gen + 1`, userID)
	return err
}

// Status reports whether the list was loaded and can be trusted.
func (s *Store) Status(ctx context.Context, userID int64) (Status, error) {
	var loaded int64
	var stale bool
	err := s.db.QueryRowContext(ctx, `SELECT loaded_at, stale FROM chat_sync WHERE user_id = ?`, userID).Scan(&loaded, &stale)
	if err == sql.ErrNoRows {
		var st Status
		err = s.db.QueryRowContext(ctx, `SELECT count(*) > 0 FROM chat_load_state WHERE user_id = ?`, userID).Scan(&st.Loading)
		return st, err
	}
	if err != nil {
		return Status{}, err
	}
	st := Status{Loaded: loaded > 0, Stale: stale}
	if st.Loaded {
		st.Updated = time.Unix(loaded, 0).UTC()
	}
	err = s.db.QueryRowContext(ctx, `SELECT count(*) > 0 FROM chat_load_state WHERE user_id = ?`, userID).Scan(&st.Loading)
	return st, err
}

// Get returns one chat of the list; ok is false when it is not there.
func (s *Store) Get(ctx context.Context, userID int64, kind string, peerID int64) (c Chat, ok bool, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM chat WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		userID, space(kind), peerID)
	if err != nil {
		return Chat{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return Chat{}, false, rows.Err()
	}
	c, err = scan(rows)
	return c, err == nil, err
}

// List returns chats pinned first, then by newest message, and the counts
// of the whole list: per kind, "unread", "archived" and "all".
func (s *Store) List(ctx context.Context, userID int64, q Query) ([]Chat, map[string]int, error) {
	counts := map[string]int{}
	rows, err := s.db.QueryContext(ctx, `SELECT kind,total,unread,archived FROM chat_counts WHERE user_id=? AND total>0`, userID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var kind string
		var n, unread, archived int
		if err := rows.Scan(&kind, &n, &unread, &archived); err != nil {
			rows.Close()
			return nil, nil, err
		}
		counts[kind] += n
		counts["unread"] += unread
		counts["archived"] += archived
		counts["all"] += n
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	limit := q.Limit
	if limit <= 0 {
		limit = -1
	}
	var loud int64 // 0: however muted
	if !q.NotMutedAt.IsZero() {
		loud = q.NotMutedAt.Unix()
	}
	rows, err = s.db.QueryContext(ctx, `SELECT `+columns+` FROM chat WHERE user_id = ?
		AND (? = '' OR kind = ?) AND (? = 0 OR unread > 0 OR marked) AND (? = 1 OR folder = 0)
		AND (? = 0 OR muted_until <= ?)
		ORDER BY pinned DESC, top_date DESC, peer_id LIMIT ?`,
		userID, q.Kind, q.Kind, q.Unread, q.Archived, loud, loud, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, c)
	}
	return out, counts, rows.Err()
}
