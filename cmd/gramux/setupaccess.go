package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
)

// setupAccess chooses the accounts and what the agent may do.
func (c *cli) setupAccess(s *setup, p *prompter) error {
	f, doc := s.f, s.doc
	accounts, err := doc.Accounts()
	if err != nil {
		return err
	}
	fixture := doc.Engine() == config.EngineFixture
	// Accounts.
	names := f.account
	if names == "" && s.newAccount != nil && (p == nil || len(accounts) == 1) {
		names = s.newAccount.ID
	}
	if p != nil && names == "" {
		var ids []string
		def := ""
		for _, a := range accounts {
			ids = append(ids, a.ID)
		}
		if s.newAccount != nil {
			def = s.newAccount.ID
		} else if len(ids) == 1 {
			def = ids[0]
		}
		if names, err = p.askValid(fmt.Sprintf("\nAccounts the agent may use (%s)", strings.Join(ids, ", ")), def, func(v string) error {
			_, _, err := resolveAccounts(doc, v, f.tenant)
			return err
		}); err != nil {
			return err
		}
	}
	if s.tenant, s.accounts, err = resolveAccounts(doc, names, f.tenant); err != nil {
		return err
	}
	if s.owner, s.ownerState, err = ensureOwner(s.ch, s.tenant, s.newAccount); err != nil {
		return err
	}
	af := f.af
	if p != nil {
		if err := c.askAccess(&af, p, fixture); err != nil {
			return err
		}
	} else if fixture && af.chats == "" && !af.allChats && (af.profile == access.ReadOnly || af.profile == access.Reply || af.profile == "") {
		af.chats = "user:501"
	}
	s.req, err = af.request("", s.tenant, s.accounts)
	if err != nil {
		return err
	}
	// Check the choice once before naming it per client.
	if _, err := access.Token(withName(s.req, "check"), strings.Repeat("0", 64)); err != nil {
		return err
	}
	return nil
}

func withName(r access.Request, name string) access.Request {
	r.Name = name
	return r
}

// askExcept asks for the exceptions to every chat. "none" is none of them.
func askExcept(p *prompter, q, def string) (string, error) {
	v, err := p.askValid(q+" (user:123, @username or folder:Title, comma separated; none for no exception)", def, func(v string) error {
		if v == "" || v == "none" {
			return nil
		}
		_, err := access.Token(access.Request{Name: "x", Accounts: []string{"x"}, ReadChats: []string{"*"}, ReadExcept: access.SplitList(v)}, "")
		return err
	})
	if v == "none" {
		v = ""
	}
	return v, err
}

