package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

type setupFlags struct {
	path, listen, tenant, account, accessName, clientIDs, regName, cursorFile, skillDir string
	nonInteractive, fixture, live, skill, rotate, replace, dry, start, yes, service     bool
	auth                                                                                authFlags
	af                                                                                  accessFlags
}

// setup is the plan being made.
type setup struct {
	f          *setupFlags
	file       string
	doc        *configfile.Doc
	ch         *configfile.Change
	newAccount *config.Account
	tenant     string
	accounts   []string
	req        access.Request
	names      map[string]string // client → access name; "" for no client
	outcomes   []accessOutcome
	owner      string
	ownerState string
	regs       []clientReg
	skillDirs  []string
	api        setupAPI
}

// setupAPI is what setup does with the Telegram API ID and hash.
type setupAPI struct {
	id               int    // the ID that will be in the configuration
	idNew            bool   // setup adds or changes it
	hashFile         string // the private file that holds the hash
	hashNew, hashHas bool   // setup writes it; it is there already
}

type clientReg struct {
	id  string
	reg clients.Registration
}

func (c *cli) setupCmd(ctx context.Context, args []string) error {
	f := &setupFlags{}
	fs := c.flags("setup", c.out)
	fs.StringVar(&f.path, "config", "", "configuration file (default ~/.config/gramux/config.json)")
	fs.BoolVar(&f.nonInteractive, "non-interactive", false, "ask nothing: take every choice from flags")
	fs.BoolVar(&f.fixture, "fixture", false, "new instance on the built-in fixture; no network")
	fs.BoolVar(&f.live, "live", false, "new instance for real Telegram accounts")
	fs.StringVar(&f.listen, "listen", "", "new instance: loopback address and port (default 127.0.0.1:8787)")
	fs.StringVar(&f.tenant, "tenant", "", "tenant of the accounts (new live default: home)")
	fs.StringVar(&f.account, "account", "", "account(s) the agent may use; with --qr, --tdata or --session-file, a new account")
	fs.StringVar(&f.accessName, "access-name", "", "name of the agent's access (default: the client's name, or agent)")
	fs.StringVar(&f.clientIDs, "client", "", "register with these clients: codex, claude, cursor (default none)")
	fs.StringVar(&f.regName, "name", clients.DefaultName, "name of the registration in the clients")
	fs.StringVar(&f.cursorFile, "cursor-file", "", "Cursor's mcp.json (default ~/.cursor/mcp.json)")
	fs.BoolVar(&f.skill, "skill", false, "install the telegram skill for the codex and claude clients chosen")
	fs.StringVar(&f.skillDir, "skill-dir", "", "install the telegram skill into DIR/telegram")
	fs.BoolVar(&f.rotate, "rotate", false, "make new tokens for existing access")
	fs.BoolVar(&f.replace, "replace-access", false, "change the permissions of existing access")
	fs.BoolVar(&f.dry, "dry-run", false, "show the plan and write nothing")
	fs.BoolVar(&f.start, "start", false, "start the service in this terminal afterwards; with --non-interactive only for --fixture")
	fs.BoolVar(&f.service, "service", false, "afterwards, run the service in the background now and at every login (gramux service install)")
	fs.BoolVar(&f.yes, "yes", false, "interactive: skip the final confirmation")
	f.auth.register(fs)
	f.af.register(fs)
	if done, err := parse(fs, args); done {
		return err
	}
	if f.start && f.service {
		return errors.New("--start runs Gramux in this terminal and --service in the background; choose one")
	}
	interactive := c.interactive && !f.nonInteractive
	file, err := c.configPath(f.path)
	if err != nil {
		return err
	}
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	var p *prompter
	if interactive {
		p = c.prompter()
		fmt.Fprintln(c.out, "Connect your agent to Telegram.")
	}
	if !doc.Exists {
		if file, err = c.setupWhichConfig(file, f.path, p); err != nil {
			return err
		}
		if doc, err = configfile.Open(file); err != nil {
			return err
		}
	}
	s := &setup{f: f, file: file, doc: doc, ch: &configfile.Change{Doc: doc, Now: c.now}}
	if err := c.setupInstance(s, p); err != nil {
		return err
	}
	if err := c.setupAPICreds(s, p); err != nil {
		return err
	}
	if err := c.setupAccess(s, p); err != nil {
		return err
	}
	if err := c.setupClients(s, p); err != nil {
		return err
	}
	if _, err := doc.Check(); err != nil {
		return fmt.Errorf("the resulting configuration would not load: %w", err)
	}
	for id, name := range s.names {
		if id == "" {
			continue
		}
		for _, o := range s.outcomes {
			if o.Token.Name == name {
				reg, err := c.registration(file, doc.Listen(), o.Token, f.regName, "", "")
				if err != nil {
					return err
				}
				s.regs = append(s.regs, clientReg{id, reg})
			}
		}
	}
	slices.SortFunc(s.regs, func(a, b clientReg) int { return strings.Compare(a.id, b.id) })
	c.preview(s, interactive && !f.dry)
	if f.dry {
		fmt.Fprintln(c.out, "\nDry run: nothing written.")
		return nil
	}
	if interactive && !f.yes {
		ok, err := p.yes("\nWrite these changes", false)
		if err != nil {
			return err
		}
		if !ok {
			return errCancelled
		}
	}
	return c.applySetup(ctx, s, p)
}

