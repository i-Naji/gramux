package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/skill"
	"github.com/i-Naji/gramux/internal/version"
)

func (c *cli) accountCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("account needs list or add; run gramux help account")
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
		lines, _ := diag.Summary(ctx, file, time.Second)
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
	case "add":
		return c.accountAdd(args[1:])
	case "help", "-h", "--help":
		fmt.Fprintln(c.out, help["account"])
		return nil
	}
	return fmt.Errorf("account %s: unknown; use list or add", args[0])
}

func (c *cli) accountAdd(args []string) error {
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
		return fmt.Errorf("no configuration at %s; run gramux setup first", file)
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
	} else if a, err = auth.account(*tenant, id); err != nil {
		return err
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
	fmt.Fprintln(c.out, "No agent can use it yet: give access with gramux access add NAME --account "+a.ID+" ….")
	if doc.Engine() == config.EngineGotd && a.Session == nil {
		fmt.Fprintf(c.out, "After (re)starting serve, connect it with: gramux login --account %s%s\n", a.ID, c.configArg(file))
	}
	c.restartNote(doc.Listen())
	return nil
}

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
		return fmt.Errorf("no configuration at %s; run gramux setup first", file)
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
		fmt.Fprintln(c.out, "It can list every chat's name and unread count and look up public chats; it reads messages only in the chats named.")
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
	fmt.Fprintf(c.out, "Register it: gramux mcp add codex|claude|cursor|manual --access %s%s\n", name, c.configArg(file))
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
		return fmt.Errorf("there is no access called %s; make one with gramux access add %s --account ID --chats …%s, or pass --access", name, name, c.configArg(file))
	}
	if st, _, err := configfile.CheckToken(file, t.Name, t.SHA256); st != configfile.TokenMatches {
		if err == nil {
			err = errors.New("missing or not matching")
		}
		return fmt.Errorf("the token file of access %s is not usable (%v); rotate it with gramux access add %s --rotate …", name, err, name)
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
	fmt.Fprintf(c.out, "Access %s and its token are kept; revoke them with gramux access revoke %s%s.\n", name, name, c.configArg(file))
	return nil
}

func (c *cli) skillCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("skill needs install or uninstall; run gramux help skill")
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(c.out, help["skill"])
		return nil
	}
	if args[0] != "install" && args[0] != "uninstall" {
		return fmt.Errorf("skill %s: unknown; use install or uninstall", args[0])
	}
	fs := c.flags("skill "+args[0], c.out)
	ids := fs.String("client", "", "codex, claude, or both: their user skills directories")
	dir := fs.String("dir", "", "a skills directory; the skill goes in DIR/telegram")
	force := fs.Bool("force", false, "also replace or remove files edited since installation")
	if done, err := parse(fs, args[1:]); done {
		return err
	}
	targets, err := c.skillTargets(*ids, *dir)
	if err != nil {
		return err
	}
	failed := false
	for _, t := range targets {
		var rep skill.Report
		if args[0] == "install" {
			rep, err = skill.Install(gramux.Skill(), t, version.Version, *force)
		} else {
			rep, err = skill.Uninstall(t, *force)
		}
		if err != nil {
			fmt.Fprintf(c.out, "%s: %v\n", t, err)
			failed = true
			continue
		}
		fmt.Fprintf(c.out, "%s %s:\n%s", args[0], rep.Dir, rep)
		if len(rep.Kept) > 0 {
			fmt.Fprintln(c.out, "  Edited files were kept; pass --force to replace or remove them.")
		}
	}
	if failed {
		return errQuiet
	}
	return nil
}

func (c *cli) skillTargets(ids, dir string) ([]string, error) {
	var out []string
	if dir != "" {
		d, err := absPath(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	known := skill.Targets(c.home())
	for _, id := range access.SplitList(ids) {
		d, ok := known[id]
		if !ok {
			return nil, fmt.Errorf("--client %s: skills install for codex or claude; use --dir for others", id)
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil, errors.New("choose where: --client codex,claude or --dir DIR")
	}
	return out, nil
}

func (c *cli) statusCmd(ctx context.Context, args []string) error {
	fs := c.flags("status", c.out)
	path := fs.String("config", "", "configuration file")
	if done, err := parse(fs, args); done {
		return err
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	lines, failed := diag.Summary(ctx, file, 2*time.Second)
	for _, l := range lines {
		fmt.Fprintln(c.out, l)
	}
	if failed {
		return errQuiet
	}
	return nil
}

func (c *cli) doctorCmd(ctx context.Context, args []string) error {
	fs := c.flags("doctor", c.out)
	path := fs.String("config", "", "configuration file")
	o := diag.Options{}
	fs.StringVar(&o.Access, "access", "", "the agent access to check (default: the only one)")
	fs.StringVar(&o.TokenFile, "token-file", "", "the agent's token file, when it is not in the tokens directory")
	fs.StringVar(&o.Tools, "tools", "", "tool selection to check (default: what the access can use)")
	fs.StringVar(&o.Account, "account", "", "account binding to check")
	fs.BoolVar(&o.LoginState, "login-state", false, "also ask each account's login state (may connect idle accounts)")
	fs.DurationVar(&o.Timeout, "timeout", 5*time.Second, "limit for each call")
	if done, err := parse(fs, args); done {
		return err
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	o.ConfigPath, o.Getenv = file, c.getenv
	if o.TokenFile != "" {
		if o.TokenFile, err = absPath(o.TokenFile); err != nil {
			return err
		}
	}
	checks := diag.Doctor(ctx, o)
	diag.Write(c.out, checks)
	if diag.Failed(checks) {
		fmt.Fprintln(c.out, "\nSome required checks did not pass.")
		return errQuiet
	}
	fmt.Fprintln(c.out, "\nAll required checks passed.")
	return nil
}
