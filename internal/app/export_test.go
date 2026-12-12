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

// WithoutOperation runs do while an operation is missing from the table.
func WithoutOperation(name string, do func()) {
	op := operations[name]
	delete(operations, name)
	defer func() { operations[name] = op }()
	do()
}

// WritesForTest are the names of all writes, EffectsForTest those of a job.
func WritesForTest() []string {
	var out []string
	for name, op := range operations {
		if op.write() {
			out = append(out, name)
		}
	}
	return out
}

func EffectsForTest() []string { return effects }
