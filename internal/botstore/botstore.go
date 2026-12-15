// Package botstore keeps the messages a bot account receives. Bots cannot
// fetch history or search, so what a bot saw is all there is: this store is
// where its reads come from, with the time each chat has been kept since.
package botstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/notify"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Incoming is a message the bot received or sent, with the chat it is in.
type Incoming struct {
	Chat     string // user:N, chat:N or channel:N
	Kind     string // user, bot, group, supergroup or channel
	Title    string
	Username string
	Msg      engine.ChatMessage
}

// Store keeps bot messages in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
	// Hub wakes what waits for a chat's news; see Key.
	Hub           *notify.Hub
	QuestionEnded chan struct{}
}

// Key is what a wait on a chat of a bot account listens to. An empty chat is
// every event of the account.
func Key(a engine.Account, chat string) string { return a.String() + "/" + chat }

// New returns a store.
func New(db *sqlite.DB, now func() time.Time) *Store {
	return &Store{db: db, now: now, Hub: &notify.Hub{}, QuestionEnded: make(chan struct{}, 1)}
}

// Item is one thing that an update brought. One of its fields is set.
type Item struct {
	Message *Incoming // new or edited
	Deleted *Deletion
	Press   *Press
	// Approval is a press on a card of the service's own. Agents do not see it:
	// it waits for Approvals until it is taken.
	Approval *Press
	Event    *Event
}

// Deletion is messages that are gone. An empty Chat means any chat of the
// account but channels, where Telegram numbers messages per account.
type Deletion struct {
	Chat string
	IDs  []int
}

// Apply stores what one batch of updates brought, in its order, all or nothing.
// A batch that comes again changes nothing.
func (s *Store) Apply(ctx context.Context, a engine.Account, batch []Item) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var keys []string
	var answered bool
	for _, x := range batch {
		switch {
		case x.Message != nil:
			m := x.Message
			if !m.Msg.Out && m.Msg.Edited.IsZero() && m.Chat == m.Msg.FromID && strings.TrimSpace(m.Msg.Text) != "" {
				var matched bool
				matched, err = s.reply(ctx, tx, a, *m)
				answered = answered || matched
			}
			if err == nil {
				err = s.message(ctx, tx, a, *m)
			}
			keys = append(keys, Key(a, x.Message.Chat))
		case x.Deleted != nil:
			err = s.gone(ctx, tx, a, *x.Deleted)
			keys = append(keys, Key(a, x.Deleted.Chat))
		case x.Press != nil:
			if strings.HasPrefix(x.Press.Data, QuestionPrefix) {
				err = s.choose(ctx, tx, a, x.Press)
				answered = answered || !x.Press.Closed
			} else {
				err = s.press(ctx, tx, "bot_press", a, *x.Press)
			}
			keys = append(keys, Key(a, x.Press.Chat))
		case x.Approval != nil:
			err = s.press(ctx, tx, "bot_approval_press", a, *x.Approval)
		case x.Event != nil:
			err = s.event(ctx, tx, a, *x.Event)
			keys = append(keys, Key(a, x.Event.Chat), Key(a, ""))
		}
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if answered {
		s.wakeQuestions()
	}
	for _, k := range keys {
		s.Hub.Notify(k)
	}
	return nil
}

// Keep stores new and edited messages, and their chats.
func (s *Store) Keep(ctx context.Context, a engine.Account, in []Incoming) error {
	batch := make([]Item, len(in))
	for i := range in {
		batch[i].Message = &in[i]
	}
	return s.Apply(ctx, a, batch)
}

// Delete marks messages deleted: see Deletion.
func (s *Store) Delete(ctx context.Context, a engine.Account, chat string, ids []int) error {
	return s.Apply(ctx, a, []Item{{Deleted: &Deletion{chat, ids}}})
}

