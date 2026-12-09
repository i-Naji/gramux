package app

import (
	"log/slog"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/engine"
)

// Service is the set of use cases behind every entry point.
type Service struct {
	// Accounts are the Telegram accounts this instance serves.
	Accounts map[engine.Account]bool
	Light    map[engine.Account]bool
	Now      func() time.Time
	// Login connects accounts to Telegram. It is nil when the engine has
	// no login of its own.
	Login engine.Login
	// Chats is everything done in the accounts' own chats, bots included,
	// and Actions journals what was sent or pressed. Both are nil when the
	// engine has no such surface.
	Chats   engine.Chats
	Actions *actions.Store
	// Log receives one line for every call that reads or changes a chat or
	// a membership, and the failures a caller is not shown. It may be nil.
	Log *slog.Logger

	// aliases holds the chats "me" and "@username" resolved to: see ResolveChat.
	aliases sync.Map
}
