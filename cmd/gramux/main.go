// Command gramux connects Telegram accounts to agents over MCP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/version"
)

const usage = `Connect your agent to Telegram.

Get started
  gramux serve                       run the service (MCP at /mcp)

More
  gramux demo                        the chats of a scripted account; no network
  gramux token                       print a new caller token and its hash (manual configuration)
  gramux version
  gramux help COMMAND                details of a command

Every command that reads the configuration takes --config FILE. The default is
$GRAMUX_CONFIG, else $XDG_CONFIG_HOME/gramux/config.json, else ~/.config/gramux/config.json.
`

// help is the detail of each command, shown by "help CMD" and "CMD --help"
// before the command's flags.
var help = map[string]string{
	"serve":   "gramux serve [--config FILE]\n\nRuns the service in the foreground until interrupted.\nConfiguration changes take effect when serve restarts.",
	"demo":    "gramux demo\n\nLists the chats of a scripted account with their newest messages. No network is needed.",
	"token":   "gramux token\n\nPrints a new caller token and the hash to put in a configuration by hand.",
	"version": "gramux version",
}

// cli is what a command may use. Tests replace its parts.
type cli struct {
	out, errOut io.Writer
	getenv      func(string) string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &cli{
		out: os.Stdout, errOut: os.Stderr, getenv: os.Getenv,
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
	c := &cli{out: out, errOut: out, getenv: getenv}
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
		return c.serveCmd(ctx, args[0], args[1:])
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
	log := slog.New(slog.NewTextHandler(c.errOut, nil))
	return serve(ctx, cfg, log)
}
