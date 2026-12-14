// Command gramux connects Telegram accounts to agents over MCP.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	neturl "net/url"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/pdftext"
	"github.com/i-Naji/gramux/internal/version"
)

const usage = `Connect your agent to Telegram.

Get started
  gramux setup                       connect Telegram and choose agent permissions
  gramux setup --client codex        connect Codex (also claude or cursor)
  gramux serve                       run the service (MCP at /mcp and administration)
  gramux doctor                      check configuration, service and an agent's MCP access
  gramux status                      compact configuration and reachability
  gramux audit                       what each agent wrote and was refused (owner, on this host)

Accounts and access
  gramux account list | add ID ...   accounts and how they are authorized
  gramux login --account ID          connect a managed account: scan a QR code with your phone
  gramux import --account ID ...     copy an existing authorization (Telethon, Pyrogram, GramJS,
                                     gogram session string, or Telegram Desktop tdata)
  gramux access list | add NAME ... | revoke NAME
                                     what each agent may do; its token stays in a private file

Agents
  gramux mcp add codex|claude|cursor|manual
  gramux mcp remove codex|claude|cursor
  gramux mcp [--url URL] [--token-file FILE] [--account ID] [--tools LIST]
                                     stdio MCP launcher that forwards to the running service
  gramux skill install|uninstall [--client codex,claude | --dir DIR]

More
  gramux backup FILE                 copy the database, also while the service runs
  gramux migrate                     upgrade the database offline, after a backup
  gramux demo                        scripted walkthrough on the fixture; no network
  gramux join reset CHANNEL --account ID
  gramux action list | forget ID
                                     let an account ask again to join a channel
  gramux token                       print a new caller token and its hash (manual configuration)
  gramux version
  gramux help COMMAND                details of a command

Every command that reads the configuration takes --config FILE. The default is
$GRAMUX_CONFIG, else $XDG_CONFIG_HOME/gramux/config.json, else ~/.config/gramux/config.json.
The live engine reads TELEGRAM_API_ID and TELEGRAM_API_HASH from serve's environment.
`

