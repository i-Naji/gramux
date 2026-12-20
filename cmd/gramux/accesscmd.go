package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/policy"
)

func (c *cli) accessCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("access needs list, show, add, allow, remove, block, unblock, renew or revoke; run gramux help access")
	}
	switch args[0] {
	case "list":
		return c.accessList(args[1:])
	case "show":
		return c.accessShow(ctx, args[1:])
	case "add":
		return c.accessAdd(ctx, args[1:])
	case "revoke":
		return c.accessRevoke(ctx, args[1:])
	case "allow", "remove", "block", "unblock":
		return c.accessChange(ctx, args[0], args[1:])
	case "renew":
		return c.accessRenew(ctx, args[1:])
	case "help", "-h", "--help":
		fmt.Fprintln(c.out, help["access"])
		return nil
	}
	return fmt.Errorf("access %s: unknown; use list, show, add, allow, remove, block, unblock, renew or revoke", args[0])
}

// warnEvery says what an access that now reaches every chat takes in that its
// owner may not think of.
func warnEvery(w io.Writer, before, t config.Token) {
	became := func(was, is []string) bool {
		return slices.Contains(is, policy.Every) && !slices.Contains(was, policy.Every)
	}
	if became(before.ReadChats, t.ReadChats) && !slices.Contains(t.ReadChats, policy.LoginCodes) {
		fmt.Fprintf(w, "Telegram's own chat, %s, stays closed: login codes arrive there. Only naming it opens it.\n", policy.LoginCodes)
	}
	if became(before.SendTo, t.SendTo) && !slices.Contains(t.Approve, policy.ClassSend) {
		fmt.Fprintln(w, "It can write to anyone as this account without asking you. --approve send makes each message wait for your approval.")
	}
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
		return c.missingConfig(file, *path)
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
		fmt.Fprintln(c.out, "It can list every chat with its name, unread count and last activity, and look up public chats. It reads messages only in the chats it may read.")
	}
	warnEvery(c.out, config.Token{}, got.Token)
	for _, s := range got.Unblocked {
		fmt.Fprintln(c.out, s)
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
		if !c.takeEffect(ctx, file, doc.Listen(), anyOwner(file, tokens)) && got.State != "new" {
			return errQuiet // what it had, or its old token, still works there
		}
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
	if !c.takeEffect(ctx, file, doc.Listen(), owner) && fileErr == nil {
		return errQuiet // it still works at the service
	}
	return fileErr
}
