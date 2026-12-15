package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
)

// clientFlags are shared by mcp add and remove.
type clientFlags struct {
	path, accessName, name, file *string
	dry                          *bool
}

func (c *cli) mcpClientFlags(cmd string) (*flag.FlagSet, clientFlags) {
	fs := c.flags("mcp "+cmd, c.out)
	f := clientFlags{
		path:       fs.String("config", "", "configuration file"),
		accessName: fs.String("access", "", "the access whose token the registration uses (default: the client's name)"),
		name:       fs.String("name", clients.DefaultName, "the name of the registration in the client"),
		file:       fs.String("file", "", "cursor: the mcp.json to edit (default ~/.cursor/mcp.json)"),
		dry:        fs.Bool("dry-run", false, "show what would be run or written and do nothing"),
	}
	return fs, f
}

func (c *cli) home() string {
	if h := c.getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func (c *cli) mcpAdd(ctx context.Context, args []string) error {
	fs, f := c.mcpClientFlags("add")
	tools := fs.String("tools", "", "tool sets to offer (default: what the access can use)")
	account := fs.String("account", "", "bind the registration to one account (default: the access's only account)")
	replace := fs.Bool("replace", false, "replace a registration of the same name that gramux did not make")
	id, done, err := parseWithName(fs, args, "a client: codex, claude, cursor or manual")
	if done {
		return err
	}
	cfg, file, err := c.loadConfig(*f.path)
	if err != nil {
		return err
	}
	name := *f.accessName
	if name == "" {
		if id == "manual" {
			return errors.New("mcp add manual needs --access NAME")
		}
		name = id
	}
	var t config.Token
	found := false
	for _, tok := range cfg.Tokens {
		if tok.Name == name {
			t, found = tok, true
		}
	}
	if !found {
		return fmt.Errorf("there is no access called %s; make one with gramux access add %s --account ID --chats …%s, or pass --access", name, name, diag.ConfigArg(file, c.getenv))
	}
	if st, _, err := configfile.CheckToken(file, t.Name, t.SHA256); st != configfile.TokenMatches {
		if err == nil {
			err = errors.New("missing or not matching")
		}
		return fmt.Errorf("the token file of access %s is not usable (%v). Repeat gramux access add %s%s with the same permissions and --rotate", name, err, name, diag.ConfigArg(file, c.getenv))
	}
	reg, err := c.registration(file, cfg.Listen, t, *f.name, *tools, *account)
	if err != nil {
		return err
	}
	if id == "manual" {
		fmt.Fprint(c.out, clients.Manual(reg))
		return nil
	}
	return c.registerClient(ctx, id, reg, *f.file, clients.Options{DryRun: *f.dry, Replace: *replace})
}

// registerClient adds reg to a client and prints what happened, with the
// manual entries when it cannot be done.
func (c *cli) registerClient(ctx context.Context, id string, reg clients.Registration, cursorFile string, o clients.Options) error {
	cl, err := clients.New(id, c.runner, c.home(), cursorFile)
	if err != nil {
		return err
	}
	out, err := cl.Add(ctx, reg, o)
	if !c.interactive || o.DryRun || err != nil {
		for _, s := range out.Steps {
			fmt.Fprintf(c.out, "  %s\n", s)
		}
	}
	if err != nil {
		fmt.Fprintf(c.out, "%s: %v\n", id, err)
		if !errors.Is(err, clients.ErrConflict) {
			fmt.Fprintf(c.out, "\nRegister it by hand instead:\n\n%s", clients.Manual(reg))
		}
		return errQuiet
	}
	fmt.Fprintln(c.out, out.Message)
	if out.Done && !c.interactive {
		fmt.Fprintf(c.out, "Restart %s, or start a new session, to load it. It needs gramux serve running.\n", id)
	}
	return nil
}

func (c *cli) mcpRemove(ctx context.Context, args []string) error {
	fs, f := c.mcpClientFlags("remove")
	alsoRevoke := fs.Bool("revoke", false, "also revoke the access and delete its token")
	tenant := fs.String("tenant", "", "with --revoke: tenant of the access, when the name is in several")
	force := fs.Bool("force", false, "remove the registration even if gramux did not make it")
	id, done, err := parseWithName(fs, args, "a client: codex, claude or cursor")
	if done {
		return err
	}
	file, err := c.configPath(*f.path)
	if err != nil {
		return err
	}
	name := *f.accessName
	if name == "" {
		name = id
	}
	var revoke func(context.Context) error
	if *alsoRevoke {
		// First, so that nothing is removed if it cannot be revoked.
		if revoke, err = c.revocation(file, *tenant, name, false); err != nil {
			return fmt.Errorf("nothing was removed: %w", err)
		}
	}
	// What our entry looks like, to recognise it; the configuration may be
	// gone already.
	exe, _ := c.executable()
	tf, _ := configfile.TokenPath(file, name)
	reg := clients.Registration{Name: *f.name, Command: exe, TokenFile: tf}
	cl, err := clients.New(id, c.runner, c.home(), *f.file)
	if err != nil {
		return err
	}
	out, err := cl.Remove(ctx, reg, clients.Options{DryRun: *f.dry, Replace: *force})
	for _, s := range out.Steps {
		fmt.Fprintf(c.out, "  %s\n", s)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, out.Message)
	if *f.dry {
		return nil
	}
	if revoke != nil {
		return revoke(ctx)
	}
	fmt.Fprintf(c.out, "Access %s and its token are kept; revoke them with gramux access revoke %s%s.\n", name, name, diag.ConfigArg(file, c.getenv))
	return nil
}
