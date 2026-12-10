package app

import (
	"context"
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
	// FilesDir is where downloads go and sent files come from. A file may
	// be as large as Telegram allows the account, and at most MaxFile
	// bytes when that is set.
	FilesDir string
	MaxFile  int64
	// Log receives one line for every call that reads or changes a chat or
	// a membership, and the failures a caller is not shown. It may be nil.
	Log *slog.Logger
	// ExportTime is how long one export of a chat may read; 0 means 40 s.
	ExportTime time.Duration
	// Pause waits between two looks at a chat. Tests replace it.
	Pause func(ctx context.Context, d time.Duration) error
	// AnswerGrace is how long a press waits for the bot's answer before it
	// starts watching the chat instead. Zero means two seconds.
	AnswerGrace time.Duration

	// doing holds the chats ShowDoing is at work in.
	doing sync.Map
	// aliases holds the chats "me" and "@username" resolved to: see ResolveChat.
	aliases sync.Map
	// folders holds what "folder:Title" on grants stood for: see
	// ResolveFolders.
	folders sync.Map
}
