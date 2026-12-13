package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
)

// reload reads the configuration file again and puts its accesses in the place
// of those that count now, all at once. Then it ends what belongs to accesses
// that are gone or changed. Other settings count only after a restart. A file
// that is not valid changes nothing.
func (i *instance) reload(ctx context.Context) (app.Reloaded, error) {
	ctx, end, err := i.work.Write(ctx)
	if err != nil {
		return app.Reloaded{}, err
	}
	defer end()
	i.reloading.Lock()
	defer i.reloading.Unlock()
	next, err := config.Load(i.file)
	if err != nil {
		return app.Reloaded{}, &app.InputError{Field: "configuration", Problem: "was not taken, and nothing changed: " + err.Error()}
	}
	now := i.authority.Config()
	out := app.Reloaded{File: i.file, Restart: now.NeedsRestart(next)}
	out.Added, out.Changed, out.Removed = now.AccessChanges(next)
	out.Lists = now.ListChanges(next)
	if i.runner == nil && slices.ContainsFunc(next.Tokens, mayResearch) {
		out.Restart = append(out.Restart, "tokens: research jobs run only after a restart, because no access could start them before")
	}
	if err := i.authority.Replace(next); err != nil {
		return app.Reloaded{}, err
	}
	// From here on the old accesses do nothing more. The rest is done whether
	// the caller waits for it or not.
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var errs []error
	if o := i.authority.OAuth; o != nil {
		if out.Clients, err = o.EndLeftBehind(ctx); err != nil {
			errs = append(errs, fmt.Errorf("remote clients: %w", err))
		}
	}
	out.Sessions = i.mcp.EndLeftBehind(ctx)
	if out.Approvals, out.Jobs, err = i.svc.EndLeftBehind(ctx); err != nil {
		errs = append(errs, fmt.Errorf("what waits: %w", err))
	}
	if err := errors.Join(errs...); err != nil {
		out.Problem = "the new accesses count, but not all that belongs to the old ones could be ended; it does nothing more, and reloading again ends it"
		i.log.Error("reload: what belongs to ended accesses could not be ended", "err", err)
	}
	i.log.Info("accesses reloaded", "file", i.file, "added", out.Added, "changed", out.Changed, "removed", out.Removed, "changed_lists", out.Lists, "remote_clients_ended", out.Clients, "sessions_closed", out.Sessions,
		"approvals_ended", out.Approvals, "jobs_ended", out.Jobs, "needs_restart", out.Restart)
	return out, nil
}

// reloadOn reloads at each signal until ctx ends.
func (i *instance) reloadOn(ctx context.Context, signals <-chan os.Signal) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
			if i.file == "" {
				continue
			}
			if _, err := i.reload(ctx); err != nil {
				i.log.Error("the configuration was not reloaded; serving goes on with the accesses as they were", "err", err)
			}
		}
	}
}