// help is the detail of each command, shown by "help CMD" and "CMD --help"
// before the command's flags.
var help = map[string]string{
	"setup": `gramux setup [flags]

  gramux setup --client codex
  gramux setup --client claude
  gramux setup --client cursor

Choose a Telegram account and what your agent can read. Review the changes
before saving. For a new QR login, start Gramux when prompted and scan the code.
Use --dry-run to preview changes or --fixture to try sample chats.

Without a terminal, or with --non-interactive, everything comes from flags and
nothing is registered or installed unless named. A live account is never chosen
for you: name it with --account.`,
	"serve": `gramux serve [--config FILE] [--log-format text|json] [--log-level debug|info|warn|error]

Runs the service in the foreground until interrupted. It takes the database and
its session files for itself, so a second service on them does not start. A
database that an older build wrote is copied first and then upgraded; the log
names the copy. SIGHUP makes it read the accesses in the configuration again; an
invalid file changes nothing. Other changes take effect when serve restarts.
Closing the terminal does not stop it, because that sends SIGHUP as well: press
Ctrl-C first, or end the process with kill.`,
	"migrate": `gramux migrate [--config FILE]

Upgrades an existing database without starting the service. Stop the service
first. The database as it was stays beside it as DATABASE.vVERSION-UNIXTIME; the
newest three such copies are kept.`,
	"backup": `gramux backup FILE [--config FILE]

Copies the database to FILE, a new file that only you can read, and checks the
copy. It names what killed backups left beside FILE. The service may go on running. Sessions, the configuration and tokens are
not in it. To restore: stop the service, move the database and its -wal and -shm
files away, and put FILE in the database's place.`,
	"login": `gramux login --account ID [--config FILE] [--url URL] [--token-file FILE]

Connects a managed account through the running service: shows a QR code to scan
in Telegram (Settings, Devices, Link Desktop Device) and asks for the two-step
password if the account has one. The owner token comes from --token-file,
GRAMUX_TOKEN, TELEGRAM_SERVICE_TOKEN, or the owner token file next to the
configuration, in that order.`,
	"import": `gramux import --account ID (--session-file FILE | --tdata DIR) [--config FILE]
             [--tenant ID] [--passcode-file FILE] [--tdata-account N] [--force]

Copies an existing authorization into the account's own session file. Stop the
service first: import does not run beside it. The credential is read from a file, never from the command line.

An account stays the Telegram user it first was. --force lets it be another: it
clears the account's pending approvals, research jobs and caches, and a bot's
pairing with its owner, and sets the old session aside in a file beside it. With
a source, that session takes its place: give it also if you imported it before
and it was refused. --force alone is for a bot with a new token, or a new login
with gramux login. The journal of sends, the audit log and files are kept, but
agents can send only what you put in owner/, not what was downloaded.`,
	"mcp": `gramux mcp [--url URL] [--token-file FILE] [--account ID] [--tools LIST]
gramux mcp add CLIENT [--access NAME] [--name telegram] [--tools LIST] [--account ID]
                      [--dry-run] [--replace] [--file FILE] [--config FILE]
gramux mcp remove CLIENT [--name telegram] [--access NAME] [--revoke [--tenant T]]
                         [--force] [--dry-run]

Without add or remove: the stdio launcher. It reads MCP messages on stdin and
forwards each to the running service; stdout carries only the protocol. The
token comes from --token-file, GRAMUX_TOKEN or TELEGRAM_SERVICE_TOKEN.

add registers the launcher with codex or claude through their own commands,
or merges it into Cursor's ~/.cursor/mcp.json; manual prints the entries for any
client. The registration uses the access called CLIENT unless --access names
another. remove deletes the registration; with --revoke it also deletes that
access and its token, or nothing if the access cannot be revoked.`,
	"account": `gramux account list [--config FILE]
gramux account add ID [--tenant T] (--qr | --tdata DIR [--tdata-account N]
                   [--passcode-file FILE] | --session-file FILE) [--mode light|normal]

add configures another account. --qr is a managed login made with gramux login;
--tdata and --session-file use an existing authorization in place and are read
only when the service connects.`,
	"access": `gramux access list [--config FILE]
gramux access add NAME --account IDS [--profile read-only|reply|research|custom]
                  [--chats IDS | --all-chats] [--send-to IDS] [--sources LIST]
                  [--scopes LIST] [--bots LIST] [--allow-join] [--allow-deliver]
                  [--allow-files] [--rotate] [--replace-access] [--dry-run]
                  [--tenant T]
gramux access revoke NAME [--tenant T] [--force]

Each access is a token for one agent. Its hash goes in the configuration and the
token in tokens/NAME.token beside it, readable only by you. read-only lists
chats and reads, searches and waits in the named chats. reply also sends to the
named recipients. research searches the named public channels. When a name is in
several tenants, --tenant says which access is meant.

Changing an access's token, name or permissions ends what it asked for before:
its research jobs, the writes that wait for approval and its OAuth clients.
add and revoke tell a running service at once, with the owner's token, and say
whether the change took effect.`,
	"skill": `gramux skill install [--client codex,claude] [--dir DIR] [--force]
gramux skill uninstall [--client codex,claude] [--dir DIR] [--force]

Installs the telegram skill into ~/.claude/skills/telegram (claude) or
~/.agents/skills/telegram (codex), or DIR/telegram. Files you have edited are
kept; a telegram skill that gramux did not install is left alone.`,
	"oauth": `gramux oauth open [--minutes 10] [--config FILE]
gramux oauth close
gramux oauth list
gramux oauth revoke CLIENT_ID

Remote clients, such as claude.ai connectors, connect with OAuth when the
configuration has "oauth": {"issuer": "https://your.address", "accesses":
["claude"]}. Write TENANT/NAME for an access whose name is in two tenants. Each
asks you on Telegram, through your owner bot, which access it gets, and has to
ask again when that access changes.

New clients are let in only after open, for up to 60 minutes, so that strangers
who find the address can neither fill the list nor send you messages. Run it
just before you add the connector. It is not kept: a restart closes it, and so
does close. Clients that are connected go on meanwhile. open and close need the
running service and the token file of an owner access.

list shows the clients; revoke ends a client's tokens at once.`,
	"action": `gramux action list [--config FILE]
gramux action forget ID [--config FILE]

list shows the writes of which nobody knows whether they arrived, and texts that
were sent in part. They are kept for ever, so that their idempotency keys never
send a second copy. Look in Telegram first; then forget removes one from the
record, also while the service runs. Its key is new again after that.`,
	"join": `gramux join reset CHANNEL --account ID [--tenant T] [--config FILE]

Telegram does not say whether a request to join a channel waits for its admins.
When the answer to one was lost, or the admins never decided, the account does
not ask again by itself. Look in Telegram first; then this forgets the request,
also while the service runs, and the next one is sent. CHANNEL is @handle, a
t.me link or an invite link.`,
	"alert": `gramux alert list [--config FILE]
gramux alert add NAME --account ID --chats IDS|* [--from IDS] [--keywords LIST]
                 [--mentions] [--replace]
gramux alert remove NAME

An alert pushes new messages to you through your owner bot: in the chats named
("*" for every chat), those from the people in --from, with one of --keywords,
or (--mentions) mentioning you. With none of these, every new message in the
chats is pushed. Restart gramux serve after a change.`,
	"audit": `gramux audit [--config FILE] [--access NAME] [--account ID] [--since 7d] [--denied]
             [--limit 100] [--json]

Shows the audit log, newest first: every write an agent made through Gramux
(sends, edits, deletes, reactions, joins, downloads, bot presses, research
jobs) and every refused call, with the access, account, chat, outcome, the
ids of messages sent and the hash of the request. Message text is never
kept. Entries are kept for audit_retention_days (default 90). Agents see their
own entries through the audit tool.`,
	"status": "gramux status [--config FILE]\n\nShows the configuration, accounts, access and whether the service answers.",
	"doctor": `gramux doctor [--config FILE] [--access NAME] [--token-file FILE] [--tools LIST]
              [--account ID] [--login-state] [--timeout DURATION]

Checks the configuration, the agent's token file and grant, the service's
health and storage, the owner's view of the accounts and an authenticated MCP
session with the agent's token. It reads no messages and changes nothing.
--login-state also asks each account's login state; on the live engine that
may connect an idle account. Exits nonzero when a required check fails.`,
	"demo":    "gramux demo\n\nRuns scripted jobs on the built-in fixture. No account or network is needed.",
	"token":   "gramux token\n\nPrints a new caller token and the hash to put in a configuration by hand.\nsetup and access add do this for you.",
	"version": "gramux version",
}

