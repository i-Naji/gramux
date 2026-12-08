package fake

import (
	"context"

	"github.com/i-Naji/gramux/internal/engine"
)

// SelfID is every fixture account's own user: its chat is the account's
// Saved Messages.
const SelfID = "user:500"

// SelfChat implements engine.Self.
func (e *Engine) SelfChat(_ context.Context, a engine.Account) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "self"); err != nil {
		return "", err
	}
	return SelfID, nil
}
