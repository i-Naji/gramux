package app

import (
	"context"
	"regexp"
	"strings"

	"github.com/i-Naji/gramux/internal/engine"
)

// ScopeContacts allows listing the account's contacts, by name and
// username. Phone numbers are never shown.
const ScopeContacts = "contacts"

// Searches for chats by name.
const (
	DefaultFound = 20
	MaxFound     = 50
	maxFindText  = 64
)

var username = regexp.MustCompile(`^@?[A-Za-z0-9_]{4,32}$`)

// ContactsView is the account's contacts.
type ContactsView struct {
	Contacts []engine.Contact `json:"contacts"`
}

// FindQuery looks for chats and people by name.
type FindQuery struct {
	Text  string `json:"q"`
	Limit int    `json:"limit,omitempty"`
}

// FoundView is what a search by name found: the account's own chats and
// contacts first, then public ones.
type FoundView struct {
	Chats []engine.Found `json:"chats"`
}

// ContactList returns the account's contacts.
func (s *Service) ContactList(ctx context.Context, g Grant, account string) (view ContactsView, err error) {
	c, err := s.enter("contacts", g, account, need{scope: ScopeContacts, chats: true})
	a := c.a
	defer func() { c.done(err, "contacts", len(view.Contacts)) }()
	if err != nil {
		return ContactsView{}, err
	}
	list, err := s.Chats.Contacts(ctx, a)
	if err != nil {
		return ContactsView{}, err
	}
	return ContactsView{Contacts: list}, nil
}

// FindChats finds people, groups and channels by name, on Telegram.
func (s *Service) FindChats(ctx context.Context, g Grant, account string, q FindQuery) (view FoundView, err error) {
	c, err := s.enter("find chats", g, account, need{scope: ScopeChats, chats: true})
	a := c.a
	defer func() { c.done(err, "found", len(view.Chats)) }()
	if err != nil {
		return FoundView{}, err
	}
	switch {
	case strings.TrimSpace(q.Text) == "":
		return FoundView{}, bad("q", "is required")
	case len([]rune(q.Text)) > maxFindText:
		return FoundView{}, bad("q", "is longer than %d characters", maxFindText)
	case q.Limit < 0:
		return FoundView{}, bad("limit", "must not be negative")
	}
	found, err := s.Chats.FindChats(ctx, a, q.Text, size(q.Limit, DefaultFound, MaxFound))
	if err != nil {
		return FoundView{}, err
	}
	for i := range found {
		found[i].Access = c.g.accessTo(found[i].ID)
	}
	return FoundView{Chats: found}, nil
}

// ResolveName looks up a public username.
func (s *Service) ResolveName(ctx context.Context, g Grant, account, name string) (found engine.Found, err error) {
	c, err := s.enter("resolve name", g, account, need{scope: ScopeChats, chats: true})
	a := c.a
	defer func() { c.done(err, "found", found.ID) }()
	if err != nil {
		return engine.Found{}, err
	}
	if !username.MatchString(name) {
		return engine.Found{}, bad("username", "is a Telegram username such as @name: 4 to 32 letters, digits or _")
	}
	return s.Chats.ResolveName(ctx, a, name)
}