// cli is what a command may use. Tests replace its parts.
type cli struct {
	in          io.Reader
	out, errOut io.Writer
	getenv      func(string) string
	exe         func() (string, error)
	runner      clients.Runner
	interactive bool
	now         func() time.Time
	reader      *bufio.Reader
}

func main() {
	pdftext.Hook() // the child that reads a PDF goes no further
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal stops in order. After it they have their usual effect, so a
	// second one ends the process at once.
	context.AfterFunc(ctx, stop)
	c := &cli{
		in: os.Stdin, out: os.Stdout, errOut: os.Stderr, getenv: os.Getenv, exe: os.Executable,
		runner: clients.System(), interactive: term.IsTerminal(int(os.Stdin.Fd())), now: time.Now,
	}
	if err := c.run(ctx, os.Args[1:]); err != nil {
		if !errors.Is(err, errQuiet) {
			fmt.Fprintln(os.Stderr, "gramux:", err)
		}
		os.Exit(1)
	}
}

// errQuiet fails a command that has already said why.
var errQuiet = errors.New("failed")

// run is the command line with standard streams except stdin.
func run(ctx context.Context, args []string, out io.Writer, getenv func(string) string) error {
	c := &cli{in: strings.NewReader(""), out: out, errOut: out, getenv: getenv, exe: os.Executable,
		runner: clients.System(), now: time.Now}
	return c.run(ctx, args)
}

