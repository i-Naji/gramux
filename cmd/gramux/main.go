// Command gramux connects Telegram accounts to agents over MCP.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/version"
	"golang.org/x/term"
)

// greeting is what gramux says without a command.
const greeting = `Gramux gives your agent access to Telegram, within limits you set.

  gramux demo      see it work on made-up chats, without an account
  gramux setup     connect your Telegram account and choose what the agent may do
  gramux serve     run Gramux in this terminal, or gramux service install to run
                   it in the background; the agent needs it running
  gramux status    what is connected, and what to do next
  gramux doctor    check every step from the config to the agent's tools
  gramux help      all commands

First time: https://github.com/i-Naji/gramux/blob/main/docs/start.md
`

const usage = `Gramux gives your agent access to Telegram, within limits you set.

Get started
  demo                         see it work on made-up chats, without an account
  setup                        connect your account and choose what the agent may do
  serve                        run the service
  status                       what is connected, and what to do next
  doctor                       check every step from the config to the agent's tools

Accounts
  account list|add|remove      your Telegram accounts and bots
  login [ACCOUNT]              scan a QR code, use --phone, or pair a bot with you
  logout [ACCOUNT]             end a login that Gramux made at Telegram
  import --account ID          copy a session from Telethon, Pyrogram, GramJS, gogram
                               or Telegram Desktop

Agents
  access list|show|add|revoke  what each agent may do
  access allow|remove NAME read|send CHAT...
  access block|unblock NAME CHAT...
                               change one thing and keep the rest
  mcp add|remove CLIENT        connect codex, claude or cursor; manual prints the settings
  mcp [flags]                  what the client runs: passes its messages to the service
  skill install|uninstall      a short guide for the agent
  audit                        what agents wrote, and what was refused

Your own bot
  hook install|on|off|status|test|uninstall
                               answer Claude Code and Codex prompts in Telegram
  alert list|add|remove        messages that your bot tells you about
  oauth open|close|list|revoke claude.ai, ChatGPT and other remote clients

Data
  backup FILE                  copy the database, also while the service runs
  compact                      shrink the database file; stop the service first
  action list|forget           writes with an unknown outcome
  join reset CHANNEL           let an account ask to join a channel again
  health                       exit 0 when the service is ready
  token                        make a token for a configuration written by hand
  version

gramux help COMMAND explains one command. Commands that read the configuration
take --config FILE. The default is $GRAMUX_CONFIG, else
$XDG_CONFIG_HOME/gramux/config.json, else ~/.config/gramux/config.json.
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
With a paired owner bot, you can opt into Telegram permission prompts.

Without a terminal, or with --non-interactive, everything comes from flags and
nothing is registered or installed unless named. A live account is never chosen
for you: name it with --account.`,
	"service": `gramux service install [--config FILE]   run gramux serve at login, as your user
gramux service start|stop|restart|status|uninstall

  TELEGRAM_API_ID=... TELEGRAM_API_HASH=... gramux service install
      writes the hash once to ~/.config/gramux/api_hash (owner only); the
      service reads it from there, so the unit holds no secret.
  macOS: a LaunchAgent (~/Library/LaunchAgents/gramux.plist), log in ~/Library/Logs/gramux.log
  Linux: a systemd user unit; run loginctl enable-linger to start before login.
  Windows: a Task Scheduler task that runs at your logon (no admin needed);
      the launcher and log are in %LOCALAPPDATA%\gramux.`,
	"serve": `gramux serve [--config FILE] [--log-format text|json] [--log-level debug|info|warn|error]
             [--log-file FILE]

Runs the service in the foreground until interrupted. For real accounts it needs
the Telegram API ID and hash that gramux setup saved, or TELEGRAM_API_ID and
TELEGRAM_API_HASH in its environment. --log-file FILE writes the log there and
keeps it and one older file to 10 MB each. It takes the database and
its session files for itself, so a second service on them does not start. A
database is checked before it is opened. SIGHUP makes it read the accesses in the configuration again; an
invalid file changes nothing. Other changes take effect when serve restarts.
Closing the terminal does not stop it, because that sends SIGHUP as well: press
Ctrl-C first, or end the process with kill.`,
	"compact": `gramux compact [--config FILE]

Stop the service first. Rebuilds the database and truncates its write-ahead
log. Allow twice the database size in free space. Reports sizes in bytes.`,
	"backup": `gramux backup FILE [--config FILE]

Copies the database to FILE, a new file that only you can read, and checks the
copy. The service can keep running. It also lists incomplete backups left by
interrupted commands. Sessions, the configuration and tokens are not in it.
To restore: stop the service, move the database and its -wal and -shm files
away, and put FILE in the database's place.`,
	"login": `gramux login [ACCOUNT] [--phone] [--config FILE] [--url URL] [--token-file FILE]
             [--repair]

Gramux has to run. ACCOUNT can be left out if there is only one. For a user
account, scan the QR code in Telegram under Settings, Devices, Link Desktop
Device, or add --phone to type your phone number and the code Telegram sends.
Neither is saved. Enter your two-step password if asked. For a bot, open the private link and press Start. Use --repair
only to forget its paired owner and pair again.

The owner token comes from --token-file, GRAMUX_TOKEN or the owner token file
next to the configuration, in that order.`,
	"logout": `gramux logout [ACCOUNT] [--config FILE] [--url URL] [--token-file FILE]

Signs the account out at Telegram. Gramux has to run. The account, its accesses
and its data stay; sign in again with gramux login. Only a login that Gramux
made itself is ended: one from Telegram Desktop or an import belongs to that
app as well. If Telegram does not answer, nothing changes. To take the account
out of Gramux too: gramux account remove ACCOUNT --sign-out.`,
	"import": `gramux import --account ID [--session-file FILE | --tdata DIR] [--config FILE]
             [--tenant ID] [--passcode-file FILE] [--tdata-account N] [--force]

Stop the service first. Choose one source to copy into the account's session
file. Only --force can run without a source.

An account stays the Telegram user it first was. --force lets it be another: it
clears the account's pending approvals, research jobs and caches, and a bot's
pairing with its owner, and sets the old session aside in a file beside it. With
a source, that session takes its place: give it also if you imported it before
and it was refused. --force alone is for a bot with a new token, or a new login
with gramux login. The journal of sends, the audit log and files are kept, but
agents can send only what you put in owner/, not what was downloaded.`,
	"hook": `gramux hook install|uninstall [--client claude,codex] [--dry-run]
gramux hook on [--for DURATION] | off | status
gramux hook test [claude|codex] [--wait 5m] [--access hook]
gramux hook claude|codex [--wait 5m] [--access hook]

All commands accept --config FILE. Pair the owner bot before installing.
The hook starts off. Review it in Codex /hooks, then run gramux hook on.
Commands and tool inputs go to Telegram. Filters can miss secrets.
gramux hook test sends a sample command, question and plan. It runs nothing.
If you do not answer, the client handles the prompt. The wait limit is 9m.
A shell running as you can read the token or change the hook.`,
	"mcp": `gramux mcp [--url URL] [--token-file FILE] [--account ID] [--tools LIST]
gramux mcp add CLIENT [--access NAME] [--name telegram] [--tools LIST] [--account ID]
                      [--dry-run] [--replace] [--file FILE] [--config FILE]
gramux mcp remove CLIENT [--name telegram] [--access NAME] [--revoke [--tenant T]]
                         [--force] [--dry-run] [--file FILE] [--config FILE]

Without add or remove: the stdio launcher. It reads MCP messages on stdin and
forwards each to the running service; stdout carries only the protocol. The
token comes from --token-file or GRAMUX_TOKEN.

add registers the launcher with codex or claude through their own commands,
or merges it into Cursor's ~/.cursor/mcp.json; manual prints the entries for any
client. The registration uses the access called CLIENT unless --access names
another. remove deletes the registration; with --revoke it also deletes that
access and its token, or nothing if the access cannot be revoked.`,
	"account": `gramux account list [--config FILE]
gramux account add ID [--tenant T] (--qr | --phone | --tdata DIR [--tdata-account N]
                   [--passcode-file FILE] | --session-file FILE) [--mode light|normal]
gramux account add ID --bot-token-file FILE [--allow-users IDS] [--tenant T]
gramux account remove ID [--sign-out] [--tenant T] [--dry-run] [--yes] [--config FILE]

add configures another account. At a terminal it asks how to sign in, restarts
the background service and signs in; elsewhere it says what to do. --qr is a
login of its own; --tdata and --session-file use an existing authorization in
place and are read only when the service connects.

remove clears the account's local data, its own session and its access grants.
It stops the background service for this and starts it again; a gramux serve in
a terminal you stop yourself. Preview with --dry-run. Without a terminal, pass
--yes to confirm. The Telegram login stays open, unless --sign-out ends it first;
for that the background service has to run.`,
	"access": `gramux access list [--config FILE]
gramux access show NAME [--tenant T]
gramux access allow   NAME read|send CHAT...|all
gramux access remove  NAME read|send CHAT...|all
gramux access allow|remove NAME files
gramux access block   NAME [read|send] CHAT...
gramux access unblock NAME [read|send] CHAT...
gramux access renew   NAME SPAN
gramux access revoke  NAME [--tenant T] [--force]
gramux access add NAME --account IDS [--profile read-only|reply|research|custom]
                  [--chats IDS | --all-chats] [--send-to IDS | --send-to-all]
                  [--block IDS] [--block-read IDS] [--block-send IDS] [--sources LIST]
                  [--scopes LIST] [--bots LIST] [--allow-join] [--allow-deliver]
                  [--allow-files] [--allow-owner] [--owner-bot ID] [--allow-admin]
                  [--approve LIST] [--approve-chats IDS] [--approval-bot ID]
                  [--max-per-hour N] [--max-per-day N] [--max-new-per-day N]
                  [--max-deletes-per-day N]
                  [--expires TIME] [--rotate] [--replace-access] [--dry-run]
                  [--tenant T]

A CHAT is user:123, chat:123, channel:123, me, @username or "folder:Title".

  allow      let it read or send there; all is every chat, also later ones
  remove     take that back; remove read all leaves the chats you named
  block      keep a chat out whatever else is allowed; a block always wins.
             Without read or send it is for both
  unblock    end a block; what was allowed before counts again
  renew      move the end of the access by SPAN, such as 24h or 30d

These keep the rest of the access: its expiry, limits and approvals. They take
--dry-run, --tenant T and --config FILE. add --replace-access sets all of it.

Each access is a token for one agent. Its hash goes in the configuration and the
token in tokens/NAME.token beside it, readable only by you. read-only lists
chats and reads, searches and waits in the named chats. reply also sends to the
recipients. research searches the named public channels. When a name is in
several tenants, --tenant says which access is meant.

Changing an access's token, name or permissions ends what it asked for before:
its research jobs, the writes that wait for approval and its OAuth clients.
Every change is told to a running service at once, with the owner's token. If it
could not be told, the command fails; the same command again tells it. After
renew, restart it instead: a second renew adds the time twice.`,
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
chats is pushed. Restart Gramux after a change.`,
	"audit": `gramux audit [--config FILE] [--access NAME] [--account ID] [--since 7d] [--denied]
             [--limit 100] [--json]

