// Package chats keeps an account's chat list: what TDLib calls the chat
// list, with each chat's newest message, unread count and read position.
// It is loaded once from Telegram and kept current from updates, so listing
// chats costs no request.
package chats

import (
	"context"
	"database/sql"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"strconv"
	"time"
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

// upsert writes a chat as Telegram described it. With keepNewer, a chat
// whose stored newest message is newer than the described one was updated
// meanwhile, and it keeps that message and its unread count. A repair does
// not keep it: the stored message may be the one that was deleted.
func upsert(ctx context.Context, tx *sql.Tx, userID int64, c Chat, keepNewer bool) error {
	newer := "top_id > excluded.top_id"
	if !keepNewer {
		newer = "0"
	}
	muted := int64(0)
	if !c.MutedUntil.IsZero() {
		muted = c.MutedUntil.Unix()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO chat (user_id, ns, `+columns+`, repair) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)
		ON CONFLICT (user_id, ns, peer_id) DO UPDATE SET
			kind = excluded.kind, title = excluded.title, username = excluded.username,
			pinned = excluded.pinned, folder = excluded.folder, marked = excluded.marked,
			muted_until = excluded.muted_until, repair = 0,
			read_out = max(read_out, excluded.read_out),
			top_id = CASE WHEN `+newer+` THEN top_id ELSE excluded.top_id END,
			top_date = CASE WHEN `+newer+` THEN top_date ELSE excluded.top_date END,
			unread = CASE WHEN `+newer+` THEN unread ELSE excluded.unread END,
			mentions = CASE WHEN `+newer+` THEN mentions ELSE excluded.mentions END,
			read_in = max(read_in, excluded.read_in)`,
		userID, space(c.Kind), c.Kind, c.PeerID, c.Title, c.Username, c.TopID, c.TopDate.Unix(), c.Unread, c.Mentions,
		c.ReadIn, c.ReadOut, c.Pinned, c.Folder, c.Marked, muted)
	if err != nil || space(c.Kind) == "channel" || c.TopID == 0 {
		return err
	}
	return index(ctx, tx, userID, c.TopID, c.Kind, c.PeerID)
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
		if err := upsert(ctx, tx, userID, c, true); err != nil {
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_load_state (user_id, folder, date, msg_id, kind, peer_id) VALUES (?, 0, 0, 0, '', 0)`, userID); err != nil {
		return c, err
	}
	return Cursor{}, tx.Commit()
}

