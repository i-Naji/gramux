package gotd

import (
	"context"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.Folders = (*Engine)(nil)

// Folders implements engine.Folders.
func (e *Engine) Folders(ctx context.Context, a engine.Account) ([]engine.Folder, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesGetDialogFilters(ctx)
	if err != nil {
		return nil, classify(err)
	}
	out := []engine.Folder{}
	for _, f := range res.Filters {
		switch v := f.(type) {
		case *tg.DialogFilter:
			out = append(out, engine.Folder{
				ID: v.ID, Title: v.Title.Text,
				Include:  c.peerIDs(append(append([]tg.InputPeerClass{}, v.PinnedPeers...), v.IncludePeers...)),
				Exclude:  c.peerIDs(v.ExcludePeers),
				Contacts: v.Contacts, NonContacts: v.NonContacts, Groups: v.Groups, Channels: v.Broadcasts, Bots: v.Bots,
				ExcludeMuted: v.ExcludeMuted, ExcludeRead: v.ExcludeRead, ExcludeArchived: v.ExcludeArchived,
			})
		case *tg.DialogFilterChatlist:
			out = append(out, engine.Folder{ID: v.ID, Title: v.Title.Text,
				Include: c.peerIDs(append(append([]tg.InputPeerClass{}, v.PinnedPeers...), v.IncludePeers...))})
		}
	}
	return out, nil
}

// peerIDs names input peers by their ids in the chat list.
func (c *Client) peerIDs(peers []tg.InputPeerClass) []string {
	var out []string
	for _, p := range peers {
		switch v := p.(type) {
		case *tg.InputPeerSelf:
			out = append(out, chatID(chats.User, c.UserID))
		case *tg.InputPeerUser:
			out = append(out, chatID(chats.User, v.UserID))
		case *tg.InputPeerUserFromMessage:
			out = append(out, chatID(chats.User, v.UserID))
		case *tg.InputPeerChat:
			out = append(out, chatID(chats.Group, v.ChatID))
		case *tg.InputPeerChannel:
			out = append(out, chatID(chats.Channel, v.ChannelID))
		case *tg.InputPeerChannelFromMessage:
			out = append(out, chatID(chats.Channel, v.ChannelID))
		}
	}
	return out
}
