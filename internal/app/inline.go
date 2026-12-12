package app

import (
	"context"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// maxInlineQuery is Telegram's limit for the text typed after a bot's name.
const maxInlineQuery = 256

// InlineRequest is a query typed after a bot's name in a chat.
type InlineRequest struct {
	Bot    string `json:"bot"`
	Query  string `json:"query"`
	Cursor string `json:"cursor,omitempty"`
}

// inline checks that the grant may use the bot, besides writing to the
// chat, and returns the bot's name.
func (s *Service) inline(ctx context.Context, g Grant, account, bot, query string) (string, error) {
	_, name, err := s.botAccess(ctx, g, account, bot)
	if err == nil && units(query) > maxInlineQuery {
		err = bad("query", "is longer than Telegram's limit of %d", maxInlineQuery)
	}
	return name, err
}

// InlineQuery asks a bot of the grant's list what it offers for a query in
// a chat of the send list. The bot learns the query; nothing is sent to the
// chat.
func (s *Service) InlineQuery(ctx context.Context, g Grant, account, chat string, in InlineRequest) (view engine.InlinePage, err error) {
	c, err := s.enter("inline query", g, account, sending(ScopeSend, chat))
	name := ""
	defer func() { c.done(err, "chat", chat, "bot", named(name, in.Bot), "results", len(view.Results)) }()
	if err != nil {
		return engine.InlinePage{}, err
	}
	if name, err = s.inline(ctx, g, account, in.Bot, in.Query); err != nil {
		return engine.InlinePage{}, err
	}
	return s.Chats.InlineQuery(ctx, c.a, chat, name, in.Query, in.Cursor)
}

// InlineSendRequest is one result of an inline query, to send to the chat.
// Title is the result's, as it was shown: a bot that offers another thing
// under the same id now is caught by it.
type InlineSendRequest struct {
	Bot            string    `json:"bot"`
	Query          string    `json:"query"`
	ResultID       string    `json:"result_id"`
	Title          string    `json:"title,omitempty"`
	ReplyTo        int       `json:"reply_to,omitempty"`
	SendAt         time.Time `json:"send_at,omitzero"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
}

// InlineSend sends it, journaled like any send. A bot's results are good
// for about a minute, so the bot is asked again.
func (s *Service) InlineSend(ctx context.Context, g Grant, account, chat string, in InlineSendRequest) (res ActionResult, err error) {
	c, err := s.enter("inline send", g, account, sending(ScopeSend, chat))
	name := ""
	defer func() {
		c.done(err, "chat", chat, "bot", named(name, in.Bot), "action", res.ActionID, "sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if err := s.reserved(ctx, c.a, chat, nil, in.ReplyTo); err != nil {
		return ActionResult{}, err
	}
	if name, err = s.inline(ctx, g, account, in.Bot, in.Query); err != nil {
		return ActionResult{}, err
	}
	if in.ResultID == "" || len(in.ResultID) > 256 {
		return ActionResult{}, bad("result_id", "is the id of a result of the query")
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	o, err := s.later(ctx, g, c.a, chat, in.SendAt, in.ReplyTo, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	request := in
	request.Bot, request.IdempotencyKey = name, ""
	return s.journaled(ctx, g, c.a, "inline", chat, in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		sent := ActionResult{ScheduledFor: in.SendAt}
		err := s.inChat(ctx, c.a, chat, nil, in.ReplyTo, func(ctx context.Context) (_ []int, err error) {
			sent.MessageID, err = s.Chats.SendInline(ctx, c.a, chat, id, name, in.Query, in.ResultID, in.Title, o)
			return sentNow(in.SendAt, sent.MessageID), err
		})
		return sent, err
	})
}
