package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/policy"
)

// accessList is a table with a line for each access. access show has the rest.
func (c *cli) accessList(args []string) error {
	fs := c.flags("access list", c.out)
	path := fs.String("config", "", "configuration file")
	if done, err := parse(fs, args); done {
		return err
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	tenants := slices.ContainsFunc(cfg.Tokens, func(t config.Token) bool { return t.Tenant != cfg.Tokens[0].Tenant })
	var problems []string
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tACCOUNTS\tREADS\tSENDS TO\tALSO\tENDS")
	for _, t := range cfg.Tokens {
		accounts := strings.Join(t.Accounts, ",")
		if tenants {
			accounts = t.Tenant + "/" + accounts
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, accounts, brief(t.ReadChats, t.ReadBlocks), brief(t.SendTo, t.SendBlocks), also(t), c.ends(t))
		if p := tokenProblem(file, t); p != "" {
			problems = append(problems, t.Name+": "+p)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, p := range problems {
		fmt.Fprintln(c.out, p)
	}
	fmt.Fprintln(c.out, "\nAll of one access: gramux access show NAME")
	return nil
}

// brief is a list of chats in a few words.
func brief(list, blocks []string) string {
	s := "-"
	switch {
	case slices.Contains(list, policy.Every):
		s = "all"
	case len(list) == 1:
		s = list[0]
	case len(list) > 1:
		s = fmt.Sprintf("%d named", len(list))
	}
	if len(blocks) > 0 {
		s += fmt.Sprintf(", %d blocked", len(blocks))
	}
	return s
}

// also are the scopes that the two lists of chats do not show.
func also(t config.Token) string {
	if access.IsOwner(t) {
		return "connects accounts"
	}
	rest := slices.DeleteFunc(slices.Clone(t.Scopes), func(s string) bool {
		return s == policy.ScopeChats || s == policy.ScopeRead || s == policy.ScopeSend
	})
	if len(rest) == 0 {
		return "-"
	}
	return strings.Join(rest, ",")
}

// ends says when an access stops working.
func (c *cli) ends(t config.Token) string {
	at, err := time.Parse(time.RFC3339, t.ExpiresAt)
	if err != nil {
		return "never"
	}
	if !at.After(c.now()) {
		return "ended " + at.Local().Format("2006-01-02 15:04")
	}
	return at.Local().Format("2006-01-02 15:04")
}

func tokenProblem(file string, t config.Token) string {
	st, _, _ := configfile.CheckToken(file, t.Name, t.SHA256)
	return map[configfile.TokenState]string{
		configfile.TokenMissing: "no token file here", configfile.TokenMismatch: "its token file holds another token", configfile.TokenUnusable: "its token file cannot be used",
	}[st]
}

// accessShow tells all of one access, each chat and block by name.
func (c *cli) accessShow(ctx context.Context, args []string) error {
	fs := c.flags("access show", c.out)
	path := fs.String("config", "", "configuration file")
	tenant := fs.String("tenant", "", "tenant of the access, when the name is in several")
	name, done, err := parseWithName(fs, args, "the NAME of the access")
	if done {
		return err
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	t, found, err := doc.Token(*tenant, name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("there is no access called %s; gramux access list shows them", name)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	row := func(what, is string) { fmt.Fprintf(tw, "  %s\t%s\n", what, is) }
	chats := func(list []string, none string) string {
		if len(list) == 0 {
			return none
		}
		named := slices.Clone(list)
		for i, v := range named {
			if v == policy.Every {
				named[i] = "all (also later chats)"
				if !slices.Contains(list, policy.LoginCodes) {
					named[i] = "all (also later chats, but not " + policy.LoginCodes + ", where login codes arrive)"
				}
			}
		}
		return strings.Join(named, ", ")
	}
	fmt.Fprintf(c.out, "Access %s\n", name)
	row("accounts", strings.Join(t.Accounts, ", "))
	if access.IsOwner(t) {
		row("may", "connect accounts, for you; agents get their own access")
	} else {
		row("reads", chats(t.ReadChats, "no chat"))
		row("sends to", chats(t.SendTo, "no chat"))
		row("blocked to read", chats(t.ReadBlocks, "-"))
		row("blocked to send", chats(t.SendBlocks, "-"))
		if slices.Contains(t.Scopes, policy.ScopeChats) {
			row("chat list", "sees every chat's name, also of blocked ones")
		}
		if t.Sources != nil {
			row("researches", strings.Join(*t.Sources, ", "))
		}
		if len(t.Bots) > 0 {
			row("talks to bots", strings.ReplaceAll(strings.Join(t.Bots, ", "), policy.Every, "all"))
		}
		row("also", also(t))
		if len(t.Approve) > 0 {
			where := "everywhere"
			if len(t.ApproveChats) > 0 {
				where = "in " + strings.Join(t.ApproveChats, ", ")
			}
			row("asks you before", strings.Join(t.Approve, ", ")+" "+where)
		}
		if l := access.Limits(t); l != "" {
			row("at most", l)
		}
		row("tools", access.Tools(t.Scopes))
	}
	row("ends", c.ends(t))
	st := tokenProblem(file, t)
	if st == "" {
		_, st, _ = configfile.CheckToken(file, name, t.SHA256)
	}
	row("token file", st)
	row("service", c.inService(ctx, cfg, file, t))
	return tw.Flush()
}

// inService says whether the running service goes by this form of the access.
func (c *cli) inService(ctx context.Context, cfg *config.Config, file string, t config.Token) string {
	if !c.running(cfg.Listen) {
		return "not running; it takes this up when it starts"
	}
	unknown := "running; it does not say whether it uses this form"
	tokens := slices.DeleteFunc(slices.Clone(cfg.Tokens), func(o config.Token) bool { return o.Tenant != t.Tenant })
	owner := anyOwner(file, tokens)
	if owner == "" {
		return unknown
	}
	have := diag.Accesses(ctx, diag.BaseURL(cfg.Listen), owner)
	if have == nil {
		return unknown
	}
	for _, g := range cfg.Grants() {
		if g.Tenant != t.Tenant || g.Name != t.Name {
			continue
		}
		for _, a := range have {
			if a.Name == t.Name && a.Digest == policy.GrantDigest(g) && a.Expires.Equal(g.Expires) {
				return "uses this form now"
			}
		}
	}
	return "still uses an older form. " + c.restartHow(file) + " to apply this one"
}
