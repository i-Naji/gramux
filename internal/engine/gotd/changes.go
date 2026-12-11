package gotd

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChangeFeed = (*Engine)(nil)

// ChangeLog is the account's change log. It outlives the account's
// connections: an account connected again carries on the same log, and
// what it missed meanwhile comes from Telegram's difference.
func (e *Engine) ChangeLog(a engine.Account) *engine.ChangeLog {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.logs == nil {
		e.logs = map[engine.Account]*engine.ChangeLog{}
	}
	l, ok := e.logs[a]
	if !ok {
		l = engine.NewChangeLog(e.ChangeLogSize)
		e.logs[a] = l
	}
	return l
}

// Changes implements engine.ChangeFeed from the account's update stream.
func (e *Engine) Changes(ctx context.Context, a engine.Account, cursor string, keep func(string) bool, wait time.Duration, limit int) (engine.ChangePage, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.ChangePage{}, err
	}
	if c.Light || c.Changes == nil {
		return engine.ChangePage{}, fmt.Errorf("%w: a light account hears no updates, so it has no change feed", engine.ErrRejected)
	}
	return c.Changes.Wait(ctx, cursor, keep, wait, limit)
}

// record adds what updates brought to the account's change log.
func (c *Client) record(ctx context.Context, list []tg.UpdateClass, ents entities) {
	if c.Changes == nil {
		return
	}
	var out []engine.Change
	message := func(kind string, mc tg.MessageClass) {
		m, ok := mc.(interface{ GetPeerID() tg.PeerClass })
		if !ok {
			return
		}
		cm, ok := ents.render(mc)
		if !ok {
			return
		}
		k, id := space(m.GetPeerID())
		ch := engine.Change{Kind: kind, Chat: chatID(k, id), Message: &cm}
		if d := ents.describe(m.GetPeerID()); d != nil {
			ch.Chat, ch.ChatTitle = chatID(d.Kind, d.PeerID), d.Title
		} else if c.Chats != nil {
			// A short update names no one: the chat list does.
			if known, ok, err := c.Chats.Get(ctx, c.UserID, k, id); err == nil && ok {
				ch.ChatTitle = known.Title
			}
		}
		if cm.From == "" && !cm.Out && k == chats.User {
			cm.From = ch.ChatTitle // in a private chat the sender is the chat
		}
		out = append(out, ch)
	}
	for _, up := range list {
		switch v := up.(type) {
		case *tg.UpdateNewMessage:
			message(engine.ChangeNew, v.Message)
		case *tg.UpdateNewChannelMessage:
			message(engine.ChangeNew, v.Message)
		case *tg.UpdateEditMessage:
			message(engine.ChangeEdit, v.Message)
		case *tg.UpdateEditChannelMessage:
			message(engine.ChangeEdit, v.Message)
		case *tg.UpdateDeleteMessages:
			out = append(out, engine.Change{Kind: engine.ChangeDelete, IDs: v.Messages})
		case *tg.UpdateDeleteChannelMessages:
			out = append(out, engine.Change{Kind: engine.ChangeDelete, Chat: chatID(chats.Channel, v.ChannelID), IDs: v.Messages})
		}
	}
	c.Changes.Add(out...)
}

// lost records that changes were lost, in a chat or anywhere.
func (c *Client) lost(chat, reason string) {
	if c.Changes != nil {
		c.Changes.Add(engine.Change{Kind: engine.ChangeGap, Chat: chat, Reason: reason})
	}
}