// message stores a message and its chat. One that was deleted stays deleted, and
// an older edit does not take the place of a newer one, whichever comes last.
func (s *Store) message(ctx context.Context, tx *sql.Tx, a engine.Account, m Incoming) error {
	c := m.Msg
	edited := int64(0)
	if !c.Edited.IsZero() {
		edited = c.Edited.Unix()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO bot_message
		(tenant, account, chat, msg_id, date, edited, out, from_id, from_name, from_username, text, media, reply_to, mentions_me, deleted)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14,
			EXISTS (SELECT 1 FROM bot_deleted WHERE tenant = ?1 AND account = ?2 AND msg_id = ?4 AND (chat = ?3 OR chat = '' AND ?3 NOT LIKE 'channel:%')))
		ON CONFLICT (tenant, account, chat, msg_id) DO UPDATE SET edited = excluded.edited, text = excluded.text,
			media = CASE WHEN excluded.media <> '' THEN excluded.media ELSE bot_message.media END
		WHERE excluded.edited >= bot_message.edited`,
		a.Tenant, a.User, m.Chat, c.ID, c.Date.Unix(), edited, c.Out, c.FromID, c.From, c.FromUsername, c.Text, c.Media,
		c.ReplyTo, c.MentionsMe); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO bot_chat (tenant, account, chat, kind, title, username, kept_since, last_id, last_date)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant, account, chat) DO UPDATE SET
			kind = CASE WHEN excluded.kind <> '' THEN excluded.kind ELSE bot_chat.kind END,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE bot_chat.title END,
			username = CASE WHEN excluded.username <> '' THEN excluded.username ELSE bot_chat.username END,
			last_id = MAX(bot_chat.last_id, excluded.last_id), last_date = MAX(bot_chat.last_date, excluded.last_date)`,
		a.Tenant, a.User, m.Chat, m.Kind, m.Title, m.Username, s.now().Unix(), c.ID, c.Date.Unix())
	return err
}

// gone marks messages deleted, and remembers it for one that comes later.
func (s *Store) gone(ctx context.Context, tx *sql.Tx, a engine.Account, d Deletion) error {
	for _, id := range d.IDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO bot_deleted (tenant, account, chat, msg_id, at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			a.Tenant, a.User, d.Chat, id, s.now().Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bot_message SET deleted = 1 WHERE tenant = ?1 AND account = ?2 AND msg_id = ?3
			AND (chat = ?4 OR ?4 = '' AND chat NOT LIKE 'channel:%')`, a.Tenant, a.User, id, d.Chat); err != nil {
			return err
		}
	}
	return nil
}

// Seen reports whether a message is on record as one of a chat.
func (s *Store) Seen(ctx context.Context, a engine.Account, chat string, id int) (seen bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM bot_message WHERE tenant = ? AND account = ? AND chat = ? AND msg_id = ? AND deleted = 0)`,
		a.Tenant, a.User, chat, id).Scan(&seen)
	return seen, err
}

// NotSent returns those of ids that are not on record as messages the bot sent
// to the chat and that are still there.
func (s *Store) NotSent(ctx context.Context, a engine.Account, chat string, ids []int) ([]int, error) {
	var other []int
	for _, id := range ids {
		var sent bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM bot_message
			WHERE tenant = ? AND account = ? AND chat = ? AND msg_id = ? AND out = 1 AND deleted = 0)`,
			a.Tenant, a.User, chat, id).Scan(&sent); err != nil {
			return nil, err
		}
		if !sent {
			other = append(other, id)
		}
	}
	return other, nil
}

const cols = `msg_id, date, edited, out, from_id, from_name, from_username, text, media, reply_to, mentions_me`

func scan(rows *sql.Rows) ([]engine.ChatMessage, error) {
	defer rows.Close()
	var out []engine.ChatMessage
	for rows.Next() {
		var m engine.ChatMessage
		var date, edited int64
		if err := rows.Scan(&m.ID, &date, &edited, &m.Out, &m.FromID, &m.From, &m.FromUsername, &m.Text, &m.Media,
			&m.ReplyTo, &m.MentionsMe); err != nil {
			return nil, err
		}
		m.Date = time.Unix(date, 0).UTC()
		if edited != 0 {
			m.Edited = time.Unix(edited, 0).UTC()
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// known reports whether the bot has kept anything of a chat.
func (s *Store) known(ctx context.Context, a engine.Account, chat string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bot_chat WHERE tenant = ? AND account = ? AND chat = ?`,
		a.Tenant, a.User, chat).Scan(&n)
	return n > 0, err
}