// setupWhichConfig keeps setup from beginning a second configuration when the
// default one is missing but another sits beside it: interactively it offers
// that one, otherwise it stops and names it.
func (c *cli) setupWhichConfig(file, flag string, p *prompter) (string, error) {
	if flag != "" || c.getenv(configfile.EnvConfig) != "" {
		return file, nil
	}
	others := configfile.Others(file)
	if len(others) == 0 {
		return file, nil
	}
	if p == nil {
		return "", fmt.Errorf("%w. To begin a separate configuration there anyway, pass --config %s", c.missingConfig(file, flag), configfile.Quote(file))
	}
	options := make([]string, 0, len(others)+1)
	for _, o := range others {
		options = append(options, fmt.Sprintf("Use %s (%s)", o.Path, plural(o.Accounts, "account")))
	}
	options = append(options, "Begin a new configuration at "+file)
	i, err := p.choose(fmt.Sprintf("There is no %s, but there is a Gramux configuration beside it.", filepath.Base(file)), options, 0)
	if err != nil {
		return "", err
	}
	if i < len(others) {
		fmt.Fprintf(c.out, "Next time, pass --config %s or set %s to it.\n", configfile.Quote(others[i].Path), configfile.EnvConfig)
		return others[i].Path, nil
	}
	return file, nil
}

// setupInstance opens or starts the configuration and adds a new account.
func (c *cli) setupInstance(s *setup, p *prompter) error {
	f, doc := s.f, s.doc
	if f.fixture && f.live {
		return errors.New("choose --fixture or --live, not both")
	}
	if doc.Exists {
		engine := doc.Engine()
		if f.fixture && engine != config.EngineFixture || f.live && engine != config.EngineGotd {
			return fmt.Errorf("%s already configures the %s engine; use another --config for a new instance", s.file, engine)
		}
		if f.listen != "" && f.listen != doc.Listen() {
			return fmt.Errorf("%s already listens on %s; change listen in the file to move it", s.file, doc.Listen())
		}
		if _, err := doc.Check(); err != nil {
			return fmt.Errorf("the existing configuration does not load, so setup leaves it alone: %w", err)
		}
		accounts, _ := doc.Accounts()
		if p != nil {
			fmt.Fprintf(c.out, "Using %s (%d accounts)\n", s.file, len(accounts))
		}
		if engine == config.EngineGotd {
			return c.setupNewLiveAccount(s, p, false)
		}
		return nil
	}
	engine := ""
	switch {
	case f.fixture:
		engine = config.EngineFixture
	case f.live:
		engine = config.EngineGotd
	case p != nil:
		i, err := p.choose("What do you want to connect?", []string{
			"My Telegram account",
			"Sample chats for an offline demo",
		}, 0)
		if err != nil {
			return err
		}
		engine = []string{config.EngineGotd, config.EngineFixture}[i]
	default:
		return fmt.Errorf("no configuration at %s: choose --fixture for an offline instance or --live for real accounts", s.file)
	}
	listen := f.listen
	if listen == "" {
		listen = "127.0.0.1:8787"
	}
	root := doc.Root()
	_ = root.Set("listen", listen)
	_ = root.Set("database", "data/gramux.db")
	if engine == config.EngineGotd {
		_ = root.Set("sessions", "data/sessions")
	}
	_ = root.Set("engine", engine)
	_ = root.Set("accounts", []any{})
	_ = root.Set("tokens", []any{})
	if engine == config.EngineFixture {
		if f.auth.given() || f.auth.mode != "" {
			return errors.New("the fixture needs no account authorization; leave out --qr, --tdata, --session-file and --mode")
		}
		if f.tenant != "" && f.tenant != "T1" {
			return errors.New("the fixture serves tenant T1")
		}
		if ids := access.SplitList(f.account); len(ids) > 0 && !slices.Equal(ids, []string{"U1"}) {
			return errors.New("the fixture serves account U1")
		}
		a := config.Account{Tenant: "T1", ID: "U1"}
		s.newAccount = &a
		return doc.AddAccount(a)
	}
	return c.setupNewLiveAccount(s, p, true)
}

