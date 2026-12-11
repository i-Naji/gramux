// Command gramux connects Telegram accounts to agents over MCP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	neturl "net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/version"
)

const usage = `Connect your agent to Telegram.

Get started
  gramux serve                       run the service (MCP at /mcp and administration)

Accounts and access
  gramux login --account ID          connect a managed account: scan a QR code with your phone
  gramux import --account ID ...     copy an existing authorization (Telethon, Pyrogram, GramJS,
                                     gogram session string, or Telegram Desktop tdata)

Agents
  gramux mcp [--url URL] [--token-file FILE] [--account ID] [--tools LIST]
                                     stdio MCP launcher that forwards to the running service

More
  gramux migrate                     upgrade the database offline
  gramux demo                        scripted walkthrough on the fixture; no network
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
	"serve":   "gramux serve [--config FILE]\n\nRuns the service in the foreground until interrupted. It upgrades the database on start.\nConfiguration changes take effect when serve restarts.",
	"migrate": "gramux migrate [--config FILE]\n\nUpgrades an existing database without starting the service.",
	"login": `gramux login --account ID [--config FILE] [--url URL] [--token-file FILE]

Connects a managed account through the running service: shows a QR code to scan
in Telegram (Settings, Devices, Link Desktop Device) and asks for the two-step
password if the account has one. The owner token comes from --token-file,
GRAMUX_TOKEN, TELEGRAM_SERVICE_TOKEN, or the owner token file next to the
configuration, in that order.`,
	"import": `gramux import --account ID (--session-file FILE | --tdata DIR) [--config FILE]
             [--tenant ID] [--passcode-file FILE] [--tdata-account N] [--force]

Copies an existing authorization into the account's own session file. Stop the
service first. The credential is read from a file, never from the command line.`,
	"mcp": `gramux mcp [--url URL] [--token-file FILE] [--account ID] [--tools LIST]

The stdio launcher reads MCP messages on stdin and
forwards each to the running service; stdout carries only the protocol. The
token comes from --token-file, GRAMUX_TOKEN or TELEGRAM_SERVICE_TOKEN.`,
	"demo":    "gramux demo\n\nRuns scripted jobs on the built-in fixture. No account or network is needed.",
	"token":   "gramux token\n\nPrints a new caller token and the hash to put in a configuration by hand.\nsetup and access add do this for you.",
	"version": "gramux version",
}

// cli is what a command may use. Tests replace its parts.
type cli struct {
	in          io.Reader
	out, errOut io.Writer
	getenv      func(string) string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &cli{
		in: os.Stdin, out: os.Stdout, errOut: os.Stderr, getenv: os.Getenv,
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
	c := &cli{in: strings.NewReader(""), out: out, errOut: out, getenv: getenv}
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
	case "serve", "migrate":
		return c.serveCmd(ctx, args[0], args[1:])
	case "login":
		return c.loginCmd(ctx, args[1:])
	case "import":
		return c.importCmd(ctx, args[1:])
	case "mcp":
		if len(args) > 1 {
			switch args[1] {
			case "help":
				fmt.Fprintln(c.errOut, help["mcp"])
				return nil
			}
			if !strings.HasPrefix(args[1], "-") {
				return fmt.Errorf("mcp %s: unknown; use mcp add, mcp remove, or flags for the launcher", args[1])
			}
		}
		return c.bridgeCmd(ctx, args[1:])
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
		return nil, path, fmt.Errorf("no configuration at %s; write one, or pass --config FILE", path)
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

func (c *cli) serveCmd(ctx context.Context, name string, args []string) error {
	fs := c.flags(name, c.out)
	path := fs.String("config", "", "configuration file")
	if done, err := parse(fs, args); done {
		return err
	}
	cfg, _, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	if name == "migrate" {
		if _, err := os.Stat(cfg.Database); err != nil {
			return err
		}
		db, err := sqlite.OpenFor(cfg.Database, databaseFeatures(cfg, cfg.Light()))
		if err != nil {
			return err
		}
		return db.Close()
	}
	base := diag.BaseURL(cfg.Listen)
	if r := diag.Probe(ctx, base, "/healthz", time.Second); r.Status == diag.OK {
		return fmt.Errorf("a service already answers at %s; stop it first", base)
	}
	log := slog.New(slog.NewTextHandler(c.errOut, nil))
	return serve(ctx, cfg, c.getenv, log, nil)
}

func (c *cli) loginCmd(ctx context.Context, args []string) error {
	fs := c.flags("login", c.out)
	path := fs.String("config", "", "configuration file; supplies the address and the owner token file")
	url := fs.String("url", "", "address of the running service (default from the configuration, else http://127.0.0.1:8787)")
	account := fs.String("account", "", "account id, as in the configuration")
	tokenFile := fs.String("token-file", "", "file holding a token with the accounts scope")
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
		return errors.New("login needs an owner token: --token-file FILE, GRAMUX_TOKEN")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return login(ctx, loginOptions{
		URL: base, Account: *account, Token: token, Poll: 2 * time.Second, Out: c.out, Password: askPassword(c.out),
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
	return importSession(ctx, args, c.out)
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
