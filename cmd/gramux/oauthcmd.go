package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// oauthCmd lists the remote clients that connected with OAuth, and
// revokes one.
func (c *cli) oauthCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "list" && args[0] != "revoke" {
		return errors.New("oauth needs list or revoke; run gramux help oauth")
	}
	fs := c.flags("oauth "+args[0], c.out)
	path := fs.String("config", "", "configuration file")
	var id string
	var done bool
	var err error
	if args[0] == "revoke" {
		id, done, err = parseWithName(fs, args[1:], "the CLIENT_ID, from gramux oauth list")
	} else {
		done, err = parse(fs, args[1:])
	}
	if done {
		return err
	}
	cfg, _, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(cfg.Database); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no database at %s yet", cfg.Database)
	}
	db, err := sqlite.OpenFor(cfg.Database, databaseFeatures(cfg, cfg.Light()))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	srv := &oauth.Server{DB: db, Now: c.now}
	if args[0] == "revoke" {
		found, err := srv.Revoke(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("there is no client %s", id)
		}
		fmt.Fprintf(c.out, "Revoked %s: its tokens stop working now, and it must ask again to connect.\n", id)
		return nil
	}
	list, err := srv.Clients(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(c.out, "No remote clients have registered.")
	}
	for _, cl := range list {
		holds := "no live tokens"
		if len(cl.Accesses) > 0 {
			holds = "holds access " + strings.Join(cl.Accesses, ", ")
		}
		fmt.Fprintf(c.out, "%s  %s  registered %s  %s\n", cl.ID, cl.Name, cl.Created.Format("2006-01-02"), holds)
	}
	return nil
}