Shows the audit log, newest first: every write an agent made through Gramux
(sends, edits, deletes, reactions, joins, downloads, bot presses, research
jobs) and every refused call, with the access, account, chat, outcome, the
ids of messages sent and the hash of the request. Message text is never
kept. Entries are kept for retention (default 90). Agents see their
own entries through the audit tool.`,
	"health": "gramux health [--config FILE] [--addr HOST:PORT] [--timeout 3s]\n\nExits 0 when the running service answers /readyz, and fails with the reason otherwise.\nMade for a container's health check; it contacts only the service at its own address.",
	"status": "gramux status [--config FILE]\n\nShows accounts, access, service health, bot connections and installed hooks.",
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
	// services, when set, replaces the system's service manager (tests).
	services func() (serviceManager, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal stops in order. After it they have their usual effect, so a
	// second one ends the process at once.
	context.AfterFunc(ctx, stop)
	colours()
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
		fmt.Fprint(c.out, greeting)
		return errQuiet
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
	case "service":
		return c.serviceCmd(ctx, args[1:])
	case "compact":
		return c.compactCmd(ctx, args[1:])
	case "backup":
		return c.backupCmd(ctx, args[1:])
	case "logout":
		return c.logoutCmd(ctx, args[1:])
	case "login":
		return c.loginCmd(ctx, args[1:])
	case "import":
		return c.importCmd(ctx, args[1:])
	case "hook":
		return c.hookCmd(ctx, args[1:])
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
	case "health":
		return c.healthCmd(ctx, args[1:])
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
	return fmt.Errorf("unknown command %q; gramux help lists them", args[0])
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

// loadConfig loads the configuration, explaining a missing one.
func (c *cli) loadConfig(flag string) (*config.Config, string, error) {
	path, err := c.configPath(flag)
	if err != nil {
		return nil, "", err
	}
	cfg, err := config.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, path, c.missingConfig(path, flag)
	}
	return cfg, path, err
}

// missingConfig is the error of a configuration that is not at path. When
// path is the default and other configurations sit beside it, it names them
// rather than sending the user to setup, which would begin a second one.
func (c *cli) missingConfig(path, flag string) error {
	if hint := c.otherConfigs(path, flag); hint != "" {
		return fmt.Errorf("no configuration at %s. %s", path, hint)
	}
	return fmt.Errorf("no configuration at %s; run gramux setup%s, or pass --config FILE", path, diag.ConfigArg(path, c.getenv))
}

// otherConfigs says which configurations are beside a default path that has
// none, or "" when the path was chosen or nothing is there.
func (c *cli) otherConfigs(path, flag string) string {
	if flag != "" || c.getenv(configfile.EnvConfig) != "" {
		return ""
	}
	others := configfile.Others(path)
	switch len(others) {
	case 0:
		return ""
	case 1:
		o := others[0]
		q := configfile.Quote(o.Path)
		return fmt.Sprintf("%s beside it is a Gramux configuration with %s: pass --config %s, or set %s=%s", filepath.Base(o.Path), plural(o.Accounts, "account"), q, configfile.EnvConfig, q)
	}
	names := make([]string, len(others))
	for i, o := range others {
		names[i] = fmt.Sprintf("%s (%s)", filepath.Base(o.Path), plural(o.Accounts, "account"))
	}
	return fmt.Sprintf("Gramux configurations beside it: %s. Pass --config FILE, or set %s", strings.Join(names, ", "), configfile.EnvConfig)
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// tokenFrom returns the token of --token-file, else GRAMUX_TOKEN.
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
	return strings.TrimSpace(c.getenv("GRAMUX_TOKEN")), nil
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
				kill = "taskkill /F /PID " + strconv.Itoa(pid)
			}
			how = fmt.Sprintf("process %d has this configuration's database: stop it first, with Ctrl-C in its terminal or with %s", pid, kill)
		}
		return fmt.Errorf("a service already answers at %s; %s, or check it with gramux status%s", base, how, diag.ConfigArg(file, c.getenv))
	}
	return nil
}

func containsHelp(args []string) bool {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			return true
		}
	}
	return false
}