func (c *cli) run(ctx context.Context, args []string) error {
	if err := c.dispatch(ctx, args); !errors.Is(err, errHelpShown) {
		return err
	}
	return nil
}

func (c *cli) dispatch(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(c.out, usage)
		return errors.New("a command is required")
	}
	switch args[0] {
	case "help", "-h", "--help":
		if len(args) > 1 {
			if h, ok := help[args[1]]; ok {
				fmt.Fprintln(c.out, h)
				return nil
			}
			return fmt.Errorf("no command %q; run gramux help", args[1])
		}
		fmt.Fprint(c.out, usage)
		return nil
	case "version", "--version":
		fmt.Fprintf(c.out, "%s %s\n", version.Name, version.Version)
		return nil
	case "serve":
		return c.serveCmd(ctx, args[1:])
	case "migrate":
		return c.migrateCmd(ctx, args[1:])
	case "backup":
		return c.backupCmd(ctx, args[1:])
	case "login":
		return c.loginCmd(ctx, args[1:])
	case "import":
		return c.importCmd(ctx, args[1:])
	case "mcp":
		if len(args) > 1 {
			switch args[1] {
			case "add":
				return c.mcpAdd(ctx, args[2:])
			case "remove":
				return c.mcpRemove(ctx, args[2:])
			case "help":
				fmt.Fprintln(c.errOut, help["mcp"])
				return nil
			}
			if !strings.HasPrefix(args[1], "-") {
				return fmt.Errorf("mcp %s: unknown; use mcp add, mcp remove, or flags for the launcher", args[1])
			}
		}
		return c.bridgeCmd(ctx, args[1:])
	case "setup":
		return c.setupCmd(ctx, args[1:])
	case "account", "accounts":
		return c.accountCmd(ctx, args[1:])
	case "access":
		return c.accessCmd(ctx, args[1:])
	case "skill":
		return c.skillCmd(args[1:])
	case "status":
		return c.statusCmd(ctx, args[1:])
	case "audit":
		return c.auditCmd(ctx, args[1:])
	case "alert", "alerts":
		return c.alertCmd(args[1:])
	case "oauth":
		return c.oauthCmd(ctx, args[1:])
	case "join":
		return c.joinCmd(ctx, args[1:])
	case "action":
		return c.actionCmd(ctx, args[1:])
	case "doctor":
		return c.doctorCmd(ctx, args[1:])
	case "demo":
		if err := noArgs(c, "demo", args[1:]); err != nil {
			return err
		}
		return demo(ctx, c.out)
	case "token":
		if err := noArgs(c, "token", args[1:]); err != nil {
			return err
		}
		token, hash, err := config.NewToken()
		if err != nil {
			return err
		}
		fmt.Fprintf(c.out, "token:  %s\nsha256: %s\n\nGive the token to the caller. Put only the sha256 in the configuration file.\n", token, hash)
		return nil
	}
	fmt.Fprint(c.out, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

// flags makes a flag set whose --help shows the command's detail and
// whose errors name the command.
func (c *cli) flags(name string, w io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(w)
	key := strings.Fields(name)[0]
	fs.Usage = func() {
		if h, ok := help[key]; ok {
			fmt.Fprintln(w, h)
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "Flags:")
		fs.PrintDefaults()
	}
	return fs
}

// parse parses args; --help succeeds with nothing more to do.
func parse(fs *flag.FlagSet, args []string) (done bool, err error) {
	err = fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	if fs.NArg() > 0 {
		return true, fmt.Errorf("%s: unexpected argument %q", fs.Name(), fs.Arg(0))
	}
	return false, nil
}

// parseWithName parses "NAME [flags]" or "[flags] NAME".
func parseWithName(fs *flag.FlagSet, args []string, what string) (name string, done bool, err error) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err = fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return "", true, nil
	} else if err != nil {
		return "", true, err
	}
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
		if fs.NArg() > 1 {
			return "", true, fmt.Errorf("%s: unexpected argument %q", fs.Name(), fs.Arg(1))
		}
	} else if fs.NArg() > 0 {
		return "", true, fmt.Errorf("%s: unexpected argument %q", fs.Name(), fs.Arg(0))
	}
	if name == "" {
		return "", true, fmt.Errorf("%s needs %s", fs.Name(), what)
	}
	return name, false, nil
}

