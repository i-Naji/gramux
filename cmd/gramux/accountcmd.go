package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
)

func (c *cli) accountCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("account needs list, add or remove; run gramux help account")
	}
	switch args[0] {
	case "list":
		fs := c.flags("account list", c.out)
		path := fs.String("config", "", "configuration file")
		if done, err := parse(fs, args[1:]); done {
			return err
		}
		cfg, file, err := c.loadConfig(*path)
		if err != nil {
			return err
		}
		lines, _ := diag.Summary(ctx, c.diagOptions(file, time.Second))
		for _, l := range lines {
			if strings.HasPrefix(l, "account") {
				fmt.Fprintln(c.out, strings.TrimSpace(strings.TrimPrefix(l, "account")))
			}
		}
		for _, a := range cfg.AccountList {
			var who []string
			for _, t := range cfg.Tokens {
				if t.Tenant == a.Tenant && slices.Contains(t.Accounts, a.ID) {
					who = append(who, t.Name)
				}
			}
			fmt.Fprintf(c.out, "  %s/%s is usable by: %s\n", a.Tenant, a.ID, strings.Join(who, ", "))
		}
		return nil
	case "remove":
		return c.accountRemove(ctx, args[1:])
	case "add":
		return c.accountAdd(ctx, args[1:])
	case "help", "-h", "--help":
		fmt.Fprintln(c.out, help["account"])
		return nil
	}
	return fmt.Errorf("account %s: unknown; use list, add or remove", args[0])
}

func (c *cli) accountAdd(ctx context.Context, args []string) error {
	fs := c.flags("account add", c.out)
	path := fs.String("config", "", "configuration file")
	tenant := fs.String("tenant", "", "tenant of the account (default: the configuration's only tenant)")
	dry := fs.Bool("dry-run", false, "show the change and write nothing")
	var auth authFlags
	auth.register(fs)
	id, done, err := parseWithName(fs, args, "an account ID")
	if done {
		return err
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	if !doc.Exists {
		return c.missingConfig(file, *path)
	}
	accounts, err := doc.Accounts()
	if err != nil {
		return err
	}
	if *tenant == "" {
		tenants := map[string]bool{}
		for _, a := range accounts {
			tenants[a.Tenant] = true
		}
		if len(tenants) != 1 {
			return errors.New("name the account's tenant with --tenant")
		}
		for t := range tenants {
			*tenant = t
		}
	}
	var a config.Account
	if doc.Engine() == config.EngineFixture {
		if auth.given() || auth.mode != "" {
			return errors.New("fixture accounts need no authorization; leave out --qr, --tdata, --session-file and --mode")
		}
		a = config.Account{Tenant: *tenant, ID: id}
		if err := configfile.CheckName("account", id); err != nil {
			return err
		}
	} else {
		if !auth.given() && c.interactive {
			if err := configfile.CheckName("account", id); err != nil {
				return err
			}
			if auth, err = c.askAuth(c.prompter(), *tenant, id, auth.mode); err != nil {
				return err
			}
		}
		if a, err = auth.account(*tenant, id); err != nil {
			return err
		}
	}
	ch := &configfile.Change{Doc: doc, Now: c.now}
	if err := doc.AddAccount(a); err != nil {
		return err
	}
	owner, ownerState, err := ensureOwner(ch, *tenant, &a)
	if err != nil {
		return err
	}
	if _, err := doc.Check(); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Account %s/%s: %s.\n", a.Tenant, a.ID, describeAccount(a, doc.Engine()))
	switch ownerState {
	case "new", "updated":
		fmt.Fprintf(c.out, "Owner access %s will connect it.\n", owner)
	case "elsewhere":
		fmt.Fprintf(c.out, "Owner access %s keeps its token outside %s; add %s to its accounts yourself to log it in.\n", owner, configfile.TokenDir(file), a.ID)
	}
	if *dry {
		fmt.Fprintln(c.out, "Dry run: nothing written.")
		return nil
	}
	res, err := ch.Commit()
	if err != nil {
		return err
	}
	if res.Backup != "" {
		fmt.Fprintf(c.out, "Previous configuration saved as %s.\n", res.Backup)
	}
	if err := c.connectNew(ctx, doc, a, owner, ownerState != "elsewhere", auth.phone); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "To let an agent use it: gramux access add NAME --account %s%s --chats IDS\n", a.ID, diag.ConfigArg(file, c.getenv))
	return nil
}

// resolveAccounts picks the tenant and accounts for an access: those named,
// or the fixture's account. A live account is never chosen silently.
func resolveAccounts(doc *configfile.Doc, names, tenant string) (string, []string, error) {
	accounts, err := doc.Accounts()
	if err != nil {
		return "", nil, err
	}
	ids := access.SplitList(names)
	if len(ids) == 0 {
		if doc.Engine() == config.EngineFixture && len(accounts) == 1 {
			return accounts[0].Tenant, []string{accounts[0].ID}, nil
		}
		var all []string
		for _, a := range accounts {
			all = append(all, a.Tenant+"/"+a.ID)
		}
		return "", nil, fmt.Errorf("name the account(s) the agent may use with --account (configured: %s)", strings.Join(all, ", "))
	}
	for _, id := range ids {
		var tenants []string
		for _, a := range accounts {
			if a.ID == id && (tenant == "" || a.Tenant == tenant) {
				tenants = append(tenants, a.Tenant)
			}
		}
		switch {
		case len(tenants) == 0:
			return "", nil, fmt.Errorf("account %s is not configured; add it with gramux account add %s", id, id)
		case len(tenants) > 1:
			return "", nil, fmt.Errorf("account %s is in several tenants; name one with --tenant", id)
		case tenant == "":
			tenant = tenants[0]
		case tenant != tenants[0]:
			return "", nil, errors.New("one access serves one tenant; name accounts of the same tenant")
		}
	}
	return tenant, ids, nil
}

// setBot sets the bot of a tenant under key: just the bot where the file has
// one tenant, else its entry in the map of tenants.
func setBot(doc *configfile.Doc, in *configfile.Object, key, tenant, bot string) error {
	accounts, err := doc.Accounts()
	if err != nil {
		return err
	}
	raw, _ := in.Raw(key)
	isMap := strings.HasPrefix(string(raw), "{")
	if !isMap && !slices.ContainsFunc(accounts, func(a config.Account) bool { return a.Tenant != tenant }) {
		return in.Set(key, bot)
	}
	if !isMap {
		in.Delete(key) // one bot for several tenants is not valid
	}
	bots, err := in.Child(key)
	if err != nil {
		return err
	}
	if err := bots.Set(tenant, bot); err != nil {
		return err
	}
	return in.SetChild(key, bots)
}