// setupNewLiveAccount adds a live account: always for a new instance, on
// request for an existing one.
func (c *cli) setupNewLiveAccount(s *setup, p *prompter, required bool) error {
	f := s.f
	accounts, err := s.doc.Accounts()
	if err != nil {
		return err
	}
	if p == nil || f.auth.given() || (!required && f.account != "") {
		if !f.auth.given() {
			if required {
				return errors.New("a new live instance needs an account: --account ID with --qr, --tdata DIR or --session-file FILE")
			}
			return nil
		}
		ids := access.SplitList(f.account)
		if len(ids) != 1 {
			return errors.New("name the one new account with --account ID")
		}
		tenant := f.tenant
		if tenant == "" {
			tenant = "home"
			if len(accounts) > 0 {
				tenant = accounts[0].Tenant
			}
		}
		a, err := f.auth.account(tenant, ids[0])
		if err != nil {
			return err
		}
		s.newAccount = &a
		return s.doc.AddAccount(a)
	}
	if !required {
		add, err := p.yes("Add another Telegram account", false)
		if err != nil || !add {
			return err
		}
	}
	tenant := f.tenant
	if tenant == "" {
		tenant = "home"
		if len(accounts) > 0 {
			tenant, err = p.askValid("Account group (tenant)", accounts[0].Tenant, func(v string) error { return configfile.CheckName("tenant", v) })
			if err != nil {
				return err
			}
		}
	}
	id := f.account
	if id == "" {
		id, err = p.askValid("Account name", "main", func(v string) error {
			if err := configfile.CheckName("account", v); err != nil {
				return err
			}
			for _, a := range accounts {
				if a.Tenant == tenant && a.ID == v {
					return fmt.Errorf("%s/%s is already configured", tenant, v)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	how, err := p.choose("How do you want to sign in?", []string{
		"QR code (scan with the Telegram app)",
		"Telegram Desktop session (tdata folder)",
		"Session string file",
		"A bot (token from @BotFather): agents act as the bot, not as you",
	}, 0)
	if err != nil {
		return err
	}
	auth := authFlags{mode: f.auth.mode}
	switch how {
	case 0:
		auth.qr = true
	case 1:
		if auth.tdata, err = p.askValid("Path of the tdata folder", "", func(v string) error {
			d, err := absPath(v)
			if err != nil {
				return err
			}
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				return fmt.Errorf("%s is not a folder", d)
			}
			return nil
		}); err != nil {
			return err
		}
		n, err := p.askValid("Which account of that folder, from 0", "0", func(v string) error {
			if n, err := strconv.Atoi(v); err != nil || n < 0 {
				return errors.New("a number from 0")
			}
			return nil
		})
		if err != nil {
			return err
		}
		auth.tdataAccount, _ = strconv.Atoi(n)
		if auth.passcode, err = p.askValid("File holding Telegram Desktop's local passcode (empty if none)", "", func(v string) error {
			if v == "" {
				return nil
			}
			fp, err := absPath(v)
			if err != nil {
				return err
			}
			return refuseOpen("the file", fp)
		}); err != nil {
			return err
		}
		fmt.Fprintln(c.out, sharedLogin)
	case 2:
		if auth.sessionStr, err = p.askValid("Path of the session string file", "", func(v string) error {
			fp, err := absPath(v)
			if err != nil {
				return err
			}
			_, err = authFlags{sessionStr: fp}.account(tenant, id)
			return err
		}); err != nil {
			return err
		}
		fmt.Fprintln(c.out, sharedLogin)
	case 3:
		fmt.Fprintln(c.out, "Save the token from @BotFather in a file that only you can read. Gramux reads it when it connects.")
		if auth.botToken, err = p.askValid("Path of the bot token file", "", func(v string) error {
			_, err := authFlags{botToken: v}.account(tenant, "check")
			return err
		}); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "After starting the service, pair the bot with gramux login --account "+id+diag.ConfigArg(s.file, c.getenv))
	}
	a, err := auth.account(tenant, id)
	if err != nil {
		return err
	}
	s.newAccount = &a
	return s.doc.AddAccount(a)
}

// sharedLogin is what to know before a login is borrowed from another app.
const sharedLogin = "This shares one login with the app it came from. If both connect at once, Telegram may end it for both. A QR login of its own avoids that."

// setupAPICreds saves the Telegram API ID in the configuration and the hash in
// a private file beside it, so that gramux serve and the background service
// need nothing from a terminal. It takes them from the environment, else asks.
func (c *cli) setupAPICreds(s *setup, p *prompter) error {
	doc := s.doc
	if doc.Engine() != config.EngineGotd {
		return nil
	}
	root := doc.Root()
	var saved int
	_ = root.Get("api_id", &saved)
	file := config.DefaultAPIHashFile
	_ = root.Get("api_hash_file", &file)
	if !filepath.IsAbs(file) {
		file = filepath.Join(doc.Dir(), file)
	}
	a := setupAPI{id: saved, hashFile: file}
	if _, err := readAPIHash(file); err == nil {
		a.hashHas = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	envID := strings.TrimSpace(c.getenv("TELEGRAM_API_ID"))
	envHash := strings.TrimSpace(c.getenv("TELEGRAM_API_HASH"))
	if named := c.getenv("TELEGRAM_API_HASH_FILE"); envHash == "" && named != "" {
		// The service would read that one; keep the same.
		h, err := readAPIHash(named)
		if err != nil {
			return fmt.Errorf("TELEGRAM_API_HASH_FILE: %w", err)
		}
		envHash = h
	}
	if (saved == 0 || !a.hashHas) && envID == "" && envHash == "" && p != nil {
		fmt.Fprintf(c.out, "\nTelegram asks every program that signs in for an API ID and hash. Open %s,\n"+
			"sign in with your phone number (the code comes in Telegram) and create an app if asked; any name will do.\n"+
			"Gramux keeps them, so you type them only this once.\n", apiAppsURL)
	}
	switch {
	case envID != "":
		if err := checkAPIID(envID); err != nil {
			return fmt.Errorf("TELEGRAM_API_ID: %w", err)
		}
		id, _ := strconv.Atoi(envID)
		a.idNew = id != saved
		a.id = id
	case saved > 0:
	case p != nil:
		v, err := p.askValid("api_id", "", checkAPIID)
		if err != nil {
			return err
		}
		a.id, _ = strconv.Atoi(strings.TrimSpace(v))
		a.idNew = true
	}
	hash := ""
	switch {
	case envHash != "":
		if err := checkAPIHash(envHash); err != nil {
			return fmt.Errorf("TELEGRAM_API_HASH: %w", err)
		}
		if old, err := readAPIHash(file); err != nil || old != envHash {
			hash = envHash
		}
	case a.hashHas:
	case p != nil:
		v, err := p.askSecret("api_hash", checkAPIHash)
		if err != nil {
			return err
		}
		hash = v
	}
	if a.idNew {
		if err := root.Set("api_id", a.id); err != nil {
			return err
		}
	}
	if hash != "" {
		s.ch.PutSecret(file, hash)
		a.hashNew = true
	}
	s.api = a
	return nil
}

// ready reports whether the service will find both parts.
func (a setupAPI) ready() bool { return a.id > 0 && (a.hashHas || a.hashNew) }

// describe is the plan's line for the API ID and hash.
func (a setupAPI) describe() string {
	if !a.ready() {
		return "not saved: gramux serve needs TELEGRAM_API_ID and TELEGRAM_API_HASH, or run setup again to save them"
	}
	id, hash := "kept", "kept"
	if a.idNew {
		id = "saved"
	}
	if a.hashNew {
		hash = "saved"
	}
	return fmt.Sprintf("id %d (%s in the configuration); hash %s in %s, owner only", a.id, id, hash, a.hashFile)
}

// setupClients chooses clients and the skill, and makes one access per
// client.
func (c *cli) setupClients(s *setup, p *prompter) error {
	f := s.f
	ids := access.SplitList(f.clientIDs)
	if p != nil && f.clientIDs == "" {
		var found []string
		for _, id := range []string{"codex", "claude"} {
			if _, err := c.runner.LookPath(id); err == nil {
				found = append(found, id)
			}
		}
		if fi, err := os.Stat(filepath.Join(c.home(), ".cursor")); err == nil && fi.IsDir() {
			found = append(found, "cursor")
		}
		hint, def := "none found on this computer", "none"
		if len(found) > 0 {
			def = found[0]
			hint = "found: " + strings.Join(found, ", ")
		}
		v, err := p.askValid(fmt.Sprintf("\nConnect which clients? codex, claude, cursor or none (%s)", hint), def, func(v string) error {
			for _, id := range access.SplitList(v) {
				if id != "none" && !slices.Contains(clients.IDs, id) {
					return fmt.Errorf("%q: choose codex, claude, cursor or none", id)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		ids = nil
		for _, id := range access.SplitList(v) {
			if id != "none" {
				ids = append(ids, id)
			}
		}
	}
	for _, id := range ids {
		if !slices.Contains(clients.IDs, id) {
			return fmt.Errorf("--client %s: choose codex, claude or cursor", id)
		}
	}
	if f.accessName != "" && len(ids) > 1 {
		return errors.New("each client gets its own access; leave out --access-name to name them after the clients, or set up one client at a time")
	}
	s.names = map[string]string{}
	if len(ids) == 0 {
		name := f.accessName
		if name == "" {
			name = "agent"
		}
		s.names[""] = name
	}
	for _, id := range ids {
		name := f.accessName
		if name == "" {
			name = id
		}
		s.names[id] = name
	}
	keys := make([]string, 0, len(s.names))
	for k := range s.names {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		out, err := ensureAccess(s.ch, withName(s.req, s.names[k]), f.rotate, f.replace)
		if err != nil {
			return err
		}
		s.outcomes = append(s.outcomes, out)
	}
	// The skill.
	wantSkill := f.skill
	var skillClients []string
	for _, id := range ids {
		if id == "codex" || id == "claude" {
			skillClients = append(skillClients, id)
		}
	}
	if p != nil && !f.skill && f.skillDir == "" && len(skillClients) > 0 {
		ok, err := p.yes("Install the optional Telegram skill for "+strings.Join(skillClients, " and "), false)
		if err != nil {
			return err
		}
		wantSkill = ok
	}
	if wantSkill {
		targets := skill.Targets(c.home())
		for _, id := range skillClients {
			s.skillDirs = append(s.skillDirs, targets[id])
		}
		if len(skillClients) == 0 && f.skillDir == "" {
			return errors.New("--skill installs for codex or claude: name them with --client, or give --skill-dir DIR")
		}
	}
	if f.skillDir != "" {
		d, err := absPath(f.skillDir)
		if err != nil {
			return err
		}
		s.skillDirs = append(s.skillDirs, d)
	}
	return nil
}

func (c *cli) preview(s *setup, concise bool) {
	w := c.out
	changed, _ := s.doc.Changed()
	state := "unchanged"
	switch {
	case !s.doc.Exists:
		state = "new"
	case changed:
		state = "updated"
	}
	if concise {
		fmt.Fprintf(w, "\nReview changes\n  Config     %s (%s)\n  Accounts   %s\n", s.file, state, strings.Join(s.accounts, ", "))
		if s.doc.Engine() == config.EngineGotd {
			fmt.Fprintf(w, "  API        %s\n", s.api.describe())
		}
		for _, o := range s.outcomes {
			fmt.Fprintf(w, "  %-10s %s (%s)\n", o.Token.Name, access.Describe(o.Token), o.State)
		}
		if s.ownerState == "elsewhere" {
			fmt.Fprintln(w, "  Keep your existing owner token for login.")
		}
		for _, r := range s.regs {
			fmt.Fprintf(w, "  MCP        %s in %s\n", r.reg.Name, r.id)
		}
		for _, d := range s.skillDirs {
			fmt.Fprintf(w, "  Skill      %s\n", filepath.Join(d, skill.Name))
		}
		return
	}
	fmt.Fprintf(w, "\nPlan\n  configuration  %s (%s)\n", s.file, state)
	fmt.Fprintf(w, "  service        %s (engine %s)\n", diag.BaseURL(s.doc.Listen()), s.doc.Engine())
	if s.doc.Engine() == config.EngineGotd {
		fmt.Fprintf(w, "  telegram api   %s\n", s.api.describe())
	}
	if s.newAccount != nil {
		fmt.Fprintf(w, "  new account    %s/%s: %s\n", s.newAccount.Tenant, s.newAccount.ID, describeAccount(*s.newAccount, s.doc.Engine()))
	}
	switch s.ownerState {
	case "absent":
		fmt.Fprintln(w, "  owner          no local owner configured; existing credentials unchanged")
	case "elsewhere":
		fmt.Fprintf(w, "  owner          %s (its token is kept elsewhere; pass it to gramux login with --token-file)\n", s.owner)
	default:
		tf, _ := configfile.TokenPath(s.file, s.owner)
		fmt.Fprintf(w, "  owner          %s (%s): connects accounts, never given to agents; token %s\n", s.owner, s.ownerState, tf)
	}
	for _, o := range s.outcomes {
		fmt.Fprintf(w, "  access         %s (%s): %s; accounts %s; tools %s\n", o.Token.Name, o.State,
			access.Describe(o.Token), strings.Join(o.Token.Accounts, ","), access.Tools(o.Token.Scopes))
		fmt.Fprintf(w, "                 token %s\n", o.TokenFile)
	}
	for _, r := range s.regs {
		fmt.Fprintf(w, "  register       %s as %q: %s\n", r.id, r.reg.Name, strings.Join(quoteAll(r.reg.Argv()), " "))
	}
	for _, d := range s.skillDirs {
		fmt.Fprintf(w, "  skill          %s\n", filepath.Join(d, skill.Name))
	}
}

func quoteAll(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = configfile.Quote(a)
	}
	return out
}

func (c *cli) applySetup(ctx context.Context, s *setup, p *prompter) error {
	res, err := s.ch.Commit()
	if err != nil {
		return fmt.Errorf("could not save setup: %w", err)
	}
	if res.Wrote {
		fmt.Fprintf(c.out, "\nWrote %s.\n", s.file)
		if res.Backup != "" {
			fmt.Fprintf(c.out, "Previous configuration saved as %s.\n", res.Backup)
		}
	} else {
		fmt.Fprintf(c.out, "\n%s is already as planned.\n", s.file)
	}
	if p == nil {
		for _, t := range res.Tokens {
			fmt.Fprintf(c.out, "Token written to %s (readable only by you).\n", t)
		}
		for _, f := range res.Secrets {
			fmt.Fprintf(c.out, "API hash written to %s (readable only by you).\n", f)
		}
	}
	failed := false
	planned := s.regs
	s.regs = nil // from here on those that worked
	for _, r := range planned {
		fmt.Fprintf(c.out, "\nRegistering with %s:\n", r.id)
		if err := c.registerClient(ctx, r.id, r.reg, s.f.cursorFile, clients.Options{}); err != nil {
			failed = true
			fmt.Fprintf(c.out, "The configuration is saved; retry with: gramux mcp add %s --access %s%s\n", r.id, s.names[r.id], diag.ConfigArg(s.file, c.getenv))
			continue
		}
		s.regs = append(s.regs, r)
	}
	for _, d := range s.skillDirs {
		rep, err := skill.Install(gramux.Skill(), d, version.Version, false)
		if err != nil {
			failed = true
			fmt.Fprintf(c.out, "\nSkill: %v\n", err)
			continue
		}
		if p != nil && len(rep.Kept) == 0 {
			fmt.Fprintf(c.out, "Telegram skill installed in %s\n", rep.Dir)
		} else {
			fmt.Fprintf(c.out, "\nSkill installed in %s:\n%s", rep.Dir, rep)
		}
	}
	if failed {
		fmt.Fprintln(c.out, "\nSome steps failed; see above. The configuration is saved.")
		c.nextSteps(ctx, s, res.Wrote || len(res.Tokens) > 0 || len(res.Secrets) > 0, c.running(s.doc.Listen()))
		return errQuiet
	}
	return c.finishSetup(ctx, s, p, res.Wrote || len(res.Tokens) > 0 || len(res.Secrets) > 0)
}

func (c *cli) nextSteps(ctx context.Context, s *setup, changed, running bool) {
	cfgArg := diag.ConfigArg(s.file, c.getenv)
	live := s.doc.Engine() == config.EngineGotd
	var agent string
	for _, o := range s.outcomes {
		agent = o.Token.Name
	}
	fmt.Fprintln(c.out, "\nNext steps")
	n := 1
	step := func(format string, args ...any) {
		fmt.Fprintf(c.out, "  %d. %s\n", n, fmt.Sprintf(format, args...))
		n++
	}
	switch {
	case running && changed:
		if c.isInstalled(s.file) {
			step("restart the running service so it reads the new configuration: gramux service restart")
		} else {
			step("restart the running service so it reads the new configuration: stop it, then gramux serve%s", cfgArg)
		}
	case !running:
		if live && !s.api.ready() {
			step("save the Telegram API ID and hash (from %s): run gramux setup%s again, or export TELEGRAM_API_ID and TELEGRAM_API_HASH", apiAppsURL, cfgArg)
		}
		step("start the service and keep it running: gramux serve%s", cfgArg)
		fmt.Fprintln(c.out, "  Then, in a second terminal:")
	}
	if live {
		accounts, _ := s.doc.Accounts()
		for _, a := range accounts {
			if a.Tenant == s.tenant && a.Session == nil && slices.Contains(s.accounts, a.ID) && !sessionSaved(s, a) {
				if a.IsBot() {
					step("pair the bot %s with your own Telegram account: gramux login --account %s%s", a.ID, a.ID, cfgArg)
				} else {
					step("connect %s by QR code: gramux login --account %s%s", a.ID, a.ID, cfgArg)
				}
			}
		}
	}
	step("check everything: gramux doctor%s --access %s", cfgArg, agent)
	if len(s.regs) == 0 {
		step("connect Claude Code (or codex, cursor or manual): gramux mcp add claude --access %s%s", agent, cfgArg)
	} else {
		step("%s", s.firstPrompt(cfgArg))
	}
	if running && !changed {
		fmt.Fprintln(c.out, "\nThe service is running; checking it now:")
		checks := diag.Doctor(ctx, diag.Options{ConfigPath: s.file, Access: agent, Getenv: c.getenv})
		diag.Write(c.out, checks)
	}
}

func sessionSaved(s *setup, a config.Account) bool {
	cfg, err := s.doc.Check()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(cfg.Sessions, a.Tenant, a.ID+".session"))
	return err == nil
}

func (s *setup) firstPrompt(configArg string) string {
	if len(s.regs) == 0 {
		return "In a second terminal, connect Claude Code (or codex, cursor or manual): gramux mcp add claude --access " + s.outcomes[0].Token.Name + configArg
	}
	prefix := "Open a new agent session and ask "
	switch {
	case s.req.Profile == access.Research:
		return prefix + `"Which Telegram channels can you research?"`
	case slices.Equal(s.req.Scopes, []string{"chats"}):
		return prefix + `"List my Telegram chats with unread messages and include their IDs."`
	case slices.Equal(s.req.ReadChats, []string{"me"}) && (s.newAccount == nil || !s.newAccount.IsBot()):
		return prefix + `"Summarize my last five Saved Messages."`
	case len(s.req.ReadChats) > 0 && s.req.Profile != access.Custom:
		return prefix + `"Summarize unread Telegram messages in the chats you can read."`
	default:
		return prefix + `"Which Telegram tools are available?"`
	}
}

// Only a new managed account can begin QR login from the wizard. Existing
// sessions and the standalone serve command never initiate sign-in here.
func (c *cli) finishSetup(ctx context.Context, s *setup, p *prompter, changed bool) error {
	running := c.running(s.doc.Listen())
	live := s.doc.Engine() == config.EngineGotd
	start := s.f.start
	qr := live && s.newAccount != nil && s.newAccount.Session == nil && !s.newAccount.IsBot() && s.ownerState != "elsewhere" && s.newAccount.Mode != "light" && s.newAccount.Tenant == s.tenant
	if !running && !start && (live || s.f.service) {
		done, err := c.setupService(ctx, s, p, qr)
		if done || err != nil {
			return err
		}
	}
	if s.f.service && running {
		fmt.Fprintf(c.out, "\nA service already answers at %s; stop it, then run gramux service install%s.\n", diag.BaseURL(s.doc.Listen()), diag.ConfigArg(s.file, c.getenv))
	}
	if !running && !start && p != nil {
		question := "Start Gramux in this terminal now"
		if qr {
			question = "Start Gramux and show the Telegram QR code now"
		}
		start, _ = p.yes("\n"+question, false)
	}
	if running || !start || (live && p == nil) {
		c.nextSteps(ctx, s, changed, running)
		return c.offerHook(ctx, s, p, diag.BaseURL(s.doc.Listen()))
	}
	cfg, err := config.Load(s.file)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(c.errOut, nil))
	return serve(ctx, cfg, c.getenv, log, func(ctx context.Context, base string) error {
		if qr {
			if err := c.setupLogin(ctx, s, cfg, base); err != nil {
				return fmt.Errorf("sign-in failed: %w. To retry, run gramux serve%s and then gramux login --account %s%s in a second terminal", err, diag.ConfigArg(s.file, c.getenv), s.newAccount.ID, diag.ConfigArg(s.file, c.getenv))
			}
		}
		fmt.Fprintln(c.out, "Gramux is running. Press Ctrl-C here to stop it. Closing the terminal does not stop it.")
		fmt.Fprintln(c.out, s.firstPrompt(diag.ConfigArg(s.file, c.getenv)))
		return c.offerHook(ctx, s, p, base)
	})
}

// setupService offers to run a live instance as a background service, which
// keeps running when the terminal closes and starts again at login. done is
// true when the service runs and setup has nothing left to start.
func (c *cli) setupService(ctx context.Context, s *setup, p *prompter, qr bool) (done bool, err error) {
	want := s.f.service
	if !want && p != nil && s.api.ready() {
		if _, err := c.serviceManager(); err == nil {
			want, err = p.yes("\nRun Gramux in the background, now and at every login (recommended)", true)
			if err != nil {
				return false, err
			}
		}
	}
	if !want {
		return false, nil
	}
	m, err := c.serviceManager()
	if err != nil {
		return false, err
	}
	cfg, err := config.Load(s.file)
	if err != nil {
		return false, err
	}
	fmt.Fprintln(c.out)
	base, err := c.installService(ctx, m, cfg, s.file)
	if err != nil {
		if p == nil {
			return false, err
		}
		fmt.Fprintf(c.out, "The background service did not start: %v\nYou can still run Gramux in this terminal.\n", err)
		return false, nil
	}
	arg := diag.ConfigArg(s.file, c.getenv)
	switch {
	case qr && p == nil:
		// A QR code needs someone to scan it, and may ask a password.
		fmt.Fprintf(c.out, "\nConnect %s by QR code: gramux login --account %s%s\n", s.newAccount.ID, s.newAccount.ID, arg)
	case qr:
		if err := c.setupLogin(ctx, s, cfg, base); err != nil {
			return true, fmt.Errorf("sign-in failed: %w. The service keeps running; retry with gramux login --account %s%s", err, s.newAccount.ID, arg)
		}
	}
	fmt.Fprintf(c.out, "\nGramux is running in the background. gramux service stop stops it; gramux status%s shows how it is.\n", arg)
	fmt.Fprintln(c.out, s.firstPrompt(diag.ConfigArg(s.file, c.getenv)))
	return true, c.offerHook(ctx, s, p, base)
}

// Use the local owner credential for the selected tenant. In particular,
// never fall back to an agent token inherited from the shell.
func (c *cli) setupLogin(ctx context.Context, s *setup, cfg *config.Config, base string) error {
	a := s.newAccount
	for _, t := range cfg.Tokens {
		if t.Name != s.owner || t.Tenant != a.Tenant || !access.IsOwner(t) || !slices.Contains(t.Accounts, a.ID) {
			continue
		}
		path, err := configfile.TokenPath(s.file, t.Name)
		if err != nil {
			return err
		}
		token, err := configfile.ReadToken(path)
		if err != nil {
			return err
		}
		if config.Hash(token) != t.SHA256 {
			break
		}
		loginCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		return login(loginCtx, loginOptions{URL: base, Account: a.ID, Token: token, Poll: 2 * time.Second, Out: c.out, Password: askPassword(c.out)})
	}
	return errors.New("no matching owner token for QR login")
}

func (c *cli) offerHook(ctx context.Context, s *setup, p *prompter, base string) error {
	cfg, err := s.doc.Check()
	if err != nil {
		return err
	}
	bot, ok := cfg.OwnerBot(s.tenant)
	if !ok {
		fmt.Fprintln(c.out, "An owner bot lets you answer agent questions and permission prompts in Telegram.")
		return nil
	}
	arg := diag.ConfigArg(s.file, c.getenv)
	_, token := diag.OwnerToken(s.file, cfg.Tokens, func(t config.Token) bool { return t.Tenant == s.tenant && slices.Contains(t.Accounts, bot.User) })
	for _, b := range diag.Bots(ctx, base, token, 2*time.Second) {
		if b.Account != bot.User {
			continue
		}
		if !b.Paired {
			fmt.Fprintf(c.out, "Pair the owner bot with gramux login --account %s%s before installing the hook.\n", bot.User, arg)
			return nil
		}
		return c.offerPairedHook(ctx, s, p)
	}
	fmt.Fprintf(c.out, "Once the owner bot is paired, run gramux hook install%s.\n", arg)
	return nil
}

func (c *cli) offerPairedHook(ctx context.Context, s *setup, p *prompter) error {
	arg := diag.ConfigArg(s.file, c.getenv)
	if p == nil {
		fmt.Fprintf(c.out, "To answer permission prompts in Telegram, run gramux hook install%s.\n", arg)
		return nil
	}
	var clients []string
	for _, r := range s.regs {
		if r.id == "codex" || r.id == "claude" {
			clients = append(clients, r.id)
		}
	}
	if len(clients) == 0 {
		clients = []string{"claude", "codex"}
	}
	names := strings.Join(clients, ",")
	ok, _ := p.yes("Install the permission hook for "+names+"? This can send commands and tool inputs to Telegram", false)
	if !ok {
		return nil
	}
	if err := c.hookInstall(ctx, "install", []string{"--client", names, "--config", s.file}); err != nil {
		return err
	}
	if on, _ := p.yes("Turn it on now with gramux hook on"+arg, false); on {
		return c.hookCmd(ctx, []string{"on", "--config", s.file})
	}
	return nil
}