// ChatHistory pages through a chat's kept messages like the engine does:
// the newest page, or the page before BeforeID or after AfterID, oldest
// first.
func (s *Store) ChatHistory(ctx context.Context, a engine.Account, chat string, q engine.HistoryQuery) (page engine.HistoryPage, err error) {
	if ok, err := s.known(ctx, a, chat); err != nil {
		return page, err
	} else if !ok {
		return page, fmt.Errorf("%w: the bot has not seen %s", engine.ErrNotFound, chat)
	}
	limit := q.Limit
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	where := `tenant = ? AND account = ? AND chat = ? AND deleted = 0`
	args := []any{a.Tenant, a.User, chat}
	order := "DESC"
	switch {
	case q.AfterID > 0 && q.BeforeID == 0:
		where += " AND msg_id > ?"
		args = append(args, q.AfterID)
		order = "ASC"
	default:
		if q.BeforeID > 0 {
			where += " AND msg_id < ?"
			args = append(args, q.BeforeID)
		}
		if q.AfterID > 0 {
			where += " AND msg_id > ?"
			args = append(args, q.AfterID)
		}
		if !q.BeforeDate.IsZero() && q.BeforeID == 0 {
			where += " AND date < ?"
			args = append(args, q.BeforeDate.Unix())
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM bot_message WHERE `+where+` ORDER BY msg_id `+order+` LIMIT ?`,
		append(args, limit)...)
	if err != nil {
		return page, err
	}
	if page.Messages, err = scan(rows); err != nil {
		return page, err
	}
	ms := page.Messages
	sort.Slice(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
	ids := make([]int, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	err = page.Turn(q, ids)
	page.End = page.End || len(ms) < limit // what is kept can all be shown
	return page, err
}

// WaitMessages returns the chat's kept messages after afterID, waiting up
// to wait for one to arrive. newest is the newest id seen, to wait again
// from.
func (s *Store) WaitMessages(ctx context.Context, a engine.Account, chat string, afterID int, wait time.Duration) ([]engine.ChatMessage, int, error) {
	if ok, err := s.known(ctx, a, chat); err != nil {
		return nil, 0, err
	} else if !ok {
		return nil, 0, fmt.Errorf("%w: the bot has not seen %s", engine.ErrNotFound, chat)
	}
	if afterID == 0 {
		// From now: what arrives after the newest kept message.
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(msg_id), 0) FROM bot_message WHERE tenant = ? AND account = ? AND chat = ?`,
			a.Tenant, a.User, chat).Scan(&afterID); err != nil {
			return nil, 0, err
		}
	}
	deadline := time.Now().Add(wait)
	seen, stop := s.Hub.Subscribe(Key(a, chat))
	defer stop()
	for {
		page, err := s.ChatHistory(ctx, a, chat, engine.HistoryQuery{AfterID: afterID, Limit: 100})
		if err != nil {
			return nil, 0, err
		}
		ms := page.Messages
		if len(ms) > 0 {
			return ms, ms[len(ms)-1].ID, nil
		}
		if !time.Now().Before(deadline) {
			return nil, afterID, nil
		}
		var werr error
		if seen, werr = s.Hub.Wait(ctx, Key(a, chat), seen, time.Until(deadline)); werr != nil {
			return nil, afterID, engine.WaitOver(ctx)
		}
	}
}

// Chats lists the chats the bot has seen, the most recent first.
func (s *Store) Chats(ctx context.Context, a engine.Account, q engine.ChatQuery) (engine.ChatPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	where := `tenant = ? AND account = ?`
	args := []any{a.Tenant, a.User}
	if q.Kind != "" {
		where += " AND kind = ?"
		args = append(args, q.Kind)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT chat, kind, title, username, last_id, last_date FROM bot_chat WHERE `+where+
		` ORDER BY last_date DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return engine.ChatPage{}, err
	}
	defer rows.Close()
	page := engine.ChatPage{Chats: []engine.Chat{}, Counts: map[string]int{}, Updated: s.now()}
	for rows.Next() {
		var c engine.Chat
		var last int64
		if err := rows.Scan(&c.ID, &c.Kind, &c.Title, &c.Username, &c.LastMessageID, &last); err != nil {
			return engine.ChatPage{}, err
		}
		c.LastDate = time.Unix(last, 0).UTC()
		page.Chats = append(page.Chats, c)
		page.Counts[c.Kind]++
		page.Counts["all"]++
	}
	return page, rows.Err()
}

