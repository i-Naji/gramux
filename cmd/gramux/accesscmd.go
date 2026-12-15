package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
)

func (c *cli) accessCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("access needs list, add or revoke; run gramux help access")
	}
	switch args[0] {
	case "list":
		fs := c.flags("access list", c.out)
		path := fs.String("config", "", "configuration file")
		if done, err := parse(fs, args[1:]); done {
			return err
		}
		cfg, file, err := c.loadConfig(*path)
		if err != nil {
			return err
		}
		for _, t := range cfg.Tokens {
			st, tf, _ := configfile.CheckToken(file, t.Name, t.SHA256)
			where := map[configfile.TokenState]string{
				configfile.TokenMatches: tf, configfile.TokenMissing: "no token file here",
				configfile.TokenMismatch: "token file does not match", configfile.TokenUnusable: "token file unusable",
			}[st]
			line := fmt.Sprintf("%s\t%s/%s\t%s\t%s", t.Name, t.Tenant, strings.Join(t.Accounts, ","), access.Describe(t), where)
			if !access.IsOwner(t) {
				line += "\ttools " + access.Tools(t.Scopes)
			}
			fmt.Fprintln(c.out, line)
		}
		return nil
	case "add":
		return c.accessAdd(ctx, args[1:])
	case "revoke":
		return c.accessRevoke(ctx, args[1:])
	case "help", "-h", "--help":
		fmt.Fprintln(c.out, help["access"])
		return nil
	}
	return fmt.Errorf("access %s: unknown; use list, add or revoke", args[0])
}

func (c *cli) accessAdd(ctx context.Context, args []string) error {
	fs := c.flags("access add", c.out)
	path := fs.String("config", "", "configuration file")
	accounts := fs.String("account", "", "account(s) the agent may use, comma separated")
	tenant := fs.String("tenant", "", "tenant of the accounts, when an id is in several")
	rotate := fs.Bool("rotate", false, "make a new token; the old one stops working")
	replace := fs.Bool("replace-access", false, "change the permissions of an existing access")
	approvalBot := fs.String("approval-bot", "", "the bot account that posts approval cards to its paired owner (sets approvals.bot)")
	ownerBot := fs.String("owner-bot", "", "the bot account agents reach you through (sets owner_bot)")
	dry := fs.Bool("dry-run", false, "show the change and write nothing")
	var af accessFlags
	af.register(fs)
	name, done, err := parseWithName(fs, args, "a NAME for the access")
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
		return fmt.Errorf("no configuration at %s. Run gramux setup%s first", file, diag.ConfigArg(file, c.getenv))
	}
	t, ids, err := resolveAccounts(doc, *accounts, *tenant)
	if err != nil {
		return err
	}
	if *tenant == "" {
		if _, _, err := doc.Token("", name); err != nil {
			return err
		}
	}
	req, err := af.request(name, t, ids)
	if err != nil {
		return err
	}
	ch := &configfile.Change{Doc: doc, Now: c.now}
	if *ownerBot != "" {
		if err := setBot(doc, doc.Root(), "owner_bot", t, *ownerBot); err != nil {
			return err
		}
	}
	if *approvalBot != "" {
		cards, err := doc.Root().Child("approvals")
		if err != nil {
			return err
		}
		if err := setBot(doc, cards, "bot", t, *approvalBot); err != nil {
			return err
		}
		if err := doc.Root().SetChild("approvals", cards); err != nil {
			return err
		}
	}
	got, err := ensureAccess(ch, req, *rotate, *replace)
	if err != nil {
		return err
	}
	if _, err := doc.Check(); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Access %s (%s): %s.\n", name, got.State, access.Describe(got.Token))
	if slices.Contains(got.Token.Scopes, "chats") {
		fmt.Fprintln(c.out, "It can list every chat with its name, unread count and last activity, and look up public chats. It reads messages only in the chats named.")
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
	fmt.Fprintf(c.out, "Token file: %s\n", got.TokenFile)
	fmt.Fprintf(c.out, "Connect Claude Code (or codex, cursor or manual): gramux mcp add claude --access %s%s\n", name, diag.ConfigArg(file, c.getenv))
	if got.State != "unchanged" || *approvalBot != "" || *ownerBot != "" {
		tokens, err := doc.Tokens()
		if err != nil {
			return err
		}
		c.takeEffect(ctx, file, doc.Listen(), anyOwner(file, tokens))
	}
	return nil
}

func (c *cli) accessRevoke(ctx context.Context, args []string) error {
	fs := c.flags("access revoke", c.out)
	path := fs.String("config", "", "configuration file")
	force := fs.Bool("force", false, "also revoke an owner access")
	tenant := fs.String("tenant", "", "tenant of the access, when the name is in several")
	name, done, err := parseWithName(fs, args, "the NAME of the access")
	if done {
		return err
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	revoke, err := c.revocation(file, *tenant, name, *force)
	if err != nil {
		return err
	}
	return revoke(ctx)
}

// revocation looks an access up and returns what revokes it. The error says
// why it cannot be; nothing has changed then.
func (c *cli) revocation(file, tenant, name string, force bool) (revoke func(context.Context) error, err error) {
	doc, err := configfile.Open(file)
	if err != nil {
		return nil, err
	}
	t, found, err := doc.Token(tenant, name)
	if err != nil {
		return nil, err
	}
	if !found && tenant != "" {
		return nil, fmt.Errorf("there is no access called %s in tenant %s", name, tenant)
	}
	if !found {
		return nil, fmt.Errorf("there is no access called %s", name)
	}
	if access.IsOwner(t) && !force {
		return nil, fmt.Errorf("%s is an owner access; without it accounts cannot be logged in. Pass --force to revoke it anyway", name)
	}
	tokens, err := doc.Tokens()
	if err != nil {
		return nil, err
	}
	owner := anyOwner(file, tokens) // it may be the one that is revoked
	// Accesses of one name in several tenants share the name of a token file.
	// It goes only with the access whose token it holds.
	inFile, _, _ := configfile.CheckToken(file, name, t.SHA256)
	if _, err := doc.RemoveToken(t.Tenant, name); err != nil {
		return nil, err
	}
	_, shared, err := doc.Token("", name)
	shared = shared || err != nil // in several still
	if _, err := doc.Check(); err != nil {
		return nil, fmt.Errorf("the configuration would not be valid without %s: %w", name, err)
	}
	return func(ctx context.Context) error {
		return c.revoked(ctx, doc, name, owner, !shared || inFile == configfile.TokenMatches)
	}, nil
}

// revoked writes a configuration that has an access no more, deletes its token
// file if that is the access's own, and tells the running service.
func (c *cli) revoked(ctx context.Context, doc *configfile.Doc, name, owner string, ownFile bool) error {
	file := doc.Path
	ch := &configfile.Change{Doc: doc, Now: c.now}
	res, err := ch.Commit()
	if err != nil {
		return err
	}
	removed := false
	var fileErr error
	if ownFile {
		// Whatever becomes of the file, the service has to know.
		removed, fileErr = configfile.RemoveTokenFile(file, name)
	}
	fmt.Fprintf(c.out, "Revoked access %s.", name)
	if removed {
		fmt.Fprint(c.out, " Its token file is deleted.")
	}
	fmt.Fprintln(c.out)
	if res.Backup != "" {
		fmt.Fprintf(c.out, "Previous configuration saved as %s.\n", res.Backup)
	}
	fmt.Fprintln(c.out, "Client registrations that used it stay until you remove them: gramux mcp remove CLIENT.")
	c.takeEffect(ctx, file, doc.Listen(), owner)
	return fileErr
}
