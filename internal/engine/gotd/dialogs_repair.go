package gotd

import (
	"context"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/chats"
)

// followChannels makes the update loop follow the supergroups and channels
// of the list from the positions the list gave. Without a stored position
// gotd ignores a channel's updates until it is pushed one, and a
// "too long" signal for it is dropped. A channel already followed keeps
// its own position.
func (c *Client) followChannels(ctx context.Context, positions map[int64]int, e entities) error {
	c.hookMu.Lock()
	follow := c.follow
	c.hookMu.Unlock()
	type join struct {
		id   int64
		pts  int
		hash int64
	}
	var want []join
	seed := map[int64]int{}
	for id, pts := range positions {
		ch, ok := e.chans[id]
		if !ok || ch.Left || ch.Min {
			continue
		}
		hash, ok := ch.GetAccessHash()
		if !ok {
			continue
		}
		if _, found, err := c.Store.GetChannelPts(ctx, c.UserID, id); err != nil {
			return err
		} else if found {
			continue
		}
		seed[id] = pts
		want = append(want, join{id, pts, hash})
	}
	// One write for all; it also keeps a position that arrived meanwhile.
	if err := c.Store.SeedChannelPts(ctx, c.UserID, seed); err != nil {
		return err
	}
	for _, w := range want {
		if follow == nil {
			break
		}
		if err := follow(ctx, w.id, w.hash, w.pts); err != nil {
			return err
		}
	}
	return nil
}

// repairChats corrects the chats waiting for it with messages.getPeerDialogs.
// A chat the account cannot address yet makes the whole list be read again,
// which names it.
func (c *Client) repairChats(ctx context.Context, due []chats.Repair) error {
	for len(due) > 0 {
		batch := due[:min(len(due), dialogPage)]
		due = due[len(batch):]
		var peers []tg.InputDialogPeerClass
		for _, r := range batch {
			ns, id, err := ParseChatID(r.Chat)
			if err != nil {
				return err
			}
			in, ok, err := c.chatInput(ctx, kindOf(ns), id)
			if err != nil {
				return err
			}
			if !ok {
				return c.Chats.MarkStale(ctx, c.UserID)
			}
			peers = append(peers, &tg.InputDialogPeer{Peer: in})
		}
		res, err := c.API.MessagesGetPeerDialogs(ctx, peers)
		if tgerr.Is(err, "PEER_ID_INVALID", "CHANNEL_INVALID", "CHANNEL_PRIVATE") {
			return c.Chats.MarkStale(ctx, c.UserID)
		}
		if err != nil {
			return err
		}
		e := index(res.Users, res.Chats)
		if err := c.remember(ctx, e); err != nil {
			return err
		}
		found, _, _, positions := described(res.Dialogs, res.Messages, e)
		if err := c.followChannels(ctx, positions, e); err != nil {
			return err
		}
		if err := c.Chats.Repaired(ctx, c.UserID, found, batch); err != nil {
			return err
		}
	}
	return nil
}

// chatInput addresses a chat of the list; ok is false when its access hash
// is not known.
func (c *Client) chatInput(ctx context.Context, kind string, id int64) (tg.InputPeerClass, bool, error) {
	switch kind {
	case chats.User, chats.Bot:
		h, ok, err := c.Store.GetUserAccessHash(ctx, c.UserID, id)
		return &tg.InputPeerUser{UserID: id, AccessHash: h}, ok, err
	case chats.Group:
		return &tg.InputPeerChat{ChatID: id}, true, nil
	}
	h, ok, err := c.Store.GetChannelAccessHash(ctx, c.UserID, id)
	return &tg.InputPeerChannel{ChannelID: id, AccessHash: h}, ok, err
}
