package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/session/tdesktop"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/filelock"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/private"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// importSession writes an existing Telegram authorization as an account's
// session file: one from Telegram Desktop's tdata folder, a .session file of
// Telethon or Pyrogram, or a session string of those, GramJS or gogram. The credential is read from a
// file, never from the command line, and is never printed.
//
// With --force it replaces a session, which may be of another Telegram user:
// the old session is set aside, and what the old user left is cleared. With
// --force alone it does only that, for an account that signs in by itself, such
// as a bot.
func (c *cli) importSession(ctx context.Context, args []string) error {
	out := c.out
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(out)
	path := flags.String("config", "", "configuration file")
	tenant := flags.String("tenant", "", "tenant owning the account")
	accountID := flags.String("account", "", "account id, as in the configuration")
	stringFile := flags.String("session-file", "", "a .session file of Telethon or Pyrogram, or a file holding a session string (Telethon, Pyrogram, GramJS, gogram)")
	tdata := flags.String("tdata", "", "Telegram Desktop's tdata folder")
	passcodeFile := flags.String("passcode-file", "", "file holding Telegram Desktop's local passcode, if it has one")
	which := flags.Int("tdata-account", 0, "which account of the tdata folder, from 0")
	force := flags.Bool("force", false, "replace the account's session, which is set aside, and clear its pending approvals, jobs and caches. Without a source: only that, for a bot or a QR login")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("import: unexpected argument %q", flags.Arg(0))
	}
	if *accountID == "" {
		return errors.New("import needs --account ID")
	}
	// A value that is missing, such as an unset variable, must not turn this
	// into the command without a source.
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for name, value := range map[string]string{"session-file": *stringFile, "tdata": *tdata, "passcode-file": *passcodeFile} {
		if given[name] && value == "" {
			return fmt.Errorf("--%s was given without a path", name)
		}
	}
	for _, name := range []string{"tdata-account", "passcode-file"} {
		if given[name] && !given["tdata"] {
			return fmt.Errorf("--%s goes with --tdata DIR, which is missing", name)
		}
	}
	forgetOnly := *force && *stringFile == "" && *tdata == ""
	if (*stringFile == "") == (*tdata == "") && !forgetOnly {
		return errors.New("import needs one of --session-file FILE or --tdata DIR, or --force alone to let the account be another Telegram user")
	}
	cfg, configured, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	var target engine.Account
	for a := range cfg.Accounts() {
		if a.User == *accountID && (*tenant == "" || a.Tenant == *tenant) {
			if target.User != "" {
				return errors.New("ambiguous account: specify --tenant")
			}
			target = a
		}
	}
	if target.User == "" {
		return fmt.Errorf("account %q is not in the configuration", *accountID)
	}

	var account config.Account
	for _, a := range cfg.AccountList {
		if a.Tenant == target.Tenant && a.ID == target.User {
			account = a
		}
	}
	if account.Session != nil && !forgetOnly {
		return errors.New("remove the in-place session before importing")
	}
	var data *session.Data
	var from string
	switch {
	case forgetOnly:
	case *stringFile != "":
		if data, from, err = readSession(ctx, *stringFile); err != nil {
			return err
		}
	default:
		var passcode []byte
		if *passcodeFile != "" {
			if err := refuseOpen("--passcode-file", *passcodeFile); err != nil {
				return err
			}
			raw, err := private.Read(*passcodeFile)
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
	if err := c.notServing(ctx, cfg, configured); err != nil {
		return err
	}
	if cfg.Sessions == "" {
		return fmt.Errorf("the configuration has no sessions folder: an import is for the %s engine, and this one is %s", config.EngineGotd, cfg.Engine)
	}
	freeSession, err := lockSessions(cfg, target)
	if err != nil {
		return err
	}
	defer freeSession()
	file := sessionFile(cfg, target)
	if _, err := os.Stat(file); err == nil && !*force {
		return fmt.Errorf("%s already has a session; pass --force to replace it, which also clears its pending approvals, jobs and caches", target)
	}
	if *force {
		aside, err := setAside(file, time.Now())
		if err != nil {
			return fmt.Errorf("nothing was changed: keep a copy of the old session: %w", err)
		}
		// Before the session: if this stops in between, the old user goes on
		// with nothing, and never the new one with what the old one left.
		if err := forget(ctx, out, cfg, account); err != nil {
			if aside != "" {
				err = fmt.Errorf("%w. The session is still in its place; a copy of it is in %s, which the next try uses again", err, aside)
			}
			return err
		}
		if aside != "" {
			fmt.Fprintf(out, "The old session is in %s, readable only by you. Its authorization is still open at Telegram. If nobody needs it, end it in Telegram under Settings, Devices (a bot's ends when @BotFather revokes its token), and delete the file.\n", aside)
		}
	}
	if forgetOnly {
		for _, f := range []string{file, file + ".imported"} { // set aside above
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		arg := diag.ConfigArg(configured, c.getenv)
		next := "start Gramux (" + c.startHow(configured) + "), then sign in with gramux login " + target.User + arg
		switch {
		case account.IsBot():
			next = "check bot_token_file, start Gramux (" + c.startHow(configured) + "), then pair the bot with gramux login " + target.User + arg
		case account.Session != nil:
			next = "start Gramux to use the configured session: " + c.startHow(configured)
		}
		fmt.Fprintf(out, "%s can be another Telegram user now. Next: %s\n", target, next)
		return nil
	}
	mem := &session.StorageMemory{}
	if err := (&session.Loader{Storage: mem}).Save(ctx, data); err != nil {
		return err
	}
	raw, err := mem.Bytes(nil)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".imported", []byte("external\n"), 0600); err != nil {
		return err
	}
	if file, err = filelock.Real(file); err != nil {
		return err
	}
	if err := configfile.WriteAtomic(file, raw, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "Imported a %s authorization for %s (DC %d) into %s.\n", from, target, data.DC, file)
	fmt.Fprintf(out, "Start Gramux to use it: %s.\nKeep the original app disconnected. Telegram may end the shared session if both connect at once.\n", c.startHow(configured))
	return nil
}

// setAside copies an account's session, and its mark as an imported one, to
// files beside it that replace none, and returns the first one's path. A copy
// that is there already is kept as the one. Without a session it is "".
func setAside(file string, now time.Time) (string, error) {
	if info, err := os.Stat(file); errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular() && info.Size() == 0 {
		return "", nil
	} else if err != nil {
		return "", err
	}
	aside, err := copyOf(file)
	if err == nil && aside == "" {
		aside, err = configfile.CopyAside(file, "old-", now)
	}
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(file + ".imported"); err != nil || !info.Mode().IsRegular() {
		return aside, nil
	}
	return aside, os.WriteFile(aside+".imported", []byte("external\n"), 0o600)
}

// copyOf returns the copy of a session that was set aside before, or "".
func copyOf(file string) (string, error) {
	want, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !strings.HasPrefix(e.Name(), filepath.Base(file)+".old-") || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows" {
			continue
		}
		name := filepath.Join(filepath.Dir(file), e.Name())
		if have, err := os.ReadFile(name); err == nil && bytes.Equal(have, want) {
			return name, nil
		}
	}
	return "", nil
}

