package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
)

// background returns the manager of the background service that runs this
// configuration now, or nil. One that gramux did not install is not returned.
func (c *cli) background(ctx context.Context, file string) serviceManager {
	if !c.isInstalled(file) {
		return nil
	}
	m, err := c.serviceManager()
	if err != nil || c.ownService(ctx, m) != nil || !m.running(ctx, c) {
		return nil
	}
	return m
}

// startHow says how to start the service of a configuration that does not run.
func (c *cli) startHow(file string) string {
	arg := diag.ConfigArg(file, c.getenv)
	if c.isInstalled(file) {
		return "gramux service start"
	}
	if _, err := c.serviceManager(); err != nil {
		return "gramux serve" + arg + " in another terminal"
	}
	return "gramux service install" + arg + " (in the background, also after a restart) or gramux serve" + arg + " (in another terminal)"
}

// startService starts or restarts the background service and waits until it
// answers.
func (c *cli) startService(ctx context.Context, m serviceManager, action, listen string) error {
	if err := m.control(ctx, c, action); err != nil {
		return fmt.Errorf("gramux service %s: %w", action, err)
	}
	if err := waitReady(ctx, diag.BaseURL(listen), serviceReadyWait); err != nil {
		return fmt.Errorf("the background service does not answer (%w); look at %s", err, m.logHint())
	}
	return nil
}

// ownerLogin signs a new account in with the owner's token of its tenant. In
// particular it never falls back to an agent's token from the shell.
func (c *cli) ownerLogin(ctx context.Context, cfg *config.Config, file, owner string, a config.Account, base string, phone bool) error {
	for _, t := range cfg.Tokens {
		if t.Name != owner || t.Tenant != a.Tenant || !access.IsOwner(t) || !slices.Contains(t.Accounts, a.ID) {
			continue
		}
		path, err := configfile.TokenPath(file, t.Name)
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
		return login(loginCtx, loginOptions{URL: base, Account: a.ID, ConfigArg: diag.ConfigArg(file, c.getenv), StartHow: c.startHow(file), Token: token, Poll: 2 * time.Second, Out: c.out, Password: askPassword(c.out), Phone: phone, Ask: c.askLogin()})
	}
	return errors.New("no matching owner token to sign in with")
}

// loginWords is the command that signs an account in.
func loginWords(id string, phone bool, arg string) string {
	if phone {
		arg = " --phone" + arg
	}
	return "gramux login " + id + arg
}

// connectNew brings a new account up: at a terminal, where the background
// service runs, it restarts it and signs the account in. Otherwise it says
// what to do.
func (c *cli) connectNew(ctx context.Context, doc *configfile.Doc, a config.Account, owner string, canLogin, phone bool) error {
	file, listen := doc.Path, doc.Listen()
	signIn := doc.Engine() == config.EngineGotd && a.Session == nil
	how := loginWords(a.ID, phone, diag.ConfigArg(file, c.getenv))
	m := c.background(ctx, file)
	if m == nil || !c.interactive {
		if c.running(listen) {
			fmt.Fprintf(c.out, "\nThe service at %s is running without this account. %s to connect it.\n", diag.BaseURL(listen), c.restartHow(file))
		} else {
			fmt.Fprintf(c.out, "\nStart Gramux to connect it: %s\n", c.startHow(file))
		}
		if signIn {
			fmt.Fprintf(c.out, "Then sign in: %s\n", how)
		}
		return nil
	}
	q := "\nRestart Gramux now to connect it"
	if signIn && canLogin {
		q = "\nRestart Gramux now and sign in"
	}
	ok, err := c.prompter().yes(q, true)
	if err != nil || !ok {
		fmt.Fprintf(c.out, "Later: gramux service restart")
		if signIn {
			fmt.Fprintf(c.out, ", then %s", how)
		}
		fmt.Fprintln(c.out)
		return nil // the account is saved
	}
	if err := c.startService(ctx, m, "restart", listen); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Gramux runs with the new account.")
	if !signIn || !canLogin {
		return nil
	}
	cfg, err := config.Load(file)
	if err != nil {
		return err
	}
	if err := c.ownerLogin(ctx, cfg, file, owner, a, diag.BaseURL(listen), phone); err != nil {
		return fmt.Errorf("sign-in failed: %w. The account is saved and Gramux keeps running. To try again: %s", err, how)
	}
	return nil
}

// loginAccount is the account to sign in or out, as what says: the one named, or the only one of
// the configuration that is signed in here.
func loginAccount(named, what string, cfg *config.Config) (string, error) {
	if named != "" {
		return named, nil
	}
	if cfg == nil {
		return "", fmt.Errorf("%s needs an account: gramux %s ACCOUNT", what, what)
	}
	var ids []string
	for _, a := range cfg.AccountList {
		if a.Session == nil && !slices.Contains(ids, a.ID) {
			ids = append(ids, a.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", errors.New("no account of this configuration signs in here; add one with gramux account add NAME --qr")
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("which account? gramux %s %s", what, strings.Join(ids, ", or gramux "+what+" "))
}
