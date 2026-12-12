package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

// ScopeSend allows sending text to the chats on the grant's SendTo list.
const ScopeSend = "send"

// ChatSendRequest is text for a chat.
type ChatSendRequest struct {
	Text string `json:"text"`
	// ReplyTo, when set, is the message this one answers.
	ReplyTo int `json:"reply_to,omitempty"`
	// SendAt, when set, leaves the message for Telegram to send then.
	SendAt         time.Time `json:"send_at,omitzero"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	// Buttons, for a bot account, go under the message.
	Buttons [][]engine.OutButton `json:"buttons,omitempty"`
	// Format is how Text is written: plain (the default), markdown or html.
	// A text longer than one message goes out in parts.
	Format string `json:"format,omitempty"`
	// SendAs, when set, is a channel of the account's to send as.
	SendAs string `json:"send_as,omitempty"`
}

func (g Grant) sendable(chat string) bool {
	for _, c := range g.SendTo {
		if c == chat {
			return true
		}
	}
	return false
}

// ChatSend sends one message to a chat of the list. It is journaled before
// it goes out and goes out under the journal's identifier, so a repeated
// key, or a retry after a lost answer, never sends a second copy.
func (s *Service) ChatSend(ctx context.Context, g Grant, account, chat string, in ChatSendRequest) (res ActionResult, err error) {
	c, err := s.enter("chat send", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "reply_to", in.ReplyTo, "action", res.ActionID, "sent", res.MessageID,
			"repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if strings.TrimSpace(in.Text) == "" {
		return ActionResult{}, bad("text", "is required")
	}
	parts, err := formatted(in.Text, in.Format)
	if err != nil {
		return ActionResult{}, err
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	if err := s.checkButtons(c.a, in.Buttons); err != nil {
		return ActionResult{}, err
	}
	if s.Bots[c.a] && !in.SendAt.IsZero() {
		return ActionResult{}, bad("send_at", "a bot cannot schedule messages")
	}
	o, err := s.later(ctx, g, c.a, chat, in.SendAt, in.ReplyTo, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	if in.SendAs != "" {
		if s.Bots[c.a] || !strings.HasPrefix(in.SendAs, "channel:") || !chatID.MatchString(in.SendAs) {
			return ActionResult{}, bad("send_as", "is one of the account's channels, such as channel:123")
		}
		o.SendAs = in.SendAs
	}
	preview := messageFacts(in) + strings.Join(func() []string {
		var out []string
		for _, p := range parts {
			out = append(out, p.Text)
		}
		return out
	}(), "\n\n")
	c.on(nil, in.ReplyTo)
	parked, err := s.gate(ctx, c, in, preview)
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	request := struct {
		Text    string
		ReplyTo int                  `json:",omitempty"`
		SendAt  time.Time            `json:",omitzero"`
		Buttons [][]engine.OutButton `json:",omitempty"`
		Format  string               `json:",omitempty"`
		SendAs  string               `json:",omitempty"`
	}{in.Text, in.ReplyTo, in.SendAt, in.Buttons, in.Format, in.SendAs}
	return s.journaled(ctx, c, "message", in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		// The parts go out one after another under identifiers derived from
		// the journal's, so a retry finds the parts already sent.
		var ids []int
		for i, part := range parts {
			// What was checked holds for every part; the first answers the
			// message replied to, and the last carries the buttons.
			po := o
			po.Entities = part.Entities
			if i > 0 {
				po.ReplyTo = 0
			}
			if i == len(parts)-1 {
				po.Buttons = in.Buttons
			}
			if err := s.nextPart(ctx, ids, len(parts)); err != nil {
				return partial(ids, len(parts)), err
			}
			msgID := 0
			err := s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				msgID, err = s.writer(c.a).SendTo(ctx, c.a, chat, id+int64(i), part.Text, po)
				return sentNow(in.SendAt, msgID), err
			})
			switch {
			case errors.Is(err, engine.ErrDuplicateSend) && i > 0:
				msgID = 0 // sent by an earlier attempt
			case err != nil:
				return ActionResult{MessageID: first(ids), MessageIDs: partsSent(ids, len(parts))}, err
			}
			ids = append(ids, msgID)
		}
		return ActionResult{MessageID: first(ids), MessageIDs: partsSent(ids, len(parts)), ScheduledFor: in.SendAt}, nil
	})
}

// messageFacts says, a line each, what the owner has to know of a message
// besides its text. They go before the text: a long one is cut off.
func messageFacts(in ChatSendRequest) string {
	facts := ""
	add := func(format string, args ...any) { facts += "[" + fmt.Sprintf(format, args...) + "]\n" }
	if in.ReplyTo != 0 {
		add("answers message %d", in.ReplyTo)
	}
	if !in.SendAt.IsZero() {
		add("to be sent %s", showValue(in.SendAt))
	}
	for _, row := range in.Buttons {
		for _, b := range row {
			if b.URL != "" {
				add("the button %q opens %s", cut(b.Text, maxButtonText), cut(b.URL, 200))
			}
		}
	}
	if in.SendAs != "" {
		add("as %s", in.SendAs)
	}
	if len(in.Buttons) > 0 {
		add("with buttons")
	}
	return facts
}

// maxParts is how many messages one long text may become.
const maxParts = 10

// formatted reads a text in its format and cuts it into messages.
func formatted(text, mode string) ([]format.Part, error) {
	plain, ents, err := format.Parse(mode, text)
	if err != nil {
		return nil, bad("text", "%s", strings.TrimPrefix(err.Error(), "format: "))
	}
	if strings.TrimSpace(plain) == "" {
		return nil, bad("text", "has nothing to send once formatted")
	}
	parts := format.Split(plain, ents, maxBotText)
	if len(parts) > maxParts {
		return nil, bad("text", "is longer than %d messages of %d characters", maxParts, maxBotText)
	}
	return parts, nil
}

func first(ids []int) int {
	if len(ids) == 0 {
		return 0
	}
	return ids[0]
}

// nextPart looks again whether the access stands before a part that is not the
// first, which deliver looked at.
func (s *Service) nextPart(ctx context.Context, sent []int, total int) error {
	if len(sent) == 0 {
		return nil
	}
	if err := s.stillAsked(ctx); err != nil {
		return &PartlySent{Sent: sent, Total: total, Err: err}
	}
	return nil
}

// partial is the result of a text that was stopped after some of its parts.
func partial(sent []int, total int) ActionResult {
	return ActionResult{MessageID: first(sent), MessageIDs: partsSent(sent, total), Parts: total}
}

// partsSent lists the ids of a send that went out in several parts.
func partsSent(ids []int, parts int) []int {
	if parts < 2 {
		return nil
	}
	return ids
}

// FormatPreview shows what a text becomes: its parts as they would be sent,
// with their formatting. Nothing is sent.
func (s *Service) FormatPreview(text, mode string) ([]format.Part, error) {
	if strings.TrimSpace(text) == "" {
		return nil, bad("text", "is required")
	}
	return formatted(text, mode)
}
