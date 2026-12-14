package app

import (
	"context"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// Telegram's limits for a message made of blocks.
const (
	maxTableColumns = 20
	maxTableRows    = 480 // of 500 blocks, rows and tables together
	maxTableText    = 32768
)

// TablesRequest is one message made of tables.
type TablesRequest struct {
	Tables         []engine.Table `json:"tables"`
	ReplyTo        int            `json:"reply_to,omitempty"`
	SendAt         time.Time      `json:"send_at,omitzero"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
}

func checkTables(tables []engine.Table) error {
	if len(tables) == 0 {
		return bad("tables", "lists at least one table")
	}
	rows, text := 0, 0
	for _, t := range tables {
		if len(t.Columns) == 0 || len(t.Columns) > maxTableColumns || len(t.Rows) == 0 {
			return bad("tables", "have 1 to %d columns and at least one row each", maxTableColumns)
		}
		text += units(t.Title)
		for _, r := range append([][]string{t.Columns}, t.Rows...) {
			if len(r) != len(t.Columns) {
				return bad("tables", "have one cell for each column in every row")
			}
			for _, cell := range r {
				text += units(cell)
			}
			rows++
		}
	}
	if rows > maxTableRows || text > maxTableText {
		return bad("tables", "have at most %d rows and %d characters in one message; send the rest in another", maxTableRows, maxTableText)
	}
	return nil
}

// TablesSend sends tables to a chat of the send list as one message,
// journaled like any send.
func (s *Service) TablesSend(ctx context.Context, g policy.Grant, account, chat string, in TablesRequest) (res ActionResult, err error) {
	c, err := s.enter("table send", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "tables", len(in.Tables), "action", res.ActionID, "sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if err := checkTables(in.Tables); err != nil {
		return ActionResult{}, err
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	o, err := s.later(ctx, g, c.a, chat, in.SendAt, in.ReplyTo, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	c.on(nil, in.ReplyTo)
	request := in
	request.IdempotencyKey = ""
	c.entry, c.sendAt = entry{"table", in.IdempotencyKey, request}, in.SendAt
	parked, err := s.gate(ctx, c, in, shown(in))
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	return s.journaled(ctx, c, write{result: ActionResult{ScheduledFor: in.SendAt},
		send: func(ctx context.Context, id int64, _ message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				sent.MessageID, err = s.Chats.SendTables(ctx, c.a, chat, id, in.Tables, o)
				return sentNow(in.SendAt, sent.MessageID), err
			})
		}})
}
