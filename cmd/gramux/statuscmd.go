package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/diag"
)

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
	if c.elsewhere(file, *path) {
		return errQuiet
	}
	lines, failed := diag.Summary(ctx, c.diagOptions(file, 2*time.Second))
	for _, l := range lines {
		fmt.Fprintln(c.out, l)
	}
	fmt.Fprintln(c.out, "hook      ", c.hookSummary(file))
	if failed {
		return errQuiet
	}
	return nil
}

// diagOptions are what the checks need to know of a configuration here.
func (c *cli) diagOptions(file string, timeout time.Duration) diag.Options {
	how := c.restartHow(file)
	return diag.Options{ConfigPath: file, Timeout: timeout, Getenv: c.getenv, Start: c.startHow(file), Restart: strings.ToLower(how[:1]) + how[1:]}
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
	if c.elsewhere(file, *path) {
		return errQuiet
	}
	about := c.diagOptions(file, 0)
	o.ConfigPath, o.Getenv, o.Start, o.Restart = file, c.getenv, about.Start, about.Restart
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

// elsewhere reports, and says, that the default configuration is missing while
// another one sits beside it. Checking the missing one would only advise
// setup, which would begin a second configuration.
func (c *cli) elsewhere(file, flag string) bool {
	if _, err := os.Stat(file); err == nil {
		return false
	}
	hint := c.otherConfigs(file, flag)
	if hint == "" {
		return false
	}
	fmt.Fprintf(c.out, "config     %s: not there\nfound      %s\n", file, hint)
	return true
}
