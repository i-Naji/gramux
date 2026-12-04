package fake

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// ChatHistory implements engine.ChatReader: Alice's chat has six messages,
// the others none.
func (e *Engine) ChatHistory(_ context.Context, a engine.Account, chatID string, q engine.HistoryQuery) ([]engine.ChatMessage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a); err != nil {
		return nil, err
	}
	e.Calls["chat_history"]++
	known := false
	for _, c := range e.chatList() {
		known = known || c.ID == chatID
	}
	if !known {
		return nil, fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	if chatID != "user:501" {
		return []engine.ChatMessage{}, nil
	}
	var out []engine.ChatMessage
	for _, m := range e.alice() {
		if (q.BeforeID == 0 || m.ID < q.BeforeID) && m.ID > q.AfterID && (q.BeforeDate.IsZero() || m.Date.Before(q.BeforeDate)) {
			out = append(out, m)
		}
	}
	if q.Limit > 0 && len(out) > q.Limit {
		if q.AfterID > 0 {
			out = out[:q.Limit]
		} else {
			out = out[len(out)-q.Limit:]
		}
	}
	return out, nil
}

// alice is the chat with Alice: six messages, oldest first.
func (e *Engine) alice() []engine.ChatMessage {
	var out []engine.ChatMessage
	for i := range 6 {
		m := engine.ChatMessage{ID: 7 + i, Date: e.f.Now.Add(time.Duration(i-6) * time.Minute), Text: "message " + strconv.Itoa(i), From: "Alice", FromID: "user:501", FromUsername: "alice"}
		if i == 2 {
			m.Media, m.Text = "photo", ""
		}
		if i == 5 {
			m.Out, m.From, m.FromID, m.FromUsername = true, "", "", ""
		}
		out = append(out, m)
	}
	return out
}
