package botstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

const QuestionPrefix = "gmxq:"

type Question struct {
	Bot                            engine.Account
	Owner, Caller, Credential, Key string
	Message                        int
	Expires                        time.Time
	State, Choice, Text            string
	Index                          *int
	At                             time.Time
	Card                           string
	ButtonsOnly                    bool
}

// OpenQuestion records the end once. Polls never extend it or revive a closed card.
func (s *Store) OpenQuestion(ctx context.Context, q Question, options []string, buttonsOnly bool) error {
	raw, err := json.Marshal(options)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO owner_question
 (tenant,account,owner,caller,credential,idem_key,msg_id,expires,buttons_only,options,card)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, q.Bot.Tenant, q.Bot.User, q.Owner, q.Caller, q.Credential, q.Key, q.Message, q.Expires.UnixMilli(), buttonsOnly, string(raw), q.Card)
	return err
}

func (s *Store) Question(ctx context.Context, q Question) (Question, error) {
	var expires, at int64
	var idx int
	err := s.db.QueryRowContext(ctx, `SELECT msg_id,expires,state,answered,choice,CASE WHEN choice>=0 THEN json_extract(options,'$['||choice||']') ELSE '' END,reply FROM owner_question
 WHERE tenant=? AND account=? AND owner=? AND caller=? AND credential=? AND idem_key=?`,
		q.Bot.Tenant, q.Bot.User, q.Owner, q.Caller, q.Credential, q.Key).Scan(&q.Message, &expires, &q.State, &at, &idx, &q.Choice, &q.Text)
	if err != nil {
		return q, err
	}
	q.Expires = time.UnixMilli(expires)
	if q.State == "waiting" && !s.now().Before(q.Expires) {
		q.State = "expired"
	}
	if idx >= 0 {
		q.Index = &idx
	} else {
		q.Choice = ""
	}
	if at != 0 {
		q.At = time.UnixMilli(at).UTC()
	}
	return q, nil
}

func (s *Store) CancelQuestion(ctx context.Context, q Question) error {
	_, err := s.db.ExecContext(ctx, `UPDATE owner_question SET state='cancelled'
 WHERE tenant=? AND account=? AND owner=? AND caller=? AND credential=? AND idem_key=? AND state='waiting' AND expires>?`,
		q.Bot.Tenant, q.Bot.User, q.Owner, q.Caller, q.Credential, q.Key, s.now().UnixMilli())
	if err == nil {
		s.Hub.Notify(Key(q.Bot, q.Owner))
		s.wakeQuestions()
	}
	return err
}

// A single wake-up covers the whole committed batch. The sweep retries
// anything the writer missed.
func (s *Store) wakeQuestions() {
	select {
	case s.QuestionEnded <- struct{}{}:
	default:
	}
}

// Match at ingestion, in the same transaction as the message. A replay or an
// edit must never make an ambiguous answer count after another card closes.
func (s *Store) reply(ctx context.Context, tx *sql.Tx, a engine.Account, m Incoming) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE owner_question SET state='answered',answered=?4,reply=?5
 WHERE tenant=?1 AND account=?2 AND owner=?3 AND state='waiting' AND expires>?4
 AND buttons_only=0 AND msg_id<?6
 AND (msg_id=?7 OR (?7=0 AND 1=(SELECT count(*) FROM owner_question
 WHERE tenant=?1 AND account=?2 AND owner=?3 AND state='waiting' AND expires>?4)))
 AND NOT EXISTS (SELECT 1 FROM bot_message WHERE tenant=?1 AND account=?2 AND chat=?3 AND msg_id=?6)`,
		a.Tenant, a.User, m.Chat, s.now().UnixMilli(), m.Msg.Text, m.Msg.ID, m.Msg.ReplyTo)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) choose(ctx context.Context, tx *sql.Tx, a engine.Account, p *Press) error {
	p.Closed = true
	raw := strings.TrimPrefix(p.Data, QuestionPrefix)
	i, err := strconv.Atoi(raw)
	if err != nil || i < 0 || raw != strconv.Itoa(i) || p.FromID != p.Chat {
		return nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE owner_question SET state='answered',answered=?1,choice=?2
 WHERE tenant=?3 AND account=?4 AND owner=?5 AND msg_id=?6 AND state='waiting' AND expires>?1
 AND json_array_length(options)>?2`, s.now().UnixMilli(), i, a.Tenant, a.User, p.Chat, p.Message)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	p.Closed = n == 0
	if err != nil || p.Closed {
		return err
	}
	return s.press(ctx, tx, "bot_press", a, *p)
}

// EndedQuestions keeps failed edits pending across restarts.
func (s *Store) EndedQuestions(ctx context.Context) ([]Question, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE owner_question SET state='expired' WHERE edited=0 AND state='waiting' AND expires<=?`, s.now().UnixMilli()); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT tenant,account,owner,msg_id,state,answered,reply,buttons_only,card,
 CASE WHEN choice>=0 THEN json_extract(options,'$['||choice||']') ELSE '' END
 FROM owner_question WHERE edited=0 AND state!='waiting' ORDER BY expires LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Question
	for rows.Next() {
		var q Question
		var at int64
		if err := rows.Scan(&q.Bot.Tenant, &q.Bot.User, &q.Owner, &q.Message, &q.State, &at, &q.Text, &q.ButtonsOnly, &q.Card, &q.Choice); err != nil {
			return nil, err
		}
		q.At = time.UnixMilli(at)
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *Store) QuestionEdited(ctx context.Context, q Question) error {
	_, err := s.db.ExecContext(ctx, `UPDATE owner_question SET edited=1,card='' WHERE tenant=? AND account=? AND owner=? AND msg_id=?`, q.Bot.Tenant, q.Bot.User, q.Owner, q.Message)
	return err
}
