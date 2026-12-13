package main

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/i-Naji/gramux/internal/actions"
)

// actionCmd lists the writes whose outcome nobody knows, or that were sent in
// part, and forgets one of them. It changes only the service's record, and works
// also while the service runs.
func (c *cli) actionCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "list" && args[0] != "forget" {
		return errors.New("action needs list or forget; run gramux help action")
	}
	fs := c.flags("action "+args[0], c.out)
	path := fs.String("config", "", "configuration file")
	id := ""
	if args[0] == "forget" {
		name, done, err := parseWithName(fs, args[1:], "the ID of an action, from gramux action list")
		if done {
			return err
		}
		id = name
	} else if done, err := parse(fs, args[1:]); done {
		return err
	}
	cfg, _, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	db, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	store := actions.NewStore(db, c.now)
	open, err := store.Opens(ctx)
	if err != nil {
		return err
	}
	if id == "" {
		if len(open) == 0 {
			fmt.Fprintln(c.out, "No action has an unknown outcome.")
			return nil
		}
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tTIME (UTC)\tACCESS\tACCOUNT\tKIND\tTARGET\tOUTCOME")
		for _, o := range open {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s/%s\t%s\t%s\t%s\n", o.ID, o.Created.Format("2006-01-02 15:04"), o.Caller, o.Tenant, o.Account, o.Kind, o.Target, outcome(o))
		}
		return tw.Flush()
	}
	for _, o := range open {
		if o.ID != id {
			continue
		}
		if gone, err := store.Forget(ctx, id); err != nil {
			return err
		} else if !gone {
			break
		}
		fmt.Fprintf(c.out, "Forgot action %s: a %s by access %s on account %s/%s to %s, of %s UTC, %s.\n", id, o.Kind, o.Caller, o.Tenant, o.Account, o.Target,
			o.Created.Format("2006-01-02 15:04"), outcome(o))
		fmt.Fprintln(c.out, "Nothing changed at Telegram, and nothing was asked there.")
		if o.Key != "" {
			fmt.Fprintf(c.out, "Its idempotency key %q is new again: an agent that uses it makes the change again, even if it had arrived.\n", o.Key)
		}
		return nil
	}
	return fmt.Errorf("no action %s with an unknown or partial outcome; one that is done, was refused or is under way is not forgotten", id)
}

func outcome(o actions.Open) string {
	if o.Parts > 1 {
		return fmt.Sprintf("%d of %d messages arrived", o.Arrived, o.Parts)
	}
	return "nobody knows whether it arrived"
}
