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

// Contacts implements engine.Directory with contacts.getContacts. The
// phone numbers Telegram sends with them are dropped here.
func (e *Engine) Contacts(ctx context.Context, a engine.Account) ([]engine.Contact, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, err
	}
	res, err := c.API.ContactsGetContacts(ctx, 0)
	if err != nil {
		return nil, classify(err)
	}
	list, ok := res.(*tg.ContactsContacts)
	if !ok {
		return nil, fmt.Errorf("gotd: unexpected contacts reply %T", res)
	}
	ents := index(list.Users, nil)
	if err := c.remember(ctx, ents); err != nil {
		return nil, err
	}
	out := make([]engine.Contact, 0, len(list.Contacts))
	for _, ct := range list.Contacts {
		u, ok := ents.users[ct.UserID]
		if !ok {
			continue
		}
		out = append(out, engine.Contact{ID: chatID(chats.User, u.ID), Name: userTitle(u), Username: u.Username, Mutual: ct.Mutual})
	}
	return out, nil
}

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

// FindChats implements engine.Directory with contacts.search.
func (e *Engine) FindChats(ctx context.Context, a engine.Account, query string, limit int) ([]engine.Found, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, err
	}
	res, err := c.API.ContactsSearch(ctx, &tg.ContactsSearchRequest{Q: query, Limit: limit})
	if err != nil {
		return nil, classify(err)
	}
	ents := index(res.Users, res.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return nil, err
	}
	out := []engine.Found{}
	for _, p := range append(res.MyResults, res.Results...) {
		if len(out) == limit {
			break
		}
		ch := ents.describe(p)
		if ch == nil {
			continue
		}
		f, err := c.found(ctx, ents, ch)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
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
