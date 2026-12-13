package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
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

// errCancelled ends setup before anything is written.
var errCancelled = errors.New("setup cancelled; nothing was written")

// prompter asks on the terminal.
type prompter struct {
	r   *bufio.Reader
	out io.Writer
}

func (c *cli) prompter() *prompter {
	if c.reader == nil {
		c.reader = bufio.NewReader(c.in)
	}
	return &prompter{c.reader, c.out}
}

// ask returns the answer, or def for an empty one. End of input cancels.
func (p *prompter) ask(q, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(p.out, "%s: ", q)
	}
	line, err := p.r.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		fmt.Fprintln(p.out)
		return "", errCancelled
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return def, nil
	}
	return line, nil
}

// choose offers numbered options and returns the index chosen.
func (p *prompter) choose(q string, options []string, def int) (int, error) {
	fmt.Fprintln(p.out, q)
	for i, o := range options {
		fmt.Fprintf(p.out, "  %d) %s\n", i+1, o)
	}
	for range 3 {
		a, err := p.ask("Choose", strconv.Itoa(def+1))
		if err != nil {
			return 0, err
		}
		if n, err := strconv.Atoi(a); err == nil && n >= 1 && n <= len(options) {
			return n - 1, nil
		}
		fmt.Fprintf(p.out, "Answer with a number from 1 to %d.\n", len(options))
	}
	return 0, errors.New("no valid choice; setup stopped and nothing was written")
}

func (p *prompter) yes(q string, def bool) (bool, error) {
	d := "y/N"
	if def {
		d = "Y/n"
	}
	for range 3 {
		a, err := p.ask(q+" ("+d+")", "")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(a) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(p.out, "Answer y or n.")
	}
	return false, errors.New("no valid answer; setup stopped and nothing was written")
}

// askValid repeats a question until check accepts the answer.
func (p *prompter) askValid(q, def string, check func(string) error) (string, error) {
	for range 3 {
		a, err := p.ask(q, def)
		if err != nil {
			return "", err
		}
		if err := check(a); err != nil {
			fmt.Fprintln(p.out, err)
			continue
		}
		return a, nil
	}
	return "", errors.New("no valid answer; setup stopped and nothing was written")
}

