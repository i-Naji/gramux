package gotd

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/recovery"
)

// RunOptions holds fault-injection points for the update loop. Production
// leaves them empty.
type RunOptions struct {
	WrapHandler func(telegram.UpdateHandler) telegram.UpdateHandler
	WrapStorage func(updates.StateStorage) updates.StateStorage
	// IsBot runs the loop for a bot account.
	IsBot bool
	bot   *botIngest
}

// Updates is a running update loop of one account.
type Updates struct {
	c      *Client
	mgr    *updates.Manager
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err error // why the loop ended, or why it must be treated as crashed
}

// StartUpdates runs gotd's update manager on the state store. It is the part of
// the state layer TDLib does internally:
//
//   - the checkpoint store and access hashes live in the service database;
//   - the handler writes first and gotd stores the checkpoint afterwards, so a
//     crash replays updates, and applying one twice has to change nothing;
//   - a gap the server will not replay is told in the change log, and the chat is
//     corrected from Telegram;
//   - gotd stores that gap's checkpoint before it reports the gap, so after a
//     run that did not stop cleanly the whole chat list is read again.
func (c *Client) StartUpdates(ctx context.Context, opt RunOptions) (*Updates, error) {
	unclean, err := c.Store.BeginRun(ctx, c.UserID)
	if err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	u := &Updates{c: c, cancel: cancel, done: make(chan struct{})}
	if unclean {
		c.lost("", "unclean_stop")
	}
	if unclean && c.Chats != nil {
		// Updates may have been applied without their checkpoint, or the
		// other way round: the list is read again before it is used.
		if err := c.Chats.MarkStale(ctx, c.UserID); err != nil {
			return nil, err
		}
	}
	started := make(chan struct{})
	var handler telegram.UpdateHandler = ingest{c}
	var api updates.API = c.API
	if opt.bot != nil {
		opt.bot.next = handler
		handler = opt.bot
		api = botUpdates{API: api, bot: opt.bot, loop: u, started: started}
	}
	if opt.WrapHandler != nil {
		handler = opt.WrapHandler(handler)
	}
	handler = contained(c.Log, handler)
	var storage updates.StateStorage = c.Store
	if opt.WrapStorage != nil {
		storage = opt.WrapStorage(storage)
	}
	u.mgr = updates.New(updates.Config{
		Handler:          handler,
		Storage:          storage,
		AccessHasher:     c.Store,
		UserAccessHasher: c.Store,
		StopOnApplyError: true,
		// At a start every channel that is followed asks for what it missed. The
		// account's calls are paced, and an agent's call waits behind those that
		// are in line: so only a few are at a time.
		MaxChannelDifferenceConcurrency: 2,
		OnTooLong: func() {
			if err := recovery.Do(c.Log, "update gap", func() error {
				c.lost("", "too_long")
				if c.Chats == nil {
					return nil
				}
				// What happened in between is not replayed. The chat list is
				// read again on its next use.
				return c.Chats.MarkStale(runCtx, c.UserID)
			}); err != nil {
				u.fail(fmt.Errorf("mark the chat list for reloading: %w", err))
			}
		},
		OnChannelGap: func(g updates.ChannelGap) {
			// The callback cannot return an error. If the mark cannot be
			// stored, stop without a clean end so the next start marks
			// everything.
			if err := recovery.Do(c.Log, "update gap", func() error { return u.gap(runCtx, g) }); err != nil {
				u.fail(fmt.Errorf("record update gap of channel %d: %w", g.ChannelID, err))
			}
		},
	})

	c.setFollow(u, func(ctx context.Context, channelID, accessHash int64, pts int) error {
		return u.mgr.TrackChannel(ctx, channelID, accessHash, pts)
	})

	go func() {
		defer close(u.done)
		err := recovery.Do(c.Log, "update loop", func() error {
			return u.mgr.Run(runCtx, api, c.UserID, updates.AuthOptions{
				IsBot:   opt.IsBot,
				OnStart: func(context.Context) { close(started) },
			})
		})
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.err == nil && err != nil && !errors.Is(err, context.Canceled) {
			u.err = err
		}
	}()
	// Return once the manager takes updates, or once it has already ended.
	select {
	case <-started:
	case <-u.done:
	}
	c.loop.Store(u)
	return u, nil
}

func (u *Updates) fail(err error) {
	u.mu.Lock()
	if u.err == nil {
		u.err = err
	}
	u.mu.Unlock()
	u.cancel()
}

// gap tells of updates of a channel that the server does not replay.
func (u *Updates) gap(ctx context.Context, g updates.ChannelGap) error {
	u.c.lost(chatID(chats.Channel, g.ChannelID), "update_gap")
	if u.c.Chats == nil {
		return nil
	}
	// The chat's counts and newest message are no longer known: it is
	// corrected from Telegram before the list is next used.
	return u.c.Chats.Repair(ctx, u.c.UserID, chats.Channel, g.ChannelID)
}

// over reports whether the loop has ended. The manager can still take what
// nobody will read then.
func (u *Updates) over() bool {
	select {
	case <-u.done:
		return true
	default:
		return false
	}
}

// Handle feeds updates pushed by the connection into the manager.
func (u *Updates) Handle(ctx context.Context, upd tg.UpdatesClass) error {
	if u.over() {
		return updates.ErrStopped
	}
	return u.mgr.Handle(ctx, upd)
}

// HandleAffected advances the position of a channel, or of the account with 0,
// by something the account did itself.
func (u *Updates) HandleAffected(ctx context.Context, channelID int64, pts, ptsCount int) error {
	if u.over() {
		return updates.ErrStopped
	}
	return u.mgr.HandleAffected(ctx, channelID, pts, ptsCount)
}

// Wait blocks until the loop ends by itself and returns why.
func (u *Updates) Wait() error {
	<-u.done
	u.cancel()
	u.c.clearFollow(u)
	u.c.loop.CompareAndSwap(u, nil)
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.err
}

// Stop ends the loop. Only a loop that ran without error records a clean
// stop; anything else is treated as a crash by the next start.
func (u *Updates) Stop() error {
	u.cancel()
	if err := u.Wait(); err != nil {
		return err
	}
	return u.c.Store.EndRun(context.WithoutCancel(context.Background()), u.c.UserID)
}
