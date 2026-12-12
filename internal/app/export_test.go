package app

import "github.com/i-Naji/gramux/internal/engine"

// AlertMatchForTest says why a message matches a rule, or "".
func AlertMatchForTest(r AlertRule, chat string, m engine.ChatMessage) string {
	return r.match(chat, m)
}

// ChatAdminOpsForTest are the admin operations that act on a chat.
func ChatAdminOpsForTest() []string {
	var out []string
	for name, op := range adminOps {
		if op.chat {
			out = append(out, name)
		}
	}
	return out
}
