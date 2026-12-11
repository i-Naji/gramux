package gotd

import (
	"context"
	"fmt"
	"slices"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.Library = (*Engine)(nil)

// SearchPosts implements engine.Library with channels.searchPosts. A search
// by hashtag is free; the request names no Stars, so none can be spent.
func (e *Engine) SearchPosts(ctx context.Context, a engine.Account, hashtag, cursor string, limit int) (engine.GlobalPage, error) {
	from, err := parsePlace(cursor)
	if err != nil {
		return engine.GlobalPage{}, err
	}
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.GlobalPage{}, err
	}
	req := &tg.ChannelsSearchPostsRequest{OffsetPeer: &tg.InputPeerEmpty{}, OffsetRate: from.date, OffsetID: from.id, Limit: pageOf(limit)}
	req.SetHashtag(hashtag)
	if in := c.offsetPeer(ctx, from); in != nil {
		req.OffsetPeer = in
	}
	res, err := c.API.ChannelsSearchPosts(ctx, req)
	if err != nil {
		return engine.GlobalPage{}, classify(err)
	}
	return c.foundPage(ctx, res, req.Limit)
}

// saved checks that a chat is the account's Saved Messages.
func (e *Engine) saved(ctx context.Context, a engine.Account, chat string) (*Client, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return nil, err
	}
	if u, ok := in.(*tg.InputPeerUser); !ok || u.UserID != c.UserID {
		return nil, fmt.Errorf("%w: %s is not the account's Saved Messages", engine.ErrRejected, chat)
	}
	return c, nil
}

// SavedChats implements engine.Library with messages.getSavedDialogs.
func (e *Engine) SavedChats(ctx context.Context, a engine.Account, chat, cursor string, limit int) (engine.SavedPage, error) {
	from, err := parsePlace(cursor)
	if err != nil {
		return engine.SavedPage{}, err
	}
	c, err := e.saved(ctx, a, chat)
	if err != nil {
		return engine.SavedPage{}, err
	}
	req := &tg.MessagesGetSavedDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, OffsetDate: from.date, OffsetID: from.id, Limit: pageOf(limit)}
	if in := c.offsetPeer(ctx, from); in != nil {
		req.OffsetPeer = in
	}
	res, err := c.API.MessagesGetSavedDialogs(ctx, req)
	if err != nil {
		return engine.SavedPage{}, classify(err)
	}
	full, ok := res.(interface {
		GetDialogs() []tg.SavedDialogClass
		GetMessages() []tg.MessageClass
		GetChats() []tg.ChatClass
		GetUsers() []tg.UserClass
	})
	if !ok {
		return engine.SavedPage{Chats: []engine.SavedChat{}}, nil
	}
	ents := index(full.GetUsers(), full.GetChats())
	if err := c.remember(ctx, ents); err != nil {
		return engine.SavedPage{}, err
	}
	dates := messageDates(full.GetMessages())
	page := engine.SavedPage{Chats: []engine.SavedChat{}}
	last := from
	for _, dc := range full.GetDialogs() {
		d, ok := dc.(*tg.SavedDialog)
		if !ok {
			continue
		}
		kind, id := space(d.Peer)
		last = place{date: dates[d.TopMessage], id: d.TopMessage, chat: chatID(kind, id)}
		s := engine.SavedChat{ID: last.chat, LastMessageID: d.TopMessage, LastDate: at(last.date), Pinned: d.Pinned}
		if ch := ents.describe(d.Peer); ch != nil {
			s.Title = ch.Title
		}
		page.Chats = append(page.Chats, s)
	}
	if last != from && last.date > 0 {
		page.Next = last.String()
	}
	return page, nil
}

// SavedHistory implements engine.Library with messages.getSavedHistory.
func (e *Engine) SavedHistory(ctx context.Context, a engine.Account, chat, from string, q engine.HistoryQuery) ([]engine.ChatMessage, error) {
	c, err := e.saved(ctx, a, chat)
	if err != nil {
		return nil, err
	}
	in := c.offsetPeer(ctx, place{chat: from})
	if in == nil {
		return nil, fmt.Errorf("%w: nothing is known of %s", engine.ErrNotFound, from)
	}
	res, err := c.API.MessagesGetSavedHistory(ctx, &tg.MessagesGetSavedHistoryRequest{
		Peer: in, OffsetID: q.BeforeID, MinID: q.AfterID, Limit: pageOf(q.Limit),
	})
	if err != nil {
		return nil, classify(err)
	}
	out, ents := rendered(res)
	slices.Reverse(out)
	return out, c.remember(ctx, ents)
}
