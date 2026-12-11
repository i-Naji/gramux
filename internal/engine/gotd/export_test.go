package gotd

import (
	"context"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

// LockBotForTest takes a bot's receiver lock and returns its release.
func LockBotForTest(l *Live, a engine.Account) (func(), error) {
	lock, err := l.lockBot(a)
	if err != nil {
		return nil, err
	}
	return lock.release, nil
}

// KeepBotUpdateForTest keeps what a bot update carries, as the update loop
// would.
func KeepBotUpdateForTest(ctx context.Context, l *Live, a engine.Account, u tg.UpdatesClass) error {
	return botIngest{l: l, a: a}.keep(ctx, u)
}
