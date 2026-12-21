package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/oauth"
)

// oauthCmd lists the remote clients that connected with OAuth, and
// revokes one.
func (c *cli) oauthCmd(ctx context.Context, args []string) error {
	if len(args) > 0 && (args[0] == "open" || args[0] == "close") {
		return c.oauthDoor(ctx, args[0], args[1:])
	}
	if len(args) == 0 || args[0] != "list" && args[0] != "revoke" {
		return errors.New("oauth needs open, close, list or revoke; run gramux help oauth")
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
	db, err := openDatabase(cfg)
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

// oauthDoor has the running service let new remote clients in for some minutes,
// or end that.
func (c *cli) oauthDoor(ctx context.Context, what string, args []string) error {
	fs := c.flags("oauth "+what, c.out)
	path := fs.String("config", "", "configuration file")
	minutes := app.DefaultOAuthOpen
	if what == "open" {
		fs.IntVar(&minutes, "minutes", minutes, "how long new clients can register and ask you, at most 60")
	}
	if done, err := parse(fs, args); done {
		return err
	}
	if minutes < 1 || minutes > app.MaxOAuthOpen {
		return fmt.Errorf("--minutes is 1 to %d", app.MaxOAuthOpen)
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	offers := cfg.OAuthAccesses()
	if len(offers) == 0 {
		return errors.New("the configuration has no oauth block, so there are no remote clients; run gramux help oauth")
	}
	base := diag.BaseURL(cfg.Listen)
	if !c.running(cfg.Listen) {
		return fmt.Errorf("no service answers at %s: start Gramux first: %s. It lets no new client in until you run this", base, c.startHow(file))
	}
	owner := anyOwner(file, slices.DeleteFunc(slices.Clone(cfg.Tokens), func(t config.Token) bool { return t.Tenant != offers[0].Tenant }))
	var body any
	if what == "open" {
		body = map[string]int{"minutes": minutes}
	}
	var out app.OAuthOpen
	if err := tellService(ctx, base+"/admin/oauth/"+what, owner, body, &out); err != nil {
		return fmt.Errorf("the service at %s did not do it: %w", base, err)
	}
	if out.Until == nil {
		fmt.Fprintln(c.out, "New remote clients are not let in any more. Those that are connected go on.")
		return nil
	}
	fmt.Fprintf(c.out, "New remote clients can register and ask for your consent until %s. Add the connector now. Approve on Telegram only what you started yourself.\n", out.Until.Local().Format("15:04:05"))
	return nil
}