// SavePage stores one page of a load and where the next one starts, in one
// transaction.
func (s *Store) SavePage(ctx context.Context, userID int64, page []Chat, next Cursor) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range page {
		if err := upsert(ctx, tx, userID, c, true); err != nil {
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
// account's, and the list is current.
func (s *Store) EndLoad(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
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
		ON CONFLICT (user_id) DO UPDATE SET loaded_at = excluded.loaded_at, stale = 0`, userID, s.now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// Repair marks a chat whose counts or newest message are no longer known
// locally. It is corrected from Telegram, one request for all such chats,
// before the list is next used.
func (s *Store) Repair(ctx context.Context, userID int64, kind string, peerID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET repair = 1 WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		userID, space(kind), peerID)
	return err
}

// Repairs lists the chats waiting to be corrected: kind and peer only.
func (s *Store) Repairs(ctx context.Context, userID int64) ([]Chat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, peer_id FROM chat WHERE user_id = ? AND repair = 1 ORDER BY ns, peer_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		var c Chat
		if err := rows.Scan(&c.Kind, &c.PeerID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Repaired stores what Telegram said about the chats asked for. A chat it
// did not describe is gone from the account's list.
func (s *Store) Repaired(ctx context.Context, userID int64, found, asked []Chat) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	have := map[string]bool{}
	for _, c := range found {
		if err := upsert(ctx, tx, userID, c, false); err != nil {
			return err
		}
		have[space(c.Kind)+":"+strconv.FormatInt(c.PeerID, 10)] = true
	}
	for _, c := range asked {
		if have[space(c.Kind)+":"+strconv.FormatInt(c.PeerID, 10)] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat WHERE user_id = ? AND ns = ? AND peer_id = ?`,
			userID, space(c.Kind), c.PeerID); err != nil {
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE chat SET repair = 1 WHERE user_id = ? `+also+` AND (
			(ns, peer_id) IN (SELECT ns, peer_id FROM chat_message WHERE user_id = ? AND msg_id = ?)
			OR (ns <> 'channel' AND top_id = ?))`, userID, userID, id, id); err != nil {
			return err
		}
		if forget {
			if _, err := tx.ExecContext(ctx, `DELETE FROM chat_message WHERE user_id = ? AND msg_id = ?`, userID, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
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
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET marked = ? WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		marked, userID, space(kind), peerID)
	return err
}

// Mute records until when a chat is muted; a zero time unmutes it.
func (s *Store) Mute(ctx context.Context, userID int64, kind string, peerID int64, until time.Time) error {
	v := int64(0)
	if !until.IsZero() {
		v = until.Unix()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET muted_until = ? WHERE user_id = ? AND ns = ? AND peer_id = ?`,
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
	res, err := s.db.ExecContext(ctx, `UPDATE chat SET top_id = ?, top_date = ?,
		unread = unread + CASE WHEN ? > read_in THEN ? ELSE 0 END,
		mentions = mentions + CASE WHEN ? > read_in THEN ? ELSE 0 END
		WHERE user_id = ? AND ns = ? AND peer_id = ? AND top_id < ?`,
		m.ID, m.Date.Unix(), m.ID, unread, m.ID, mention, userID, space(m.Kind), m.PeerID, m.ID)
	if err != nil {
		return err
	}
	if space(m.Kind) != "channel" {
		if err := index(ctx, s.db, userID, m.ID, m.Kind, m.PeerID); err != nil {
			return err
		}
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	// Not newer than what is stored, or a chat not in the list. A chat that
	// the update does not describe is added to be repaired: Telegram has its
	// name and counts.
	c, repair := Chat{Kind: m.Kind, PeerID: m.PeerID}, 1
	if known != nil {
		c, repair = *known, 0
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO chat (user_id, ns, `+columns+`, repair) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (user_id, ns, peer_id) DO NOTHING`,
		userID, space(m.Kind), c.Kind, m.PeerID, c.Title, c.Username, m.ID, m.Date.Unix(), unread, mention, 0, 0, false, 0, false, 0, repair)
	return err
}

// ReadInbox records that the account read up to maxID; still is the number
// Telegram reports as left unread. An older position changes nothing.
func (s *Store) ReadInbox(ctx context.Context, userID int64, kind string, peerID int64, maxID, still int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET read_in = ?, unread = ?, marked = 0,
		mentions = CASE WHEN ? = 0 THEN 0 ELSE mentions END
		WHERE user_id = ? AND ns = ? AND peer_id = ? AND read_in <= ?`,
		maxID, still, still, userID, space(kind), peerID, maxID)
	return err
}

// ReadOutbox records that the other side read up to maxID.
func (s *Store) ReadOutbox(ctx context.Context, userID int64, kind string, peerID int64, maxID int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET read_out = max(read_out, ?) WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		maxID, userID, space(kind), peerID)
	return err
}

// Pin pins or unpins a chat.
func (s *Store) Pin(ctx context.Context, userID int64, kind string, peerID int64, pinned bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET pinned = ? WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		pinned, userID, space(kind), peerID)
	return err
}

// Fold moves a chat to a folder; 1 is the archive, 0 the main list.
func (s *Store) Fold(ctx context.Context, userID int64, kind string, peerID int64, folder int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET folder = ? WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		folder, userID, space(kind), peerID)
	return err
}

// Rename records a chat's new title and username. A chat that is not in the
// list is not added.
func (s *Store) Rename(ctx context.Context, userID int64, kind string, peerID int64, title, username string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat SET title = ?, username = ? WHERE user_id = ? AND ns = ? AND peer_id = ?`,
		title, username, userID, space(kind), peerID)
	return err
}

// MarkStale says updates may have been missed.
func (s *Store) MarkStale(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_sync (user_id, loaded_at, stale) VALUES (?, 0, 1)
		ON CONFLICT (user_id) DO UPDATE SET stale = 1`, userID)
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
