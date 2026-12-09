package gotd

import (
	"context"
	"fmt"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatMarker = (*Engine)(nil)

// listed addresses a chat of the list and returns what the list holds for it.
func (e *Engine) listed(ctx context.Context, a engine.Account, chatID string) (*Client, tg.InputPeerClass, chats.Chat, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, nil, chats.Chat{}, err
	}
	ns, id, _ := ParseChatID(chatID)
	kind := kindOf(ns)
	var ch chats.Chat
	ok, err := c.known(ctx, func() (ok bool, err error) {
		ch, ok, err = c.cachedChat(ctx, kind, id)
		return ok, err
	})
	if err != nil {
		return nil, nil, chats.Chat{}, err
	}
	if !ok {
		return nil, nil, chats.Chat{}, fmt.Errorf("%w: %s is not in the account's chat list", engine.ErrNotFound, chatID)
	}
	return c, in, ch, nil
}

// MarkRead implements engine.ChatMarker with messages.readHistory, or
// channels.readHistory for a supergroup or channel. Read to the end, the
// chat is marked read in the list at once; read in part, its count is
// asked of Telegram at the next listing.
func (e *Engine) MarkRead(ctx context.Context, a engine.Account, chatID string, upToID int) error {
	c, in, ch, err := e.listed(ctx, a, chatID)
	if err != nil {
		return err
	}
	upTo := upToID
	if upTo <= 0 || upTo > ch.TopID {
		upTo = ch.TopID
	}
	if v, ok := in.(*tg.InputPeerChannel); ok {
		_, err = c.API.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{
			Channel: &tg.InputChannel{ChannelID: v.ChannelID, AccessHash: v.AccessHash}, MaxID: upTo,
		})
	} else {
		_, err = c.API.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: in, MaxID: upTo})
	}
	if err != nil {
		return classify(err)
	}
	// Reading a chat in an app takes its "mark as unread" away.
	if ch.Marked {
		if _, err := c.API.MessagesMarkDialogUnread(ctx, &tg.MessagesMarkDialogUnreadRequest{Peer: &tg.InputDialogPeer{Peer: in}}); err != nil {
			return classify(err)
		}
	}
	if c.invalidateLight(chatID) {
		return nil
	}
	if upTo >= ch.TopID {
		return c.Chats.ReadInbox(ctx, c.UserID, ch.Kind, ch.PeerID, upTo, 0)
	}
	if err := c.Chats.ReadInbox(ctx, c.UserID, ch.Kind, ch.PeerID, upTo, ch.Unread); err != nil {
		return err
	}
	return c.Chats.Repair(ctx, c.UserID, ch.Kind, ch.PeerID)
}

// MarkUnread implements engine.ChatMarker with messages.markDialogUnread.
func (e *Engine) MarkUnread(ctx context.Context, a engine.Account, chatID string) error {
	c, in, ch, err := e.listed(ctx, a, chatID)
	if err != nil {
		return err
	}
	req := &tg.MessagesMarkDialogUnreadRequest{Peer: &tg.InputDialogPeer{Peer: in}}
	req.SetUnread(true)
	if _, err := c.API.MessagesMarkDialogUnread(ctx, req); err != nil {
		return classify(err)
	}
	if c.invalidateLight(chatID) {
		return nil
	}
	return c.Chats.Mark(ctx, c.UserID, ch.Kind, ch.PeerID, true)
}
