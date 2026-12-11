package app

import (
	"context"

	"github.com/i-Naji/gramux/internal/engine"
)

// ScopeChats allows seeing the account's chat list: the names and kinds of
// its chats and how many messages are unread in each. A chat list says much
// about a person, so it is a scope of its own.
const ScopeChats = "chats"

// Pages of the chat list.
const (
	ChatPage    = 50
	MaxChatPage = 200
)

var chatKinds = map[string]bool{"": true, "user": true, "bot": true, "group": true, "supergroup": true, "channel": true}

// ChatQuery selects chats from the list.
type ChatQuery struct {
	Kind     string `json:"kind,omitempty"`
	Unread   bool   `json:"unread,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"`
}

// ChatList returns chats of the account's list with the counts of the
// whole list.
func (s *Service) ChatList(ctx context.Context, g Grant, account string, q ChatQuery) (page engine.ChatPage, err error) {
	c, err := s.enter("chat list", g, account, need{scope: ScopeChats, chats: true})
	a := c.a
	defer func() {
		c.done(err, "kind", q.Kind, "refresh", q.Refresh, "chats", len(page.Chats))
	}()
	if err != nil {
		return engine.ChatPage{}, err
	}
	switch {
	case !chatKinds[q.Kind]:
		return engine.ChatPage{}, bad("kind", "is one of user, bot, group, supergroup, channel")
	case q.Limit < 0:
		return engine.ChatPage{}, bad("limit", "must not be negative")
	}
	limit := q.Limit
	if limit == 0 {
		limit = ChatPage
	}
	page, err = s.source(a).Chats(ctx, a, engine.ChatQuery{
		Kind: q.Kind, Unread: q.Unread, Archived: q.Archived, Refresh: q.Refresh, Limit: min(limit, MaxChatPage),
	})
	for i := range page.Chats {
		page.Chats[i].Access = c.g.accessTo(page.Chats[i].ID)
	}
	return page, err
}

// accessTo is what the grant allows in a chat beyond seeing it, or nil.
// The grant has its aliases and folders resolved.
func (g Grant) accessTo(chat string) *engine.ChatAccess {
	a := engine.ChatAccess{Read: g.Can(ScopeRead) && g.readable(chat), Send: g.Can(ScopeSend) && g.sendable(chat)}
	if !a.Read && !a.Send {
		return nil
	}
	return &a
}