// forget clears what an account's Telegram user left in the database, and says
// what that was and what stays.
func forget(ctx context.Context, out io.Writer, cfg *config.Config, account config.Account) error {
	a := engine.Account{Tenant: account.Tenant, User: account.ID}
	db, err := sqlite.OpenExisting(cfg.Database)
	if errors.Is(err, sqlite.ErrNoDatabase) {
		return nil // it never ran
	}
	if err != nil {
		return err
	}
	cleared, err := identity.New(db).Forget(ctx, a, account.IsBot(), time.Now())
	if err = errors.Join(err, db.Close()); err != nil {
		return fmt.Errorf("nothing was imported: clear what %s left: %w", a, err)
	}
	caches := ", its chat list and other caches"
	if !cleared.Known {
		caches = ", what was cached under its name"
	}
	fmt.Fprintf(out, "Cleared what %s left: %s, %s%s, and a bot's pairing with its owner.\n", a,
		counted(cleared.Approvals, "pending approval"), counted(cleared.Jobs, "research job"), caches)
	if !cleared.Known {
		fmt.Fprintln(out, "Not cleared: who the account was is not on record, so the old user's chat list, update positions and chat addresses could not be told from others'. They go by the Telegram user, and the new one does not see them.")
	}
	fmt.Fprintln(out, "The journal of sends and the audit log are kept.")
	fmt.Fprintf(out, "Files are kept too, in %s. Agents can no longer send what was downloaded. What you put in %s can be sent as the new user: move it away if it should not.\n",
		filepath.Join(cfg.FilesDir(), a.Tenant, a.User), app.OwnerFolder)
	return nil
}

func counted(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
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
	return c.importSession(ctx, args)
}
