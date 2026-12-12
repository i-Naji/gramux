package app

import (
	"context"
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
	fields := in
	fields.IdempotencyKey = ""
	return s.journaled(ctx, c, write{kind: "message", key: in.IdempotencyKey, fields: fields, texts: messages(parts, o, in.Buttons),
		result: ActionResult{ScheduledFor: in.SendAt}, send: func(ctx context.Context, id int64, m message) (sent ActionResult, err error) {
			return sent, s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
				sent.MessageID, err = s.writer(c.a).SendTo(ctx, c.a, chat, id, m.Text, m.Options)
				return sentNow(in.SendAt, sent.MessageID), err
			})
		}})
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
