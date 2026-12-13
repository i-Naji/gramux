package gotd

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/mirror"
	"github.com/i-Naji/gramux/internal/recovery"
)

// RunOptions holds fault-injection points for the update loop. Production
// leaves them empty.
type RunOptions struct {
	WrapHandler func(telegram.UpdateHandler) telegram.UpdateHandler
	WrapStorage func(updates.StateStorage) updates.StateStorage
	// IsBot runs the loop for a bot account.
	IsBot bool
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

// StartUpdates runs gotd's update manager on the state store and feeds the
// mirror. It is the part of the state layer TDLib does internally:
//
//   - the checkpoint store and access hashes live in the service database;
//   - the handler writes the mirror first and gotd stores the checkpoint
//     afterwards, so a crash replays updates and the mirror must be
//     idempotent;
//   - a gap the server will not replay marks the source unverified until it
//     is reconciled by a server re-read;
//   - gotd stores that gap's checkpoint before it reports the gap, so after a
//     run that did not stop cleanly every source is marked unverified.
func (c *Client) StartUpdates(ctx context.Context, m *mirror.Mirror, opt RunOptions) (*Updates, error) {
	unclean, err := c.Store.BeginRun(ctx, c.UserID)
	if err != nil {
		return nil, err
	}
	var peers []state.Peer
	if m != nil {
		peers, err = c.Store.Peers(ctx, c.UserID)
	}
	if err != nil {
		return nil, err
	}
	if unclean {
		for _, p := range peers {
			if p.ChannelID != 0 {
				if err := m.MarkGap(ctx, c.Account, p.Name, "unclean_shutdown"); err != nil {
					return nil, err
				}
			}
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	u := &Updates{c: c, cancel: cancel, done: make(chan struct{})}
	ingest := &Ingest{Account: c.Account, UserID: c.UserID, Mirror: m, Peers: c.Store, Client: c}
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
	var handler telegram.UpdateHandler = ingest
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
			if err := recovery.Do(c.Log, "update gap", func() error { return u.gap(runCtx, ingest, m, g) }); err != nil {
				u.fail(fmt.Errorf("record update gap of channel %d: %w", g.ChannelID, err))
			}
		},
	})

	// Sources resolved earlier that have no checkpoint yet start from the
	// channel's current position. What was posted before is not in the
	// stream, so the source is unverified until it is backfilled.
	c.setHook(u, func(ctx context.Context, p state.Peer) error { return u.track(ctx, m, p, true) })
	c.hookMu.Lock()
	c.follow = func(ctx context.Context, channelID, accessHash int64, pts int) error {
		return u.mgr.TrackChannel(ctx, channelID, accessHash, pts)
	}
	c.hookMu.Unlock()
	for _, p := range peers {
		if p.ChannelID != 0 {
			if err := u.track(ctx, m, p, false); err != nil {
				c.clearHook(u)
				cancel()
				return nil, err
			}
		}
	}

	started := make(chan struct{})
	go func() {
		defer close(u.done)
		err := recovery.Do(c.Log, "update loop", func() error {
			return u.mgr.Run(runCtx, c.API, c.UserID, updates.AuthOptions{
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

func (u *Updates) gap(ctx context.Context, ingest *Ingest, m *mirror.Mirror, g updates.ChannelGap) error {
	u.c.lost(chatID(chats.Channel, g.ChannelID), "update_gap")
	// The chat's counts and newest message are no longer known: it is
	// corrected from Telegram before the list is next used.
	if u.c.Chats != nil {
		if err := u.c.Chats.Repair(ctx, u.c.UserID, chats.Channel, g.ChannelID); err != nil {
			return err
		}
	}
	if m == nil {
		return nil
	}
	name, _, found, err := u.c.Store.PeerName(ctx, u.c.UserID, g.ChannelID)
	if err != nil || !found {
		return err
	}
	if err := m.MarkGap(ctx, u.c.Account, name, "update_gap"); err != nil {
		return err
	}
	// The reply carries the newest messages. They are stored, but they are
	// not the gap: edits and deletions inside it are not in the reply.
	for _, msg := range g.Messages {
		if err := ingest.upsert(ctx, msg); err != nil {
			return err
		}
	}
	return nil
}

// track makes the manager follow a source. adopted says the service has only
// now learned which channel the source is. Whatever was posted before that
// was never mirrored, even when gotd already follows the channel: gotd starts
// a checkpoint on the first update it is pushed, while the handler has to
// drop updates of a channel it cannot name yet.
func (u *Updates) track(ctx context.Context, m *mirror.Mirror, p state.Peer, adopted bool) error {
	if m == nil {
		return nil
	}
	c := u.c
	if adopted {
		if err := m.MarkGap(ctx, c.Account, p.Name, "tracking_started"); err != nil {
			return err
		}
	}
	if _, found, err := c.Store.GetChannelPts(ctx, c.UserID, p.ChannelID); err != nil {
		return err
	} else if found {
		// A stored checkpoint resumes by itself when the manager starts.
		return nil
	}
	in, err := c.input(ctx, p)
	if err != nil {
		return err
	}
	full, err := c.API.ChannelsGetFullChannel(ctx, in)
	if tgerr.Is(err, "CHANNEL_PRIVATE") {
		return nil // not readable yet; nothing to track
	} else if err != nil {
		return classify(err)
	}
	ch, ok := full.FullChat.(*tg.ChannelFull)
	if !ok || ch.Pts <= 0 {
		return fmt.Errorf("gotd: %s has no update position to track from", p.Name)
	}
	if err := m.MarkGap(ctx, c.Account, p.Name, "tracking_started"); err != nil {
		return err
	}
	return u.mgr.TrackChannel(ctx, p.ChannelID, in.AccessHash, ch.Pts)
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
	u.c.clearHook(u)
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
