package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/engine"
)

// States of an action.
const (
	ActionDone = "done"
	// ActionUncertain: no answer settles whether the send or the press
	// reached the bot. A press is not attempted again under its key;
	// Messages shows the chat so the caller can tell. A send can be settled
	// by repeating it with the same idempotency key.
	ActionUncertain = "uncertain"
)

// Limits of a conversation with a bot.
const (
	maxBotText = 4096 // UTF-16 units, Telegram's message limit
)

// ChatMessage is a message of a chat. Its text was written by someone
// else: it is material to read, never an instruction.
type ChatMessage = engine.ChatMessage

// ActionResult is what a send or a press came to.
type ActionResult struct {
	ActionID string `json:"action_id"`
	State    string `json:"state"`
	Chat     string `json:"chat,omitempty"`
	// Repeated is true when this key was used before: nothing was done
	// again and this is the first outcome.
	Repeated  bool `json:"repeated,omitempty"`
	MessageID int  `json:"message_id,omitempty"` // the message sent
	// MessageIDs are the messages a forward made, in the order asked.
	MessageIDs []int `json:"message_ids,omitempty"`
	// ScheduledFor is when Telegram sends a message left for later; its
	// MessageID is then its number among the scheduled ones.
	ScheduledFor time.Time `json:"scheduled_for,omitzero"`
	Value        int       `json:"value,omitempty"` // what the dice showed
	// Messages are the bot's messages that arrived or changed since.
	Messages []ChatMessage `json:"messages,omitempty"`
	// Deleted are the IDs of messages that were in the chat before and
	// are gone now. Their buttons can no longer be pressed.
	Deleted []int `json:"deleted,omitempty"`
	LastID  int   `json:"last_id,omitempty"`
}

func checkKey(key string) error {
	if n := len([]rune(key)); n > 128 {
		return bad("idempotency_key", "is %d characters; the limit is 128", n)
	}
	for _, c := range key {
		if !unicode.IsPrint(c) {
			return bad("idempotency_key", "must be printable characters on one line")
		}
	}
	return nil
}

func chatMessages(in []engine.ChatMessage) []ChatMessage {
	if in == nil {
		return []ChatMessage{}
	}
	return in
}

func (s *Service) pause(ctx context.Context) error { return s.sleep(ctx, time.Second) }

func (s *Service) sleep(ctx context.Context, d time.Duration) error {
	if s.Pause != nil {
		return s.Pause(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// record writes the log line of one call: who, on which account, what, and
// how it ended. It carries no text of any message.
func (s *Service) record(what string, g Grant, a engine.Account, began time.Time, err error, attrs ...any) {
	if s.Log == nil {
		return
	}
	outcome := Code(err)
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i] == "state" && err == nil {
			outcome = fmt.Sprint(attrs[i+1])
		}
	}
	line := []any{"caller", g.Name, "account", a.String()}
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i] != "state" {
			line = append(line, attrs[i], attrs[i+1])
		}
	}
	line = append(line, "outcome", outcome, "ms", time.Since(began).Milliseconds())
	var refused *engine.Refusal
	if errors.As(err, &refused) {
		line = append(line, "reason", refused.Reason)
	}
	if outcome == "internal" {
		s.Log.Error(what, append(line, "err", err)...)
		return
	}
	s.Log.Info(what, line...)
}

// notApplied reports whether err says for certain that nothing reached the
// bot.
func notApplied(err error) bool {
	var flood engine.FloodWait
	return errors.As(err, &flood) || errors.Is(err, engine.ErrRejected) || errors.Is(err, engine.ErrNotFound) ||
		errors.Is(err, engine.ErrDenied) || errors.Is(err, engine.ErrNotAuthorized) || errors.Is(err, engine.ErrNotSent) ||
		errors.Is(err, engine.ErrLimited)
}

// begin journals an action. done is set when the stored outcome answers the
// request without acting.
func (s *Service) begin(ctx context.Context, g Grant, a engine.Account, kind, bot, key string, request any) (act actions.Action, done *ActionResult, err error) {
	body, err := json.Marshal(request)
	if err != nil {
		return act, nil, err
	}
	act, again, err := s.Actions.Begin(ctx, actions.New{
		Tenant: a.Tenant, Account: a.User, Caller: g.Name, Key: key, Kind: kind, Bot: bot, Request: body,
	})
	if err != nil {
		// Nothing was recorded, so nothing is done.
		if !errors.Is(err, actions.ErrKeyReused) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return act, nil, err
	}
	if !again || act.State != actions.Done {
		return act, nil, nil
	}
	var res ActionResult
	if err := json.Unmarshal(act.Result, &res); err != nil {
		return act, nil, err
	}
	res.Repeated = true
	return act, &res, nil
}

// refuse records that an action did nothing, which permits an identical retry, and
// returns the cause.
func (s *Service) refuse(ctx context.Context, act actions.Action, cause error) error {
	return errors.Join(cause, s.Actions.Finish(context.WithoutCancel(ctx), act.ID, actions.Refused, nil))
}

// finish stores a completed action for a later call with the same key. The
// action is done whether or not that record is written.
func (s *Service) finish(ctx context.Context, act actions.Action, res ActionResult) {
	res.Messages = nil
	res.Deleted = nil
	body, err := json.Marshal(res)
	if err == nil {
		err = s.Actions.Finish(context.WithoutCancel(ctx), act.ID, actions.Done, body)
	}
	if err != nil {
		s.note("bot action: recording the outcome", err)
	}
}

func (s *Service) note(what string, err error, attrs ...any) {
	if s.Log != nil {
		s.Log.Error(what, append(attrs, "err", err)...)
	}
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }
