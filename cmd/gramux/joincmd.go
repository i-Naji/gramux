package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/policy"
)

// joinCmd lets a request to join go that waits or had no answer, so that the
// account can ask again. It changes only the service's record, and works also
// while the service runs.
func (c *cli) joinCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "reset" {
		return errors.New("join needs reset; run gramux help join")
	}
	fs := c.flags("join reset", c.out)
	path := fs.String("config", "", "configuration file")
	account := fs.String("account", "", "the account that asked to join")
	tenant := fs.String("tenant", "", "tenant of the account, when the id is in several")
	source, done, err := parseWithName(fs, args[1:], "the CHANNEL: @handle, t.me or invite link")
	if done {
		return err
	}
	if *account == "" {
		return errors.New("join reset needs --account ID")
	}
	ref, err := policy.ParseSource(source)
	if err != nil {
		return fmt.Errorf("%q is not a channel: give @handle, a t.me link or an invite link", source)
	}
	cfg, _, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	var target engine.Account
	for a := range cfg.Accounts() {
		if a.User != *account || *tenant != "" && a.Tenant != *tenant {
			continue
		}
		if target.User != "" {
			return fmt.Errorf("account %s is in several tenants; name one with --tenant", *account)
		}
		target = a
	}
	if target.User == "" {
		return fmt.Errorf("account %q is not in the configuration", *account)
	}
	db, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	user, known, err := identity.New(db).Get(ctx, target)
	if err != nil {
		return err
	}
	if !known {
		return fmt.Errorf("account %s has not connected yet, so it asked to join nothing", target)
	}
	store := state.New(db)
	p, found, err := store.Peer(ctx, user.ID, ref)
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("account %s never asked about %s", target, ref)
	case p.Join != state.JoinUncertain && p.Join != state.JoinRequested:
		return fmt.Errorf("no request of account %s to join %s is open, so it can ask without a reset", target, ref)
	}
	if _, err := store.SetJoin(ctx, user.ID, ref, state.JoinNone); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "The request of account %s to join %s is forgotten here. Nothing changed at Telegram: if a request waits there, joining again asks the channel's admins a second time.\n", target, ref)
	return nil
}
