package app

import "github.com/i-Naji/gramux/internal/engine"

// AlertMatchForTest says why a message matches a rule, or "".
func AlertMatchForTest(r AlertRule, chat string, m engine.ChatMessage) string {
	return r.match(chat, m)
}
