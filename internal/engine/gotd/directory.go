package gotd

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.Directory = (*Engine)(nil)

var publicName = regexp.MustCompile(`^[A-Za-z0-9_]{4,32}$`)

// found describes a chat found, and whether it is in the account's list.
func (c *Client) found(ctx context.Context, ents entities, ch *chats.Chat) (engine.Found, error) {
	members := 0
	switch ch.Kind {
	case chats.Group:
		if g, ok := ents.chats[ch.PeerID]; ok {
			members = g.ParticipantsCount
		}
	case chats.Supergroup, chats.Channel:
		if g, ok := ents.chans[ch.PeerID]; ok {
			members = g.ParticipantsCount
		}
	}
	_, inList, err := c.cachedChat(ctx, ch.Kind, ch.PeerID)
	return engine.Found{ID: chatID(ch.Kind, ch.PeerID), Kind: ch.Kind, Title: ch.Title, Username: ch.Username, Members: members, InList: inList}, err
}

// ResolveName implements engine.Directory with contacts.resolveUsername.
func (e *Engine) ResolveName(ctx context.Context, a engine.Account, username string) (engine.Found, error) {
	name := strings.TrimPrefix(username, "@")
	if !publicName.MatchString(name) {
		return engine.Found{}, fmt.Errorf("%w: %q is not a username", engine.ErrNotFound, username)
	}
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.Found{}, err
	}
	res, err := c.API.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: name})
	if err != nil {
		return engine.Found{}, classify(err)
	}
	ents := index(res.Users, res.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return engine.Found{}, err
	}
	ch := ents.describe(res.Peer)
	if ch == nil {
		return engine.Found{}, fmt.Errorf("%w: @%s", engine.ErrNotFound, name)
	}
	return c.found(ctx, ents, ch)
}
