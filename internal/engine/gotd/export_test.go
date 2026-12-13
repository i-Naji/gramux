package gotd

import (
	"context"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

// LockBotForTest takes a bot's receiver lock and returns its release.
func LockBotForTest(l *Live, a engine.Account) (func(), error) {
	return l.lockBot(a)
}

// KeepBotUpdateForTest keeps what a bot update carries, as the update loop
// would.
func KeepBotUpdateForTest(ctx context.Context, l *Live, a engine.Account, u tg.UpdatesClass) error {
	return botIngest{l: l, a: a}.keep(ctx, u)
}

// RecordForTest adds to the client's change log what updates carry, as the
// update loop would.
func RecordForTest(c *Client, u *tg.Updates) {
	c.record(context.Background(), u.Updates, index(u.Users, u.Chats))
}

// KeepLoopForTest makes the client take a loop for the running one.
func KeepLoopForTest(c *Client, u *Updates) { c.loop.Store(u) }

// HandleBotUpdateForTest is the whole step of the update loop: an error keeps
// the checkpoint where it is.
func HandleBotUpdateForTest(ctx context.Context, l *Live, a engine.Account, u tg.UpdatesClass) error {
	return botIngest{l: l, a: a, next: telegram.UpdateHandlerFunc(func(context.Context, tg.UpdatesClass) error { return nil })}.Handle(ctx, u)
}

// FollowsForTest reports whether a loop takes the channels of the chat list.
func FollowsForTest(c *Client) bool {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	return c.follow != nil
}
