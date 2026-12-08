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
)

// RunOptions holds fault-injection points for the update loop. Production
// leaves them empty.
type RunOptions struct {
	WrapHandler func(telegram.UpdateHandler) telegram.UpdateHandler
	WrapStorage func(updates.StateStorage) updates.StateStorage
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

// StartUpdates runs gotd's update manager on the state store. The checkpoints
// and access hashes live in the service database, and the handler writes the
// chat list before gotd stores the checkpoint, so a crash replays updates and
// does not lose any.
func (c *Client) StartUpdates(ctx context.Context, opt RunOptions) (*Updates, error) {
	unclean, err := c.Store.BeginRun(ctx, c.UserID)
	if err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	u := &Updates{c: c, cancel: cancel, done: make(chan struct{})}
	ingest := &Ingest{Account: c.Account, UserID: c.UserID, Client: c}
	if unclean && c.Chats != nil {
		// Updates may have been applied without their checkpoint, or the
		// other way round: the list is read again before it is used.
		if err := c.Chats.MarkStale(ctx, c.UserID); err != nil {
			return nil, err
		}
	}
	var handler telegram.UpdateHandler = ingest
	if opt.WrapHandler != nil {
		handler = opt.WrapHandler(handler)
	}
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
		OnTooLong: func() {
			// What happened in between is not replayed. The chat list is
			// read again on its next use.
			if c.Chats != nil {
				if err := c.Chats.MarkStale(runCtx, c.UserID); err != nil {
					u.fail(fmt.Errorf("mark the chat list for reloading: %w", err))
				}
			}
		},
		OnChannelGap: func(g updates.ChannelGap) {
			// The callback cannot return an error. If the mark cannot be
			// stored, stop without a clean end so the next start marks
			// everything.
			if err := u.gap(runCtx, g); err != nil {
				u.fail(fmt.Errorf("record update gap of channel %d: %w", g.ChannelID, err))
			}
		},
	})

	c.hookMu.Lock()
	c.hookOwner = u
	c.follow = func(ctx context.Context, channelID, accessHash int64, pts int) error {
		return u.mgr.TrackChannel(ctx, channelID, accessHash, pts)
	}
	c.hookMu.Unlock()

	started := make(chan struct{})
	go func() {
		defer close(u.done)
		err := u.mgr.Run(runCtx, c.API, c.UserID, updates.AuthOptions{
			OnStart: func(context.Context) { close(started) },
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

func (u *Updates) gap(ctx context.Context, g updates.ChannelGap) error {
	// The chat's counts and newest message are no longer known: it is
	// corrected from Telegram before the list is next used.
	if u.c.Chats != nil {
		if err := u.c.Chats.Repair(ctx, u.c.UserID, chats.Channel, g.ChannelID); err != nil {
			return err
		}
	}
	return nil
}

// Handle feeds updates pushed by the connection into the manager.
func (u *Updates) Handle(ctx context.Context, upd tg.UpdatesClass) error {
	return u.mgr.Handle(ctx, upd)
}

// Wait blocks until the loop ends by itself and returns why.
func (u *Updates) Wait() error {
	<-u.done
	u.cancel()
	u.c.clearHook(u)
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
