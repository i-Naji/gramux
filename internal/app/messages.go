package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/policy"
)

// MaxMessageIDs is the most messages one deletion or forward names.
const MaxMessageIDs = 20

// EditRequest is a message's new text.
type EditRequest struct {
	Text string `json:"text"`
	// Format is how Text is written: plain, markdown or html.
	Format string `json:"format,omitempty"`
	// Buttons, for a bot account, replace the buttons under the message.
	// Telegram drops buttons an edit leaves out: give them again to keep
	// them.
	Buttons [][]engine.OutButton `json:"buttons,omitempty"`
}

// DeleteRequest names messages to delete.
type DeleteRequest struct {
	IDs []int `json:"message_ids"`
}

// ForwardRequest names messages of a chat on the read list to forward.
type ForwardRequest struct {
	From string `json:"from"`
	IDs  []int  `json:"message_ids"`
	// Copy sends them as new messages, without "forwarded from".
	Copy           bool   `json:"copy,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// ReactRequest is a reaction; empty takes the account's reaction away.
type ReactRequest struct {
	Emoji string `json:"emoji"`
}

// Changed is what was done to messages: edited, deleted, reacted or
// unreacted.
type Changed struct {
	Chat string `json:"chat"`
	// State is pending_approval while the change waits for the owner; then
	// nothing is done yet.
	State      string `json:"state,omitempty"`
	Done       string `json:"done,omitempty"`
	MessageIDs []int  `json:"message_ids"`
	// SentIDs are the numbers scheduled messages have once sent.
	SentIDs []int  `json:"sent_ids,omitempty"`
	Emoji   string `json:"emoji,omitempty"`
	// ApprovalID, with State pending_approval, is the owner's approval the
	// change waits for until Expires.
	ApprovalID string    `json:"approval_id,omitempty"`
	Expires    time.Time `json:"expires_at,omitzero"`
}

// messageIDs checks a list of message IDs.
func messageIDs(ids []int) error {
	if len(ids) == 0 || len(ids) > MaxMessageIDs {
		return bad("message_ids", "lists 1 to %d messages", MaxMessageIDs)
	}
	seen := map[int]bool{}
	for _, id := range ids {
		if id <= 0 || id > math.MaxInt32 || seen[id] {
			return bad("message_ids", "lists each message once, by its id")
		}
		seen[id] = true
	}
	return nil
}

// ChatEdit replaces the text of one of the account's own messages in a chat
// of the send list.
func (s *Service) ChatEdit(ctx context.Context, g policy.Grant, account, chat string, msgID int, in EditRequest) (res Changed, err error) {
	c, err := s.enter("chat edit", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID) }()
	if err != nil {
		return Changed{}, err
	}
	switch {
	case msgID <= 0:
		return Changed{}, bad("message_id", "is required")
	case strings.TrimSpace(in.Text) == "":
		return Changed{}, bad("text", "is required")
	}
	plain, ents, perr := format.Parse(in.Format, in.Text)
	switch {
	case perr != nil:
		return Changed{}, bad("text", "%s", strings.TrimPrefix(perr.Error(), "format: "))
	case units(plain) > maxBotText:
		return Changed{}, bad("text", "is longer than Telegram's limit of %d once formatted; an edit cannot be split", maxBotText)
	}
	if err := s.checkButtons(a, in.Buttons); err != nil {
		return Changed{}, err
	}
	c.on([]int{msgID}, 0)
	parked, err := s.gate(ctx, c, editFields{msgID, in}, fmt.Sprintf("message %d becomes:\n%s%s", msgID, messageFacts(ChatSendRequest{Buttons: in.Buttons}, linksIn(format.Part{Text: plain, Entities: ents})), textLines(plain)))
	if err != nil || parked != nil {
		return parkedChange(c, []int{msgID}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		switch fe, canFormat := s.Chats.(formattedEditor); {
		case s.Bots[a] && s.BotWriter != nil:
			return nil, s.BotWriter.BotEdit(ctx, a, chat, msgID, plain, ents, in.Buttons)
		case len(ents) > 0 && canFormat:
			return nil, fe.EditFormatted(ctx, a, chat, msgID, plain, ents)
		case len(ents) > 0:
			return nil, ErrUnsupported
		}
		return nil, s.Chats.EditMessage(ctx, a, chat, msgID, plain)
	}); err != nil {
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: "edited", MessageIDs: []int{msgID}}, nil
}

// ChatDelete deletes the account's own messages, for everyone, in a chat of
// the send list. If any of them is not the account's, nothing is deleted.
func (s *Service) ChatDelete(ctx context.Context, g policy.Grant, account, chat string, in DeleteRequest) (res Changed, err error) {
	c, err := s.enter("chat delete", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "messages", in.IDs) }()
	if err != nil {
		return Changed{}, err
	}
	if err := messageIDs(in.IDs); err != nil {
		return Changed{}, err
	}
	c.on(in.IDs, 0)
	parked, err := s.gate(ctx, c, in, fmt.Sprintf("delete messages %v for everyone", in.IDs))
	if err != nil || parked != nil {
		return parkedChange(c, in.IDs, parked), err
	}
	release, err := s.spend(ctx, c.g, a, caps.Delete, chat, len(in.IDs), "")
	if err != nil {
		return Changed{}, err
	}
	if err := s.stillAsked(ctx); err != nil {
		release()
		return Changed{}, err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.writer(a).DeleteMessages(ctx, a, chat, in.IDs)
	}); err != nil {
		if notApplied(err) {
			release()
		}
		return Changed{}, err
	}
	return Changed{Chat: chat, Done: "deleted", MessageIDs: in.IDs}, nil
}

// ChatReact sets or takes away the account's reaction to a message in a
// chat of the send list.
func (s *Service) ChatReact(ctx context.Context, g policy.Grant, account, chat string, msgID int, in ReactRequest) (res Changed, err error) {
	c, err := s.enter("chat react", g, account, chat)
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID) }()
	if err != nil {
		return Changed{}, err
	}
	switch {
	case msgID <= 0:
		return Changed{}, bad("message_id", "is required")
	case len(in.Emoji) > 32 || strings.TrimSpace(in.Emoji) != in.Emoji:
		return Changed{}, bad("emoji", "is one emoji, or empty to take the reaction away")
	}
	c.on([]int{msgID}, 0)
	parked, err := s.gate(ctx, c, reactFields{msgID, in}, fmt.Sprintf("react %q to message %d", in.Emoji, msgID))
	if err != nil || parked != nil {
		return parkedChange(c, []int{msgID}, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.writer(a).React(ctx, a, chat, msgID, in.Emoji)
	}); err != nil {
		return Changed{}, err
	}
	done := "reacted"
	if in.Emoji == "" {
		done = "unreacted"
	}
	return Changed{Chat: chat, Done: done, MessageIDs: []int{msgID}, Emoji: in.Emoji}, nil
}

// ChatForward forwards messages of a chat on the read list to a chat on the
// send list. It is journaled before it goes out, under one identifier per
// message, so a repeated key, or a retry after a lost answer, never
// forwards a second copy.
func (s *Service) ChatForward(ctx context.Context, g policy.Grant, account, to string, in ForwardRequest) (res ActionResult, err error) {
	c, err := s.enter("chat forward", g, account, to)
	g = c.g
	defer func() {
		c.done(err, "from", in.From, "chat", to, "messages", len(in.IDs), "action", res.ActionID,
			"repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if !chatID.MatchString(in.From) {
		return ActionResult{}, bad("from", "is an id from the chat list, such as user:123")
	}
	if err := messageIDs(in.IDs); err != nil {
		return ActionResult{}, err
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	if !g.Can(policy.ScopeRead) || !g.Readable(in.From) {
		return ActionResult{}, policy.ErrForbidden
	}
	copier, ok := s.Chats.(engine.Copier)
	if in.Copy && !ok {
		return ActionResult{}, ErrUnsupported
	}
	c.on(nil, 0)
	c.touched = append(c.touched, touched{in.From, in.IDs, 0})
	request := in
	request.IdempotencyKey = ""
	c.entry = entry{"forward", in.IdempotencyKey, request}
	fields, preview := forwardFields{ForwardRequest: in}, shown(in)
	if held, err := s.goesByOwner(ctx, c); err != nil {
		return ActionResult{}, err
	} else if held {
		// What is passed on is someone's message, which they can change. The
		// owner sees it, and it goes only as they saw it.
		var said string
		if fields.Messages, said, err = s.sources(ctx, c.a, in.From, in.IDs); err != nil {
			if _, carrying := approvedFrom(ctx); carrying && errors.Is(err, engine.ErrNotFound) {
				err = errChanged
			}
			return ActionResult{}, err
		}
		preview += "\n" + said
	}
	parked, err := s.gate(ctx, c, fields, preview)
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	same := func(ctx context.Context) error {
		now, _, err := s.sources(ctx, c.a, in.From, in.IDs)
		if errors.Is(err, engine.ErrNotFound) || err == nil && !slices.Equal(now, fields.Messages) {
			return errChanged
		}
		if err != nil {
			return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return s.stillAsked(ctx)
	}
	return s.journaled(ctx, c, write{
		send: func(ctx context.Context, id int64, _ message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				if fields.Messages != nil {
					// A paced adapter checks after its own waits, on every attempt.
					if paced, ok := s.Chats.(interface {
						BeforeForward(context.Context, func(context.Context) error) context.Context
					}); ok {
						ctx = paced.BeforeForward(ctx, same)
					} else if err := same(ctx); err != nil {
						return nil, err
					}
				}
				if in.Copy {
					sent.MessageIDs, err = copier.Copy(ctx, c.a, in.From, in.IDs, to, id)
				} else {
					sent.MessageIDs, err = s.Chats.Forward(ctx, c.a, in.From, in.IDs, to, id)
				}
				return sent.MessageIDs, err
			})
		}})
}

// formattedEditor is an engine that edits with formatting.
type formattedEditor interface {
	EditFormatted(ctx context.Context, a engine.Account, chatID string, msgID int, text string, ents []format.Entity) error
}

// parkedChange is what a change waiting for approval answers.
func parkedChange(c *call, ids []int, p *Parked) Changed {
	if p == nil {
		return Changed{}
	}
	return Changed{Chat: c.target, State: PendingApproval, MessageIDs: ids, ApprovalID: p.ID, Expires: p.Expires}
}

// parkedAction is what a send or a press waiting for approval answers.
func parkedAction(c *call, p *Parked) ActionResult {
	if p == nil {
		return ActionResult{}
	}
	return ActionResult{State: PendingApproval, Bot: c.bot, Chat: c.target, ApprovalID: p.ID, Expires: p.Expires}
}
