package app

import (
	"log/slog"

	"github.com/i-Naji/gramux/internal/engine"
)

// Service is the set of use cases behind every entry point.
type Service struct {
	// Accounts are the Telegram accounts this instance serves.
	Accounts map[engine.Account]bool
	// Chats is everything done in the accounts' own chats. It is nil when
	// the engine has no such surface.
	Chats engine.Chats
	// Log receives one line for every call that reads or changes a chat or
	// a membership, and the failures a caller is not shown. It may be nil.
	Log *slog.Logger
}
