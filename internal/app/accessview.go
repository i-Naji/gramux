package app

import (
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// AccessView is what a caller may do, as its own token says: for an agent
// to read instead of finding out from refusals. It holds no secret and asks
// Telegram nothing.
type AccessView struct {
	Token    string        `json:"token"`
	Accounts []AccountView `json:"accounts"`
	Scopes   []string      `json:"scopes"`
	// ReadChats and SendTo list the chats as configured; aliases ("me",
	// "@username") carry the chat they resolved to on each account, once
	// used.
	ReadChats []ChatRef `json:"read_chats,omitempty"`
	SendTo    []ChatRef `json:"send_to,omitempty"`
	// ReadBlocks and SendBlocks are chats it never reaches, whatever those lists say.
	ReadBlocks []ChatRef `json:"read_blocks,omitempty"`
	SendBlocks []ChatRef `json:"send_blocks,omitempty"`
	Bots       []string  `json:"bots,omitempty"`
	Sources    []string  `json:"sources,omitempty"`
	// Account says how to name the account in calls.
	Account string `json:"account"`
	// Login says who connects accounts.
	Login string `json:"login"`
	// Expires, when set, is when this token stops working.
	Expires string `json:"expires,omitempty"`
}

// AccountView is one account of the caller.
type AccountView struct {
	ID string `json:"id"`
	// Kind is user (acting as a person) or bot.
	Kind string `json:"kind"`
	// Link, for a bot, opens a chat with it; add ?start=VALUE for a deep
	// link whose VALUE the bot receives as "/start VALUE".
	Link string `json:"link,omitempty"`
	// Mode is normal (follows updates while connected) or light (reads on
	// demand; the chat list can be partial and wait_all is not offered).
	Mode string `json:"mode"`
}

// ChatRef is a chat on a list.
type ChatRef struct {
	Chat string `json:"chat"`
	// Resolved maps each account to the chat an alias stands for there.
	Resolved map[string]string `json:"resolved,omitempty"`
	// Folder maps each account to the chats a folder stands for there,
	// once read, and Problem to why it stands for fewer or none.
	Folder  map[string][]string `json:"folder_chats,omitempty"`
	Problem map[string]string   `json:"folder_problem,omitempty"`
	// Unknown are the accounts where a block cannot be told now. Its
	// list allows nothing there until it can.
	Unknown []string `json:"blocks_all_on,omitempty"`
}

// Access describes the grant.
func (s *Service) Access(g policy.Grant) AccessView {
	v := AccessView{Token: g.Name, Scopes: slices.Clone(g.Scopes), Bots: slices.Clone(g.Bots), Sources: slices.Clone(g.Sources),
		Login: "Only the owner connects accounts, on the service host: gramux login --account ID. An agent cannot log in or add accounts."}
	for _, id := range g.Accounts {
		mode := "normal"
		if s.Light[engine.Account{Tenant: g.Tenant, User: id}] {
			mode = "light"
		}
		kind := "user"
		if s.Bots[engine.Account{Tenant: g.Tenant, User: id}] {
			kind = "bot"
		}
		view := AccountView{ID: id, Kind: kind, Mode: mode}
		if kind == "bot" && s.BotWriter != nil {
			if name := s.BotWriter.BotUsername(engine.Account{Tenant: g.Tenant, User: id}); name != "" {
				view.Link = "https://t.me/" + name
			}
		}
		v.Accounts = append(v.Accounts, view)
	}
	if len(g.Accounts) == 1 {
		v.Account = "every call uses " + g.Accounts[0] + "; account may be left out"
	} else {
		v.Account = "name the account in every call that takes one"
	}
	refs := func(list []string) []ChatRef {
		var out []ChatRef
		for _, c := range list {
			r := ChatRef{Chat: c}
			if policy.IsFolder(c) {
				for _, id := range g.Accounts {
					m, ok := s.folderChats(engine.Account{Tenant: g.Tenant, User: id}, c)
					if !ok {
						continue
					}
					if r.Folder == nil {
						r.Folder = map[string][]string{}
					}
					r.Folder[id] = append([]string{}, m.chats...)
					if m.problem != "" {
						if r.Problem == nil {
							r.Problem = map[string]string{}
						}
						r.Problem[id] = m.problem
					}
				}
			}
			if policy.IsAlias(c) {
				for _, id := range g.Accounts {
					if got, ok := s.aliases.Load(aliasKey{engine.Account{Tenant: g.Tenant, User: id}, policy.AliasKey(c)}); ok {
						if r.Resolved == nil {
							r.Resolved = map[string]string{}
						}
						r.Resolved[id] = got
					}
				}
			}
			out = append(out, r)
		}
		return out
	}
	v.ReadChats, v.SendTo = refs(g.ReadChats), refs(g.SendTo)
	blocks := func(list []string) []ChatRef {
		out := refs(list)
		for i, c := range list {
			for _, id := range g.Accounts {
				if _, all := s.chatsOf(engine.Account{Tenant: g.Tenant, User: id}, []string{c}); !all {
					out[i].Unknown = append(out[i].Unknown, id)
				}
			}
		}
		return out
	}
	v.ReadBlocks, v.SendBlocks = blocks(g.ReadBlocks), blocks(g.SendBlocks)
	if !g.Expires.IsZero() {
		v.Expires = g.Expires.UTC().Format(time.RFC3339)
	}
	return v
}