func (c *cli) askAccess(af *accessFlags, p *prompter, fixture bool) error {
	var err error
	if af.profile == "" {
		i, err := p.choose("\nWhat may the agent do?", []string{
			"Read only (choose chats to read or share just the chat list)",
			"Read and reply to selected chats",
			"Research selected channels",
			"Custom permissions",
		}, 0)
		if err != nil {
			return err
		}
		af.profile = access.Profiles[i]
	}
	chatsQ := func() error {
		if af.allChats || af.chats != "" {
			return nil
		}
		def := ""
		if fixture {
			def = "user:501"
		}
		if af.profile != access.Custom {
			fmt.Fprintln(p.out, "Your agent will see the chat list of this account: names, usernames, unread counts and last activity.\nIt reads messages only in the chats you name here.")
		}
		listOnly := !fixture && af.profile == access.ReadOnly && !af.files
		if listOnly {
			fmt.Fprintln(p.out, "To start, type me for your Saved Messages. Press Enter to share only the chat list; your agent can then tell you the IDs.")
		}
		v, err := p.askValid("Chats to read (user:123, @username, me for Saved Messages, or * for all)", def, func(v string) error {
			if v == "" {
				if listOnly {
					return nil
				}
				return errors.New("name at least one chat")
			}
			if v == "*" {
				return nil
			}
			_, err := access.Token(access.Request{Name: "x", Accounts: []string{"x"}, ReadChats: access.SplitList(v)}, "")
			return err
		})
		if err != nil {
			return err
		}
		if v == "" && listOnly {
			af.profile, af.scopes = access.Custom, "chats"
			return nil
		}
		if v == "*" {
			ok, err := p.yes("Let the agent read every chat, including ones that appear later", false)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("then name the chats; setup stopped and nothing was written")
			}
			af.allChats, af.chats = true, ""
			if af.except == "" && af.readExcept == "" {
				af.readExcept, err = askExcept(p, "Chats it must never read", telegramService)
			}
			return err
		}
		af.chats = v
		if af.files {
			return nil
		}
		files, err := p.yes("Allow attachment downloads", false)
		af.files = files
		return err
	}
	sendQ := func() error {
		if af.sendTo != "" {
			return nil
		}
		if af.sendToAll {
			return nil
		}
		v, err := p.askValid("Chats it may send to (user:123, @username, me for Saved Messages, or * for all; comma separated)", "", func(v string) error {
			if v == "" {
				return errors.New("name each recipient, or * for every chat")
			}
			if v == "*" {
				return nil
			}
			_, err := access.Token(access.Request{Name: "x", Accounts: []string{"x"}, ReadChats: []string{"user:1"}, SendTo: access.SplitList(v), Profile: access.Reply}, "")
			return err
		})
		if err != nil {
			return err
		}
		if v != "*" {
			af.sendTo = v
			return nil
		}
		ok, err := p.yes("Let the agent write to every chat and person as you, without asking you each time", false)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("then name the recipients; setup stopped and nothing was written")
		}
		af.sendToAll = true
		if af.except == "" && af.sendExcept == "" {
			af.sendExcept, err = askExcept(p, "Chats it must never write to", af.readExcept)
		}
		return err
	}
	sourcesQ := func() error {
		if af.sources != "" {
			return nil
		}
		v, err := p.askValid("Channels it may research (@handle or t.me links, comma separated)", "", func(v string) error {
			if v == "" {
				return errors.New("name at least one channel")
			}
			return nil
		})
		if err != nil {
			return err
		}
		af.sources = v
		if !af.join {
			if af.join, err = p.yes("May research join channels it is not in (their admins can see the account)", false); err != nil {
				return err
			}
		}
		if af.deliver {
			return nil
		}
		af.deliver, err = p.yes("May research send its results to your Saved Messages", false)
		return err
	}
	switch af.profile {
	case access.ReadOnly:
		return chatsQ()
	case access.Reply:
		if err := chatsQ(); err != nil {
			return err
		}
		return sendQ()
	case access.Research:
		return sourcesQ()
	}
	if af.profile != access.Custom {
		return fmt.Errorf("unknown access profile %q", af.profile)
	}
	if af.scopes == "" {
		v, err := p.askValid("Scopes ("+strings.Join(access.AgentScopes(), ", ")+")", "chats,read", func(v string) error {
			for _, sc := range access.SplitList(v) {
				if !slices.Contains(access.AgentScopes(), sc) {
					return fmt.Errorf("%q is not a scope an agent can have", sc)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		af.scopes = v
	}
	scopes := access.SplitList(af.scopes)
	has := func(s string) bool { return slices.Contains(scopes, s) }
	if has("read") {
		if err := chatsQ(); err != nil {
			return err
		}
	}
	if has("send") {
		if err := sendQ(); err != nil {
			return err
		}
	}
	if has("research") && af.sources == "" {
		if af.sources, err = p.askValid("Channels it may research", "", func(v string) error {
			if v == "" {
				return errors.New("name at least one channel")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if has("interact") && af.bots == "" {
		if af.bots, err = p.askValid("Bots it may talk to (@name, comma separated, or * for any)", "", func(v string) error {
			if v == "" {
				return errors.New("name at least one bot")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