func noArgs(c *cli, name string, args []string) error {
	fs := c.flags(name, c.out)
	done, err := parse(fs, args)
	if done && err == nil {
		return errHelpShown
	}
	return err
}

// errHelpShown ends a command after --help without failing.
var errHelpShown = errors.New("help shown")

func (c *cli) configPath(flag string) (string, error) {
	return configfile.Resolve(flag, c.getenv)
}

// configArg is " --config PATH" unless path is the default.
func (c *cli) configArg(path string) string {
	if def, err := configfile.DefaultPath(c.getenv); err == nil && def == path {
		return ""
	}
	return " --config " + configfile.Quote(path)
}

// loadConfig loads the configuration, explaining a missing one.
func (c *cli) loadConfig(flag string) (*config.Config, string, error) {
	path, err := c.configPath(flag)
	if err != nil {
		return nil, "", err
	}
	cfg, err := config.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, path, fmt.Errorf("no configuration at %s; run gramux setup%s, or pass --config FILE", path, c.configArg(path))
	}
	return cfg, path, err
}

// tokenFrom returns the token of --token-file, else GRAMUX_TOKEN, else
// TELEGRAM_SERVICE_TOKEN.
func (c *cli) tokenFrom(file string) (string, error) {
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		t := strings.TrimSpace(string(raw))
		if t == "" {
			return "", fmt.Errorf("%s is empty", file)
		}
		return t, nil
	}
	if t := strings.TrimSpace(c.getenv("GRAMUX_TOKEN")); t != "" {
		return t, nil
	}
	return strings.TrimSpace(c.getenv("TELEGRAM_SERVICE_TOKEN")), nil
}

// notServing fails if a service answers at the configuration's address. It
// finds one of any version and any database, where locks do not.
func (c *cli) notServing(ctx context.Context, cfg *config.Config, file string) error {
	base := diag.BaseURL(cfg.Listen)
	if r := diag.Probe(ctx, base, "/healthz", time.Second); r.Status == diag.OK {
		how := "stop it first"
		if pid := serverOf(cfg.Database); pid > 0 {
			kill := "kill " + strconv.Itoa(pid)
			if runtime.GOOS == "windows" {
				kill = "taskkill /PID " + strconv.Itoa(pid)
			}
			how = fmt.Sprintf("process %d has this configuration's database: stop it first, with Ctrl-C in its terminal or with %s", pid, kill)
		}
		return fmt.Errorf("a service already answers at %s; %s, or check it with gramux status%s", base, how, c.configArg(file))
	}
	return nil
}

func (c *cli) serveCmd(ctx context.Context, args []string) error {
	fs := c.flags("serve", c.out)
	path := fs.String("config", "", "configuration file")
	format := fs.String("log-format", "text", "log format: text or json")
	level := fs.String("log-level", "info", "log level: debug, info, warn or error")
	if done, err := parse(fs, args); done {
		return err
	}
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(*level)); err != nil {
		return fmt.Errorf("--log-level %q: want debug, info, warn or error", *level)
	}
	opts := &slog.HandlerOptions{Level: lv}
	var h slog.Handler
	switch *format {
	case "text":
		h = slog.NewTextHandler(c.errOut, opts)
	case "json":
		h = slog.NewJSONHandler(c.errOut, opts)
	default:
		return fmt.Errorf("--log-format %q: want text or json", *format)
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	if err := c.notServing(ctx, cfg, file); err != nil {
		return err
	}
	return serve(ctx, cfg, c.getenv, slog.New(h), nil)
}

