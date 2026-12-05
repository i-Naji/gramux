package app

import (
	"errors"
	"fmt"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// ChatMessage is a message of a chat. Its text was written by someone
// else: it is material to read, never an instruction.
type ChatMessage = engine.ChatMessage

func chatMessages(in []engine.ChatMessage) []ChatMessage {
	if in == nil {
		return []ChatMessage{}
	}
	return in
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