type setupFlags struct {
	path, listen, tenant, account, accessName, clientIDs, regName, cursorFile, skillDir string
	nonInteractive, fixture, live, skill, rotate, replace, dry, start, yes              bool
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
	fs.BoolVar(&f.start, "start", false, "start the service in this terminal afterwards")
	fs.BoolVar(&f.yes, "yes", false, "interactive: skip the final confirmation")
	f.auth.register(fs)
	f.af.register(fs)
	if done, err := parse(fs, args); done {
		return err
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
	s := &setup{f: f, file: file, doc: doc, ch: &configfile.Change{Doc: doc, Now: c.now}}
	var p *prompter
	if interactive {
		p = c.prompter()
		fmt.Fprintln(c.out, "Connect your agent to Telegram.")
	}
	if err := c.setupInstance(s, p); err != nil {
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
	if c.getenv("TELEGRAM_API_ID") == "" || c.getenv("TELEGRAM_API_HASH") == "" {
		fmt.Fprintln(c.out, "Before starting Gramux, set TELEGRAM_API_ID and TELEGRAM_API_HASH from https://my.telegram.org/apps.")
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
		if auth.passcode, err = p.ask("File holding Telegram Desktop's local passcode (empty if none)", ""); err != nil {
			return err
		}
	case 2:
		if auth.sessionStr, err = p.askValid("Path of the session string file", "", func(v string) error {
			fp, err := absPath(v)
			if err != nil {
				return err
			}
			if fi, err := os.Stat(fp); err != nil || !fi.Mode().IsRegular() {
				return fmt.Errorf("%s is not a file", fp)
			}
			return nil
		}); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "Using a session in place shares it with the app it came from; if both connect at once Telegram may end it.")
	case 3:
		fmt.Fprintln(c.out, "Save the token from @BotFather in a file readable only by you (chmod 600). Gramux reads it when it connects.")
		if auth.botToken, err = p.askValid("Path of the bot token file", "", func(v string) error {
			_, err := authFlags{botToken: v}.account(tenant, "check")
			return err
		}); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "After serve starts, pair the bot with your own Telegram account: gramux login --account "+id)
	}
	a, err := auth.account(tenant, id)
	if err != nil {
		return err
	}
	s.newAccount = &a
	return s.doc.AddAccount(a)
}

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
			fmt.Fprintln(p.out, "Your agent can see chat names and unread counts across this account.")
		}
		listOnly := !fixture && af.profile == access.ReadOnly && !af.files
		if listOnly {
			fmt.Fprintln(p.out, "Don’t know the IDs? Press Enter to share only the chat list, then ask your agent for IDs.")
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
			return nil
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
		v, err := p.askValid("Chats it may send to (each by id or @username, or me for your Saved Messages; comma separated)", "", func(v string) error {
			if v == "" || v == "*" {
				return errors.New("name each recipient; there is no 'every chat' for sending")
			}
			_, err := access.Token(access.Request{Name: "x", Accounts: []string{"x"}, ReadChats: []string{"user:1"}, SendTo: access.SplitList(v), Profile: access.Reply}, "")
			return err
		})
		af.sendTo = v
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
		hint := "none found on this computer"
		if len(found) > 0 {
			hint = "found: " + strings.Join(found, ", ")
		}
		v, err := p.askValid(fmt.Sprintf("\nRegister with which clients? codex, claude, cursor or none (%s)", hint), "none", func(v string) error {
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
	}
	failed := false
	for _, r := range s.regs {
		fmt.Fprintf(c.out, "\nRegistering with %s:\n", r.id)
		if err := c.registerClient(ctx, r.id, r.reg, s.f.cursorFile, clients.Options{}); err != nil {
			failed = true
			fmt.Fprintf(c.out, "The configuration is saved; retry with: gramux mcp add %s --access %s%s\n", r.id, s.names[r.id], c.configArg(s.file))
		}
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
		fmt.Fprintln(c.out, "\nSome steps failed; see above.")
		return errQuiet
	}
	return c.finishSetup(ctx, s, p, res.Wrote || len(res.Tokens) > 0)
}

func (c *cli) nextSteps(ctx context.Context, s *setup, changed, running bool) {
	cfgArg := c.configArg(s.file)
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
		step("restart the running service so it reads the new configuration: stop it, then gramux serve%s", cfgArg)
	case !running:
		if live && (c.getenv("TELEGRAM_API_ID") == "" || c.getenv("TELEGRAM_API_HASH") == "") {
			step("export TELEGRAM_API_ID and TELEGRAM_API_HASH (from https://my.telegram.org) in the terminal you start it from")
		}
		step("start the service and keep it running: gramux serve%s", cfgArg)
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
		step("connect Codex (or substitute claude, cursor or manual)\n     gramux mcp add codex --access %s%s", agent, cfgArg)
	} else {
		step("%s", s.firstPrompt())
	}
	if running && !changed {
		fmt.Fprintln(c.out, "\nThe service is running; checking it now:")
		checks := diag.Doctor(ctx, diag.Options{ConfigPath: s.file, Access: agent})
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

func (s *setup) firstPrompt() string {
	if len(s.regs) == 0 {
		return "In a second terminal, print your MCP settings with gramux mcp add manual --access " + s.outcomes[0].Token.Name + " --config " + configfile.Quote(s.file)
	}
	prefix := "Open a new agent session and ask "
	switch {
	case s.req.Profile == access.Research:
		return prefix + `"Which Telegram channels can you research?"`
	case slices.Equal(s.req.Scopes, []string{"chats"}):
		return prefix + `"List my Telegram chats with unread messages and include their IDs."`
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
	qr := live && s.newAccount != nil && s.newAccount.Session == nil && s.ownerState != "elsewhere" && s.newAccount.Mode != "light" && s.newAccount.Tenant == s.tenant
	if !running && !start && p != nil {
		question := "Start Gramux in this terminal now"
		if qr {
			question = "Start Gramux and show the Telegram QR code now"
		}
		start, _ = p.yes("\n"+question, false)
	}
	if running || !start || (live && p == nil) {
		c.nextSteps(ctx, s, changed, running)
		return nil
	}
	cfg, err := config.Load(s.file)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(c.errOut, nil))
	return serve(ctx, cfg, c.getenv, log, func(ctx context.Context, base string) error {
		if qr {
			if err := c.setupLogin(ctx, s, cfg, base); err != nil {
				return fmt.Errorf("sign-in failed: %w. To retry, run gramux serve%s and then gramux login --account %s%s in a second terminal", err, c.configArg(s.file), s.newAccount.ID, c.configArg(s.file))
			}
		}
		fmt.Fprintln(c.out, "Gramux is running. Press Ctrl-C here to stop it. Closing the terminal does not stop it.")
		fmt.Fprintln(c.out, s.firstPrompt())
		return nil
	})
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