func (c *cli) loginCmd(ctx context.Context, args []string) error {
	fs := c.flags("login", c.out)
	path := fs.String("config", "", "configuration file; supplies the address and the owner token file")
	url := fs.String("url", "", "address of the running service (default from the configuration, else http://127.0.0.1:8787)")
	account := fs.String("account", "", "account id, as in the configuration")
	tokenFile := fs.String("token-file", "", "file holding a token with the accounts scope")
	repair := fs.Bool("repair", false, "bot accounts: forget the paired owner and pair again")
	if done, err := parse(fs, args); done {
		return err
	}
	if *account == "" {
		return errors.New("login needs --account ID")
	}
	token, err := c.tokenFrom(*tokenFile)
	if err != nil {
		return err
	}
	base := *url
	// The configuration supplies what was not given.
	if file, err := c.configPath(*path); err == nil {
		if cfg, err := config.Load(file); err == nil {
			if base == "" {
				base = diag.BaseURL(cfg.Listen)
			}
			if token == "" {
				token = ownerToken(file, cfg, *account)
			}
		} else if *path != "" {
			return err
		}
	}
	if base == "" {
		base = "http://127.0.0.1:8787"
	}
	if token == "" {
		return errors.New("login needs an owner token: --token-file FILE, GRAMUX_TOKEN, or an owner token file from gramux setup")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return login(ctx, loginOptions{
		URL: base, Account: *account, Token: token, Poll: 2 * time.Second, Out: c.out, Password: askPassword(c.out), Repair: *repair,
	})
}

func (c *cli) importCmd(ctx context.Context, args []string) error {
	// import keeps its own flags; the configuration defaults like the rest.
	has := false
	for _, a := range args {
		if a == "--config" || a == "-config" || strings.HasPrefix(a, "--config=") || strings.HasPrefix(a, "-config=") {
			has = true
		}
	}
	if !has && !containsHelp(args) {
		path, err := c.configPath("")
		if err != nil {
			return err
		}
		args = append([]string{"--config", path}, args...)
	}
	return c.importSession(ctx, args)
}

func containsHelp(args []string) bool {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			return true
		}
	}
	return false
}

func (c *cli) bridgeCmd(ctx context.Context, args []string) error {
	fs := c.flags("mcp", c.errOut) // stdout carries the protocol
	url := fs.String("url", "http://127.0.0.1:8787/mcp", "the running service's MCP endpoint")
	tokenFile := fs.String("token-file", "", "file holding the caller token")
	account := fs.String("account", "", "keep the agent to this account; otherwise multi-account calls must name one")
	tools := fs.String("tools", "", "sets and names of the tools to offer, such as core,bots or all; the everyday ones by default")
	if done, err := parse(fs, args); done {
		return err
	}
	to, err := neturl.Parse(*url)
	if err != nil {
		return err
	}
	if to.Scheme != "http" && to.Scheme != "https" {
		return fmt.Errorf("--url %q: want an http:// or https:// address", *url)
	}
	q := to.Query()
	for name, v := range map[string]string{"tools": *tools, "account": *account} {
		if v != "" {
			q.Set(name, v)
		}
	}
	to.RawQuery = q.Encode()
	token, err := c.tokenFrom(*tokenFile)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("mcp needs a token: --token-file FILE, GRAMUX_TOKEN or TELEGRAM_SERVICE_TOKEN")
	}
	return bridge(ctx, c.in, c.out, to.String(), token)
}