// KeptSince is when the bot began keeping a chat's messages.
func (s *Store) KeptSince(ctx context.Context, a engine.Account, chat string) (time.Time, bool, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT kept_since FROM bot_chat WHERE tenant = ? AND account = ? AND chat = ?`,
		a.Tenant, a.User, chat).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return time.Unix(at, 0).UTC(), true, nil
}

// Owner is the person paired with the bot, as "user:N".
func (s *Store) Owner(ctx context.Context, a engine.Account) (string, bool, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT owner_id FROM bot_owner WHERE tenant = ? AND account = ?`, a.Tenant, a.User).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return "user:" + strconv.FormatInt(id, 10), true, nil
}

// Press is a press of one of the bot's inline buttons.
type Press struct {
	ID      int       `json:"id"` // to read on from, as after
	Chat    string    `json:"chat"`
	Message int       `json:"message"`
	FromID  string    `json:"from_id"`
	From    string    `json:"from,omitempty"`
	Data    string    `json:"data"`
	At      time.Time `json:"at"`
	Closed  bool      `json:"-"` // a late press on an owner question
	// Once names it among the presses, so that it is stored once.
	Once string `json:"-"`
}

// KeepPress stores a button press.
func (s *Store) KeepPress(ctx context.Context, a engine.Account, p Press) error {
	return s.Apply(ctx, a, []Item{{Press: &p}})
}

func (s *Store) press(ctx context.Context, tx *sql.Tx, table string, a engine.Account, p Press) error {
	if p.At.IsZero() {
		p.At = s.now()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (tenant, account, chat, msg_id, from_id, from_name, data, at, once)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		a.Tenant, a.User, p.Chat, p.Message, p.FromID, p.From, p.Data, p.At.Unix(), p.Once)
	return err
}

// Approvals are the presses on the service's own cards that nobody has taken.
func (s *Store) Approvals(ctx context.Context, a engine.Account) ([]Press, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, chat, msg_id, from_id, from_name, data, at FROM bot_approval_press
		WHERE tenant = ? AND account = ? ORDER BY id`, a.Tenant, a.User)
	if err != nil {
		return nil, err
	}
	return scanPresses(rows)
}

// Took forgets a press on one of the service's own cards.
func (s *Store) Took(ctx context.Context, id int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bot_approval_press WHERE id = ?`, id)
	return err
}

