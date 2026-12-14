package app

import (
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// NamesClockForTest sets the clock that the remembered names go by.
func (s *Service) NamesClockForTest(now func() time.Time) { s.aliases.now = now }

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

// LinkFactsForTest is what a card says of links and buttons.
func LinkFactsForTest(links []engine.TextLink, buttons [][]engine.OutButton) string {
	return linkFacts(links, outButtons(buttons))
}

// TimeForTest is how long an approved file of a size may take, or a write
// without one when size is negative.
func TimeForTest(size int64) time.Duration {
	if size < 0 {
		return timeFor(heldWrite{})
	}
	return timeFor(heldWrite{Files: []fileMark{{Size: size}}})
}

// SetBesideTime changes how long the sweep waits for an approved write.
func SetBesideTime(d time.Duration) (restore func()) {
	old := besideTime
	besideTime = d
	return func() { besideTime = old }
}

// SetClientTime changes how long a client's call waits for what it approved.
func SetClientTime(d time.Duration) (restore func()) {
	old := clientTime
	clientTime = d
	return func() { clientTime = old }
}
