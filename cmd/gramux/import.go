package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/gotd/td/session"
	"github.com/gotd/td/session/tdesktop"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
)

// importSession writes an existing Telegram authorization as an account's
// session file: one from Telegram Desktop's tdata folder, or a session string
// of Telethon, Pyrogram, GramJS or gogram. The credential is read from a
// file, never from the command line, and is never printed.
func (c *cli) importSession(ctx context.Context, args []string) error {
	out := c.out
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(out)
	path := flags.String("config", "", "configuration file")
	tenant := flags.String("tenant", "", "tenant owning the account")
	account := flags.String("account", "", "account id, as in the configuration")
	stringFile := flags.String("session-file", "", "file holding a session string (Telethon, Pyrogram, GramJS, gogram)")
	tdata := flags.String("tdata", "", "Telegram Desktop's tdata folder")
	passcodeFile := flags.String("passcode-file", "", "file holding Telegram Desktop's local passcode, if it has one")
	which := flags.Int("tdata-account", 0, "which account of the tdata folder, from 0")
	force := flags.Bool("force", false, "replace the account's session file if there is one")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || *account == "" {
		return errors.New("import needs --config FILE and --account ID")
	}
	if (*stringFile == "") == (*tdata == "") {
		return errors.New("import needs one of --session-file FILE or --tdata DIR")
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	var target engine.Account
	for a := range cfg.Accounts() {
		if a.User == *account && (*tenant == "" || a.Tenant == *tenant) {
			if target.User != "" {
				return errors.New("ambiguous account: specify --tenant")
			}
			target = a
		}
	}
	if target.User == "" {
		return fmt.Errorf("account %q is not in the configuration", *account)
	}

	for _, a := range cfg.AccountList {
		if a.Tenant == target.Tenant && a.ID == target.User && a.Session != nil {
			return errors.New("remove the in-place session before importing")
		}
	}
	var data *session.Data
	var from string
	if *stringFile != "" {
		raw, err := os.ReadFile(*stringFile)
		if err != nil {
			return err
		}
		if data, err = session.StringSession(strings.TrimSpace(string(raw))); err != nil {
			return errors.New("the file does not hold a session string of a known library")
		}
		from = "session string"
	} else {
		var passcode []byte
		if *passcodeFile != "" {
			raw, err := os.ReadFile(*passcodeFile)
			if err != nil {
				return err
			}
			passcode = []byte(strings.TrimRight(string(raw), "\r\n"))
		}
		accounts, err := tdesktop.Read(*tdata, passcode)
		if err != nil {
			return fmt.Errorf("read the tdata folder: %w", err)
		}
		if *which < 0 || *which >= len(accounts) {
			return fmt.Errorf("the tdata folder holds %d accounts; --tdata-account is from 0 to %d", len(accounts), len(accounts)-1)
		}
		if data, err = session.TDesktopSession(accounts[*which]); err != nil {
			return fmt.Errorf("convert the tdata account: %w", err)
		}
		from = "Telegram Desktop"
	}

	// The service reads the session on every connection and writes it back, so
	// it is replaced only while nobody serves.
	freeDatabase, err := lockDatabase(cfg)
	if err != nil {
		return err
	}
	defer freeDatabase()
	if err := c.notServing(ctx, cfg, *path); err != nil {
		return err
	}
	freeSession, err := lockSessions(cfg, target)
	if err != nil {
		return err
	}
	defer freeSession()
	file := sessionFile(cfg, target)
	if _, err := os.Stat(file); err == nil && !*force {
		return fmt.Errorf("%s already has a session; pass --force to replace it", target)
	}
	if err := (&session.Loader{Storage: &session.FileStorage{Path: file}}).Save(ctx, data); err != nil {
		return err
	}
	if err := os.Chmod(file, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(file+".imported", []byte("external\n"), 0600); err != nil {
		return err
	}
	fmt.Fprintf(out, "Imported a %s authorization for %s (DC %d) into %s.\n", from, target, data.DC, file)
	fmt.Fprintln(out, "Restart serve to use it. The service now shares this authorization with the app it came from:")
	fmt.Fprintln(out, "if both connect at once Telegram may end it for both. A QR login gives the service an authorization of its own.")
	return nil
}
