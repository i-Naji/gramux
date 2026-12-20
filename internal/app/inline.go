package app

import (
	"context"
	"fmt"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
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
// chat, and takes it into the call.
func (s *Service) inline(ctx context.Context, c *call, bot, query string) error {
	if !c.g.Can(policy.ScopeInteract) {
		return policy.ErrForbidden
	}
	name, err := botNamed(c.g, bot)
	c.bot = name
	if err == nil && units(query) > maxInlineQuery {
		err = bad("query", "is longer than Telegram's limit of %d", maxInlineQuery)
	}
	if err == nil && s.Actions == nil {
		err = ErrUnsupported
	}
	if err == nil {
		err = s.botOpen(ctx, c)
	}
	return err
}

// InlineQuery asks a bot of the grant's list what it offers for a query in
// a chat of the send list. The bot learns the query; nothing is sent to the
// chat.
func (s *Service) InlineQuery(ctx context.Context, g policy.Grant, account, chat string, in InlineRequest) (view engine.InlinePage, err error) {
	c, err := s.enter("inline query", g, account, chat)
	defer func() { c.done(err, "chat", chat, "bot", named(c.bot, in.Bot), "results", len(view.Results)) }()
	if err != nil {
		return engine.InlinePage{}, err
	}
	if err := s.inline(ctx, c, in.Bot, in.Query); err != nil {
		return engine.InlinePage{}, err
	}
	if _, err := s.botChat(ctx, c); err != nil {
		return engine.InlinePage{}, err // it would hear from an agent
	}
	return s.Chats.InlineQuery(ctx, c.a, chat, c.bot, in.Query, in.Cursor)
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
func (s *Service) InlineSend(ctx context.Context, g policy.Grant, account, chat string, in InlineSendRequest) (res ActionResult, err error) {
	c, err := s.enter("inline send", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "bot", named(c.bot, in.Bot), "action", res.ActionID, "sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if err := s.inline(ctx, c, in.Bot, in.Query); err != nil {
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
	c.on(nil, in.ReplyTo)
	in.Bot = c.bot
	request := in
	request.IdempotencyKey = ""
	c.entry, c.sendAt = entry{"inline", in.IdempotencyKey, request}, in.SendAt
	fields, text, err := s.inlineChoice(ctx, c, in)
	if err != nil {
		return ActionResult{}, err
	}
	parked, err := s.gate(ctx, c, fields, shown(in)+text)
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	return s.journaled(ctx, c, write{result: ActionResult{ScheduledFor: in.SendAt},
		send: func(ctx context.Context, id int64, _ message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				sent.MessageID, err = s.Chats.SendInline(ctx, c.a, chat, id, c.bot, in.Query, in.ResultID, in.Title, fields.Content, o)
				return sentNow(in.SendAt, sent.MessageID), err
			})
		}})
}

// inlineChoice asks the bot what the chosen result is, for a write that the
// owner decides on: they approve what it would send, and the bot may offer
// something else under the same name by then.
func (s *Service) inlineChoice(ctx context.Context, c *call, in InlineSendRequest) (inlineFields, string, error) {
	fields := inlineFields{InlineSendRequest: in}
	if held, err := s.goesByOwner(ctx, c); err != nil || !held {
		return fields, "", err
	}
	page, err := s.Chats.InlineQuery(ctx, c.a, c.target, c.bot, in.Query, "")
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return fields, "", err
	}
	for _, r := range page.Results {
		if r.ID == in.ResultID && r.Title == in.Title {
			fields.Content = r.Digest
			return fields, "\nwhat the bot offers:\n" + linkFacts(r.Links, r.Buttons) + shown(r), nil
		}
	}
	return fields, "", fmt.Errorf("%w: %s does not offer the result %q titled %q", engine.ErrNotSent, c.bot, in.ResultID, in.Title)
}