func scanPresses(rows *sql.Rows) ([]Press, error) {
	defer rows.Close()
	out := []Press{}
	for rows.Next() {
		var p Press
		var at int64
		if err := rows.Scan(&p.ID, &p.Chat, &p.Message, &p.FromID, &p.From, &p.Data, &at); err != nil {
			return nil, err
		}
		p.At = time.Unix(at, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// Presses returns presses in a chat after an id, oldest first, waiting up
// to wait for one.
func (s *Store) Presses(ctx context.Context, a engine.Account, chat string, after int, wait time.Duration) ([]Press, error) {
	deadline := time.Now().Add(wait)
	seen, stop := s.Hub.Subscribe(Key(a, chat))
	defer stop()
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT id, chat, msg_id, from_id, from_name, data, at FROM bot_press
			WHERE tenant = ? AND account = ? AND chat = ? AND id > ? ORDER BY id LIMIT 100`, a.Tenant, a.User, chat, after)
		if err != nil {
			return nil, err
		}
		out, err := scanPresses(rows)
		if err != nil {
			return nil, err
		}
		if len(out) > 0 || !time.Now().Before(deadline) {
			return out, nil
		}
		var werr error
		if seen, werr = s.Hub.Wait(ctx, Key(a, chat), seen, time.Until(deadline)); werr != nil {
			return out, engine.WaitOver(ctx)
		}
	}
}

// PressesOn returns the presses of the buttons of one message, oldest first.
func (s *Store) PressesOn(ctx context.Context, a engine.Account, chat string, msgID int) ([]Press, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, chat, msg_id, from_id, from_name, data, at FROM bot_press
		WHERE tenant = ? AND account = ? AND chat = ? AND msg_id = ? ORDER BY id`, a.Tenant, a.User, chat, msgID)
	if err != nil {
		return nil, err
	}
	return scanPresses(rows)
}

// Status is the message that a caller's status key last used, the bot that sent
// it and the owner's chat it is in. Those two are empty in one from before they
// were kept.
type Status struct {
	Message    int
	Bot, Owner string
}

// Status returns it.
func (s *Store) Status(ctx context.Context, tenant, caller, key string) (st Status, known bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT message_id, bot, owner FROM owner_status WHERE tenant = ? AND caller = ? AND key = ?`, tenant, caller, key).
		Scan(&st.Message, &st.Bot, &st.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return st, false, nil
	}
	return st, err == nil, err
}

// SetStatus records the message a caller's status key uses.
func (s *Store) SetStatus(ctx context.Context, tenant, caller, key string, st Status) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO owner_status (tenant, caller, key, message_id, updated, bot, owner) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (tenant, caller, key) DO UPDATE SET message_id = excluded.message_id, updated = excluded.updated,
			bot = excluded.bot, owner = excluded.owner`,
		tenant, caller, key, st.Message, s.now().Unix(), st.Bot, st.Owner)
	return err
}

// Event is something that happened to a bot other than a message or a
// press: an inline query, someone joining, leaving or changing role in a
// group it is in, or asking to join one it administers.
type Event struct {
	ID      int       `json:"id"`
	Kind    string    `json:"kind"` // inline_query, joined, left, changed, join_request
	Chat    string    `json:"chat,omitempty"`
	FromID  string    `json:"from_id,omitempty"`
	From    string    `json:"from,omitempty"`
	Data    string    `json:"data,omitempty"` // the query, or what a requester wrote
	QueryID string    `json:"query_id,omitempty"`
	At      time.Time `json:"at"`
	// Once tells two events of one kind, chat and person apart, so that each is
	// stored once.
	Once string `json:"-"`
}

// KeepEvent stores an event.
func (s *Store) KeepEvent(ctx context.Context, a engine.Account, e Event) error {
	return s.Apply(ctx, a, []Item{{Event: &e}})
}

func (s *Store) event(ctx context.Context, tx *sql.Tx, a engine.Account, e Event) error {
	if e.At.IsZero() {
		e.At = s.now()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO bot_event (tenant, account, kind, chat, from_id, from_name, data, query_id, at, once)
		VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		a.Tenant, a.User, e.Kind, e.Chat, e.FromID, e.From, e.Data, e.QueryID, e.At.Unix(), e.Once)
	return err
}

// Events returns the events after an id, oldest first, waiting up to wait
// for one.
func (s *Store) Events(ctx context.Context, a engine.Account, after int, wait time.Duration) ([]Event, error) {
	deadline := time.Now().Add(wait)
	seen, stop := s.Hub.Subscribe(Key(a, ""))
	defer stop()
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT id, kind, chat, from_id, from_name, data, query_id, at FROM bot_event
			WHERE tenant = ? AND account = ? AND id > ? ORDER BY id LIMIT 100`, a.Tenant, a.User, after)
		if err != nil {
			return nil, err
		}
		out := []Event{}
		for rows.Next() {
			var e Event
			var at int64
			if err := rows.Scan(&e.ID, &e.Kind, &e.Chat, &e.FromID, &e.From, &e.Data, &e.QueryID, &at); err != nil {
				rows.Close()
				return nil, err
			}
			e.At = time.Unix(at, 0).UTC()
			out = append(out, e)
		}
		rows.Close()
		if len(out) > 0 || !time.Now().Before(deadline) {
			return out, nil
		}
		var werr error
		if seen, werr = s.Hub.Wait(ctx, Key(a, ""), seen, time.Until(deadline)); werr != nil {
			return out, engine.WaitOver(ctx)
		}
	}
}

// InlineQuery returns the inline query with an id, if the bot got one.
func (s *Store) InlineQuery(ctx context.Context, a engine.Account, queryID string) (Event, bool, error) {
	e := Event{Kind: "inline_query", QueryID: queryID}
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT id, from_id, from_name, data, at FROM bot_event
		WHERE tenant = ? AND account = ? AND kind = ? AND query_id = ?`, a.Tenant, a.User, e.Kind, queryID).
		Scan(&e.ID, &e.FromID, &e.From, &e.Data, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, nil
	}
	e.At = time.Unix(at, 0).UTC()
	return e, err == nil, err
}
