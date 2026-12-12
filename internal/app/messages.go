package app

import (
	"context"
	"fmt"
	"github.com/i-Naji/gramux/internal/caps"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

// ScopeDelete allows deleting the account's own messages, for everyone, in
// the chats on the grant's SendTo list. A deletion cannot be undone.
const ScopeDelete = "delete"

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
	Chat       string `json:"chat"`
	Done       string `json:"done"`
	MessageIDs []int  `json:"message_ids"`
	// SentIDs are the numbers scheduled messages have once sent.
	SentIDs []int  `json:"sent_ids,omitempty"`
	Emoji   string `json:"emoji,omitempty"`
	// ApprovalID, with Done pending_approval, is the owner's approval the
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
		if id <= 0 || seen[id] {
			return bad("message_ids", "lists each message once, by its id")
		}
		seen[id] = true
	}
	return nil
}

// ChatEdit replaces the text of one of the account's own messages in a chat
// of the send list.
func (s *Service) ChatEdit(ctx context.Context, g Grant, account, chat string, msgID int, in EditRequest) (res Changed, err error) {
	c, err := s.enter("chat edit", g, account, sending(ScopeSend, chat))
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID) }()
	if err != nil {
		return Changed{}, err
	}
	if err := s.reserved(ctx, a, chat, []int{msgID}, 0); err != nil {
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
	payload := struct {
		Message int
		Edit    EditRequest
	}{msgID, in}
	if parked, err := s.park(ctx, c.g, a, "edit", chat, payload, fmt.Sprintf("message %d becomes:\n%s", msgID, plain)); err != nil || parked != nil {
		return parkedChange(chat, []int{msgID}, parked), err
	}
	if err := s.stillAsked(ctx); err != nil {
		return Changed{}, err
	}
	if err := s.inChat(ctx, a, chat, []int{msgID}, 0, func(ctx context.Context) ([]int, error) {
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
func (s *Service) ChatDelete(ctx context.Context, g Grant, account, chat string, in DeleteRequest) (res Changed, err error) {
	c, err := s.enter("chat delete", g, account, sending(ScopeDelete, chat))
	a := c.a
	defer func() { c.done(err, "chat", chat, "messages", in.IDs) }()
	if err != nil {
		return Changed{}, err
	}
	if err := s.reserved(ctx, a, chat, in.IDs, 0); err != nil {
		return Changed{}, err
	}
	if err := messageIDs(in.IDs); err != nil {
		return Changed{}, err
	}
	if parked, err := s.park(ctx, c.g, a, "delete", chat, in, fmt.Sprintf("delete messages %v for everyone", in.IDs)); err != nil || parked != nil {
		return parkedChange(chat, in.IDs, parked), err
	}
	release, err := s.spend(ctx, c.g, a, caps.Delete, chat, len(in.IDs))
	if err != nil {
		return Changed{}, err
	}
	if err := s.stillAsked(ctx); err != nil {
		release()
		return Changed{}, err
	}
	if err := s.inChat(ctx, a, chat, in.IDs, 0, func(ctx context.Context) ([]int, error) {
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
func (s *Service) ChatReact(ctx context.Context, g Grant, account, chat string, msgID int, in ReactRequest) (res Changed, err error) {
	c, err := s.enter("chat react", g, account, sending(ScopeSend, chat))
	a := c.a
	defer func() { c.done(err, "chat", chat, "message", msgID) }()
	if err != nil {
		return Changed{}, err
	}
	if err := s.reserved(ctx, a, chat, []int{msgID}, 0); err != nil {
		return Changed{}, err
	}
	switch {
	case msgID <= 0:
		return Changed{}, bad("message_id", "is required")
	case len(in.Emoji) > 32 || strings.TrimSpace(in.Emoji) != in.Emoji:
		return Changed{}, bad("emoji", "is one emoji, or empty to take the reaction away")
	}
	payload := struct {
		Message int
		React   ReactRequest
	}{msgID, in}
	if parked, err := s.park(ctx, c.g, a, "react", chat, payload, fmt.Sprintf("react %q to message %d", in.Emoji, msgID)); err != nil || parked != nil {
		return parkedChange(chat, []int{msgID}, parked), err
	}
	if err := s.stillAsked(ctx); err != nil {
		return Changed{}, err
	}
	if err := s.inChat(ctx, a, chat, []int{msgID}, 0, func(ctx context.Context) ([]int, error) {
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
func (s *Service) ChatForward(ctx context.Context, g Grant, account, to string, in ForwardRequest) (res ActionResult, err error) {
	c, err := s.enter("chat forward", g, account, sending(ScopeSend, to))
	g = c.g
	defer func() {
		c.done(err, "from", in.From, "chat", to, "messages", len(in.IDs), "action", res.ActionID,
			"repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if err := s.reserved(ctx, c.a, to, nil, 0); err != nil {
		return ActionResult{}, err
	}
	if err := s.reserved(ctx, c.a, in.From, in.IDs, 0); err != nil {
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
	if !g.Can(ScopeRead) || !g.readable(in.From) {
		return ActionResult{}, ErrForbidden
	}
	request := struct {
		From string
		IDs  []int
	}{in.From, in.IDs}
	return s.journaled(ctx, g, c.a, "forward", to, in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		var ids []int
		err := s.inChat(ctx, c.a, to, nil, 0, func(ctx context.Context) (_ []int, err error) {
			if !in.Copy {
				ids, err = s.Chats.Forward(ctx, c.a, in.From, in.IDs, to, id)
				return ids, err
			}
			copier, ok := s.Chats.(engine.Copier)
			if !ok {
				return nil, ErrUnsupported
			}
			ids, err = copier.Copy(ctx, c.a, in.From, in.IDs, to, id)
			return ids, err
		})
		return ActionResult{MessageIDs: ids}, err
	})
}

// formattedEditor is an engine that edits with formatting.
type formattedEditor interface {
	EditFormatted(ctx context.Context, a engine.Account, chatID string, msgID int, text string, ents []format.Entity) error
}

// parkedChange is what a change waiting for approval answers.
func parkedChange(chat string, ids []int, p *Parked) Changed {
	if p == nil {
		return Changed{}
	}
	return Changed{Chat: chat, Done: PendingApproval, MessageIDs: ids, ApprovalID: p.ID, Expires: p.Expires}
}
