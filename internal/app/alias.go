package app

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/engine"
)

// Me names an account's own chat, its Saved Messages, in a request or on a
// grant's chat lists.
const Me = "me"

// chatName is a public username standing for a person, bot, group or
// channel, written with its "@".
var chatName = regexp.MustCompile(`^@[A-Za-z0-9_]{4,32}$`)

// IsAlias reports whether a chat is named by "me" or "@username" rather
// than by its id. The transport resolves aliases before a request reaches
// the service; on a grant's lists they stand for the chats they resolve to.
func IsAlias(chat string) bool { return chat == Me || chatName.MatchString(chat) }

type aliasKey struct {
	a    engine.Account
	name string // "me" or the username in lower case, with "@"
}

func aliasKeyOf(alias string) string { return strings.ToLower(alias) }

// SelfChat returns the id of the account's own chat, its Saved Messages.
// The engine may connect the account to find out.
func (s *Service) SelfChat(ctx context.Context, g Grant, account string) (string, error) {
	return s.ResolveChat(ctx, g, account, Me)
}

// ResolveChat returns the id of the chat an alias names, "me" or
// "@username", for the account, and remembers it, so that the same alias
// on the grant's lists stands for it too. A username can be resolved by a
// caller with the chats scope, or when it is on the caller's own lists.
// Usernames can change hands: a resolution holds until the service
// restarts.
func (s *Service) ResolveChat(ctx context.Context, g Grant, account, alias string) (string, error) {
	a := engine.Account{Tenant: g.Tenant, User: account}
	if !g.account(account) || !s.Accounts[a] {
		return "", ErrForbidden
	}
	if !IsAlias(alias) {
		return "", bad("chat", "is an id such as user:123, me, or a username such as @name")
	}
	key := aliasKey{a, aliasKeyOf(alias)}
	if alias == Me && s.Bots[a] {
		// A bot's "me" is its owner's chat with it. The owner can change
		// with a new pairing, so it is looked up every time and the
		// remembered value follows it.
		if s.BotStore == nil {
			return "", ErrUnsupported
		}
		owner, ok, err := s.BotStore.Owner(ctx, a)
		if err != nil {
			return "", err
		}
		if !ok {
			s.aliases.Delete(key)
			return "", &InputError{Field: "chat", Problem: "is me, but the bot " + account + " has no paired owner yet: the owner runs gramux login --account " + account}
		}
		s.aliases.Store(key, owner)
		return owner, nil
	}
	if v, ok := s.aliases.Load(key); ok {
		return v.(string), nil
	}
	if s.Chats == nil {
		return "", ErrUnsupported
	}
	var id string
	if alias == Me {
		self, ok := s.Chats.(engine.Self)
		if !ok {
			return "", ErrUnsupported
		}
		got, err := self.SelfChat(ctx, a)
		if err != nil {
			return "", err
		}
		if !strings.HasPrefix(got, "user:") || !chatID.MatchString(got) {
			return "", fmt.Errorf("app: the engine named %q as the account's own chat", got)
		}
		id = got
	} else {
		if !g.Can(ScopeChats) && !g.lists(key.name) {
			return "", ErrForbidden
		}
		found, err := s.Chats.ResolveName(ctx, a, alias)
		if err != nil {
			return "", err
		}
		if !chatID.MatchString(found.ID) {
			return "", fmt.Errorf("app: %s resolved to %q", alias, found.ID)
		}
		id = found.ID
	}
	s.aliases.Store(key, id)
	return id, nil
}

// lists reports whether an alias, in lower case, is on the grant's lists.
func (g Grant) lists(name string) bool {
	for _, c := range append(append(slices.Clone(g.ReadChats), g.SendTo...), g.ApproveChats...) {
		if aliasKeyOf(c) == name {
			return true
		}
	}
	return false
}

// Aliases are the aliases on the grant's chat lists.
func (g Grant) Aliases() []string {
	var out []string
	for _, c := range append(append(slices.Clone(g.ReadChats), g.SendTo...), g.ApproveChats...) {
		if IsAlias(c) && !slices.Contains(out, aliasKeyOf(c)) {
			out = append(out, aliasKeyOf(c))
		}
	}
	return out
}

// NamesSelf reports whether the grant lists "me".
func (g Grant) NamesSelf() bool { return slices.Contains(g.Aliases(), Me) }

// ResolveLists finds out what the names on a grant's lists stand for on an
// account: "me", usernames and folders. Call it before a use case. A name that
// cannot be resolved allows nothing, and where the owner named it to be asked,
// it stands for every chat.
func (s *Service) ResolveLists(ctx context.Context, g Grant, account string) {
	for _, alias := range g.Aliases() {
		_, _ = s.ResolveChat(ctx, g, account, alias)
	}
	s.ResolveFolders(ctx, g, account)
}

// unresolved reports whether nobody can tell all the chats a list stands for.
func (s *Service) unresolved(a engine.Account, list []string) bool {
	return slices.ContainsFunc(list, func(c string) bool {
		switch {
		case IsFolder(c):
			m, ok := s.folderChats(a, c)
			return !ok || m.problem != ""
		case IsAlias(c):
			_, ok := s.aliases.Load(aliasKey{a, aliasKeyOf(c)})
			return !ok
		}
		return false
	})
}

// withAliases is the grant with each alias on its lists replaced by the
// chat it resolved to for the account. An alias not resolved yet matches no
// chat. On the list of chats where writes wait it may be any chat, so there
// all of them do.
func (s *Service) withAliases(g Grant, a engine.Account) Grant {
	if len(g.Aliases()) == 0 && len(g.Folders()) == 0 {
		return g
	}
	swap := func(list []string) []string {
		out := make([]string, 0, len(list))
		for _, c := range list {
			if IsFolder(c) {
				// A folder stands for its chats; one not read yet, for none.
				m, _ := s.folderChats(a, c)
				for _, id := range m.chats {
					if !slices.Contains(out, id) {
						out = append(out, id)
					}
				}
				continue
			}
			if IsAlias(c) {
				if v, ok := s.aliases.Load(aliasKey{a, aliasKeyOf(c)}); ok {
					c = v.(string)
				}
			}
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
		return out
	}
	if s.unresolved(a, g.ApproveChats) {
		g.ApproveChats = nil
	}
	g.ReadChats, g.SendTo, g.ApproveChats = swap(g.ReadChats), swap(g.SendTo), swap(g.ApproveChats)
	return g
}
