package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/filelock"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// serviceStopWait is how long a stopped service may take to be gone. It gives
// changes that had begun ten seconds.
const serviceStopWait = 15 * time.Second

func (c *cli) accountRemove(ctx context.Context, args []string) (err error) {
	fs := c.flags("account remove", c.out)
	path := fs.String("config", "", "configuration file")
	tenant := fs.String("tenant", "", "tenant when several have this account ID")
	dry := fs.Bool("dry-run", false, "show the change and write nothing")
	yes := fs.Bool("yes", false, "remove without asking")
	signOut := fs.Bool("sign-out", false, "also end the login at Telegram, if Gramux made it")
	id, done, err := parseWithName(fs, args, "an account ID")
	if done {
		return err
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	if !doc.Exists {
		return fmt.Errorf("no configuration at %s", file)
	}
	original, err := doc.Bytes()
	if err != nil {
		return err
	}
	cfg, err := doc.Check()
	if err != nil {
		return err
	}
	// The background service is stopped for this and started again after it.
	// One in a terminal is the person's to stop.
	running := c.background(ctx, file)
	if running == nil {
		// Do not create or rewrite even a lock file for a preview. Take the
		// ordinary locks and check again after the owner has decided. The
		// background service holds them until it is stopped.
		if err := filelock.CheckBeside(cfg.Database); err != nil {
			return fmt.Errorf("database %s: %w", cfg.Database, err)
		}
		if err := c.notServing(ctx, cfg, file); err != nil {
			return err
		}
	}
	var target config.Account
	for _, a := range cfg.AccountList {
		if a.ID == id && (*tenant == "" || *tenant == a.Tenant) {
			if target.ID != "" {
				return fmt.Errorf("account %s is in several tenants, choose one with --tenant", id)
			}
			target = a
		}
	}
	if target.ID == "" {
		return fmt.Errorf("account %s is not configured in the selected tenant", id)
	}
	a := engine.Account{Tenant: target.Tenant, User: target.ID}
	var owner string // its token, read before the account leaves the accesses
	if *signOut {
		switch {
		case target.IsBot():
			return errors.New("--sign-out: a bot's login ends when @BotFather revokes its token")
		case target.Session != nil:
			return fmt.Errorf("--sign-out: %s uses another app's login, which would end too; end it in Telegram under Settings, Devices if you want that", a)
		case running == nil:
			return fmt.Errorf("--sign-out needs the background service. Start Gramux (%s), run gramux logout %s%s, stop it, and remove the account without --sign-out", c.startHow(file), a.User, diag.ConfigArg(file, c.getenv))
		}
		if owner = ownerToken(file, cfg, a); owner == "" {
			return errors.New("--sign-out needs the owner's token file, and there is none here")
		}
	}
	session := ""
	if cfg.Sessions != "" {
		session = sessionFile(cfg, a)
		if err := checkFolders(cfg.Sessions, filepath.Dir(session)); err != nil {
			return err
		}
		if running == nil {
			if err := filelock.CheckBeside(session); err != nil {
				return fmt.Errorf("session file of %s: %w", a, err)
			}
		}
	}
	if err := removable(cfg, a); err != nil {
		return err
	}
	dir := filepath.Join(cfg.FilesDir(), a.Tenant, a.User)
	fmt.Fprintf(c.out, "Remove %s from %s and its accesses. Save the previous configuration beside it.\n", a, file)
	tokens, err := c.dropAccount(doc, cfg, target)
	if err != nil {
		return err
	}
	next, err := doc.Check()
	if err != nil {
		return fmt.Errorf("the configuration would not be valid without %s: %w", a, err)
	}
	if next.Accounts()[a] || len(next.AccountList) != len(cfg.AccountList)-1 {
		return errors.New("cannot safely remove the account from the configuration")
	}
	if err := checkRemovalPaths(cfg, dir, session, tokens); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "End outstanding approvals and clear jobs, pairing and caches in %s.\n", cfg.Database)
	fmt.Fprintf(c.out, "Delete %s and this account's approval copies under %s.\n", filepath.Join(dir, app.ManagedFolder), filepath.Join(cfg.FilesDir(), ".staging"))
	if session != "" {
		fmt.Fprintf(c.out, "Delete %s and its .imported and .own files. Keep %s.old-* copies.\n", session, session)
	}
	fmt.Fprintf(c.out, "Keep %s and, until retention expires, the audit log and journal of sends in %s.\n", filepath.Join(dir, app.OwnerFolder), cfg.Database)
	fmt.Fprintln(c.out, "The chat list stays if another account uses the same Telegram user or the user is not on record.")
	if s := target.Session; s != nil {
		for _, path := range []string{s.TData, s.StringFile, s.PasscodeFile} {
			if path != "" {
				fmt.Fprintf(c.out, "Keep the authorization used in place at %s.\n", path)
			}
		}
	}
	if target.IsBot() {
		fmt.Fprintln(c.out, "Check bots lists if the bot's Telegram username differs from its account ID.")
		fmt.Fprintf(c.out, "Keep bot token file %s. The Telegram login stays open. Revoke the token with @BotFather.\n", target.BotToken)
	} else if *signOut {
		fmt.Fprintf(c.out, "First sign %s out at Telegram. If that fails, nothing is removed.\n", a)
	} else {
		fmt.Fprintln(c.out, "The Telegram login stays open. End it in Telegram under Settings, Devices, or here with --sign-out.")
	}
	if running != nil {
		fmt.Fprintln(c.out, "Stop the background service for this and start it again. Agents cannot reach it meanwhile.")
	}
	if *dry {
		return nil
	}
	if !*yes {
		if !c.interactive {
			return errors.New("without a terminal, pass --yes to remove the account")
		}
		ok, err := c.prompter().yes("Remove "+a.String()+"?", false)
		if err != nil || !ok {
			return err
		}
	}
	if *signOut {
		o := loginOptions{URL: diag.BaseURL(cfg.Listen), Account: a.User, Token: owner}
		if err := logout(ctx, o); err != nil {
			return fmt.Errorf("nothing was removed: %w. To remove the account without signing it out, leave out --sign-out", err)
		}
		fmt.Fprintf(c.out, "Signed %s out at Telegram.\n", a)
	}
	if running != nil {
		if err := running.control(ctx, c, "stop"); err != nil {
			return fmt.Errorf("stop the background service: %w", err)
		}
		// Whatever comes of the removal, the service runs again: the locks
		// taken below are free by then.
		defer func() {
			// Also when Ctrl-C ended the removal.
			if serr := c.startService(context.WithoutCancel(ctx), running, "start", cfg.Listen); serr != nil {
				err = errors.Join(err, serr)
				return
			}
			fmt.Fprintln(c.out, "The background service runs again.")
		}()
		// Its manager may answer before the process is gone.
		for end := time.Now().Add(serviceStopWait); filelock.CheckBeside(cfg.Database) != nil && time.Now().Before(end); {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	release, err := lockDatabase(cfg)
	if err != nil {
		return err
	}
	defer release()
	if err := c.notServing(ctx, cfg, file); err != nil {
		return err
	}
	if err := checkRemovalPaths(cfg, dir, session, tokens); err != nil {
		return err
	}
	if session != "" {
		free, err := lockSessions(cfg, a)
		if err != nil {
			return err
		}
		defer free()
	}
	if raw, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, original) {
		return errors.New("configuration changed or unreadable, review it and retry")
	}
	staging, err := c.clearAccount(ctx, cfg, a, target.IsBot())
	if err != nil {
		return err
	}
	if err := removeTree(cfg.FilesDir(), a.Tenant, a.User, app.ManagedFolder); err != nil {
		return err
	}
	for _, id := range staging {
		if err := removeTree(cfg.FilesDir(), ".staging", id); err != nil {
			return err
		}
	}
	if session != "" {
		for _, f := range []string{session, session + ".imported", session + gotd.OwnMark} {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	for _, name := range tokens {
		if _, err := configfile.RemoveTokenFile(file, name); err != nil {
			return err
		}
	}
	res, err := (&configfile.Change{Doc: doc, Now: c.now}).Commit()
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Removed %s. Previous configuration saved as %s. To reclaim disk space, run gramux compact%s.\n", a, res.Backup, diag.ConfigArg(file, c.getenv))
	return nil
}

func checkFolders(paths ...string) error {
	for _, path := range paths {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a folder", path)
		}
	}
	return nil
}

// An in-place authorization or bot token can be configured anywhere,
// even under a folder the command would otherwise delete.
func checkRemovalPaths(cfg *config.Config, dir, session string, tokens []string) error {
	folders := []string{cfg.FilesDir()}
	remove := []string{filepath.Join(dir, app.ManagedFolder), filepath.Join(cfg.FilesDir(), ".staging")}
	if session != "" {
		folders = append(folders, cfg.Sessions, filepath.Dir(session))
		// lockSessions resolves links before it creates the lock file.
		if info, err := os.Lstat(session); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symbolic link, remove it before proceeding", session)
		}
		remove = append(remove, session, session+".imported", session+gotd.OwnMark, session+".lock")
	}
	if len(tokens) != 0 {
		folders = append(folders, configfile.TokenDir(cfg.File()))
		for _, name := range tokens {
			path, err := configfile.TokenPath(cfg.File(), name)
			if err != nil {
				return err
			}
			remove = append(remove, path)
		}
	}
	if err := checkFolders(folders...); err != nil {
		return err
	}
	keep := []string{cfg.File(), cfg.Database}
	for _, hook := range cfg.Webhooks {
		keep = append(keep, hook.SecretFile)
	}
	for _, a := range cfg.AccountList {
		keep = append(keep, a.BotToken)
		if s := a.Session; s != nil {
			keep = append(keep, s.TData, s.StringFile, s.PasscodeFile)
		}
	}
	for _, p := range keep {
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		for _, q := range remove {
			if inside(p, q) || inside(q, p) {
				return fmt.Errorf("cannot remove %s safely, it overlaps %s", q, p)
			}
		}
	}
	return nil
}

func removable(cfg *config.Config, a engine.Account) error {
	names := func(bots config.TenantBots) bool {
		name := bots[a.Tenant]
		if name == "" {
			name = bots[""]
		}
		return name == a.User || name == a.String()
	}
	switch {
	case names(cfg.OwnerBots):
		return fmt.Errorf("change owner_bot before removing %s", a)
	case cfg.Approvals != nil && names(cfg.Approvals.Bot):
		return fmt.Errorf("change approvals.bot before removing %s", a)
	case len(cfg.AccountList) == 1:
		return errors.New("cannot remove the only account, add another under accounts first")
	}
	for _, alert := range cfg.Alerts {
		if who, _ := cfg.AlertAccount(alert); who == a {
			return fmt.Errorf("change alerts[%s].account before removing %s", alert.Name, a)
		}
	}
	for _, hook := range cfg.Webhooks {
		if who, _ := cfg.HookAccount(hook); who == a {
			return fmt.Errorf("change webhooks[%s].account before removing %s", hook.Name, a)
		}
	}
	return nil
}

// dropAccount edits only the document. The returned token files go before
// the configuration so the old document still identifies them on a retry.
func (c *cli) dropAccount(doc *configfile.Doc, cfg *config.Config, a config.Account) ([]string, error) {
	root := doc.Root()
	items, err := root.Objects("accounts")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(cfg.AccountList, func(b config.Account) bool { return b.Tenant == a.Tenant && b.ID == a.ID })
	if i < 0 || len(items) != len(cfg.AccountList) {
		return nil, errors.New("cannot identify the accounts array in the configuration")
	}
	if err := root.SetObjects("accounts", slices.Delete(items, i, i+1)); err != nil {
		return nil, err
	}
	var files []string
	revoked := map[string]bool{}
	for _, t := range cfg.Tokens {
		if t.Tenant != a.Tenant {
			continue
		}
		account := slices.Contains(t.Accounts, a.ID)
		bot := "@" + strings.ToLower(a.ID)
		listed := a.IsBot() && slices.Contains(t.Bots, bot)
		if !account && !listed {
			continue
		}
		t.Accounts = slices.DeleteFunc(t.Accounts, func(id string) bool { return id == a.ID })
		if listed {
			fmt.Fprintf(c.out, "Remove %s from the bots of access %s.\n", bot, t.Name)
			t.Bots = slices.DeleteFunc(t.Bots, func(id string) bool { return id == bot })
			if len(t.Bots) == 0 {
				t.Scopes = slices.DeleteFunc(t.Scopes, func(s string) bool { return s == policy.ScopeInteract })
			}
		}
		if len(t.Accounts) > 0 && len(t.Scopes) > 0 {
			fmt.Fprintf(c.out, "Update access %s, keeping accounts %s.\n", t.Name, strings.Join(t.Accounts, ", "))
			if err := doc.PutToken(t); err != nil {
				return nil, err
			}
			continue
		}
		if _, err := doc.RemoveToken(t.Tenant, t.Name); err != nil {
			return nil, err
		}
		revoked[t.Name], revoked[t.Tenant+"/"+t.Name] = true, true
		fmt.Fprintf(c.out, "Revoke access %s.\n", t.Name)
		path, err := configfile.TokenPath(doc.Path, t.Name)
		if err != nil {
			return nil, err
		}
		if err := checkFolders(configfile.TokenDir(doc.Path)); err != nil {
			return nil, err
		}
		if _, shared, err := doc.Token("", t.Name); shared || err != nil {
			if state, _, _ := configfile.CheckToken(doc.Path, t.Name, t.SHA256); state != configfile.TokenMatches {
				fmt.Fprintf(c.out, "Keep shared token path %s.\n", path)
				continue
			}
		}
		fmt.Fprintf(c.out, "Delete %s.\n", path)
		files = append(files, t.Name)
	}
	for _, pair := range [][2]string{{"approvals", "elicit"}, {"oauth", "accesses"}} {
		section, key := pair[0], pair[1]
		child, err := root.Child(section)
		if err != nil {
			return nil, err
		}
		var names []string
		if err := child.Get(key, &names); err != nil {
			return nil, err
		}
		left := slices.DeleteFunc(names, func(name string) bool { return revoked[name] })
		if len(left) == len(names) {
			continue
		}
		fmt.Fprintf(c.out, "Remove revoked accesses from %s.%s.\n", section, key)
		if section == "oauth" && len(left) == 0 {
			fmt.Fprintln(c.out, "Disable OAuth because no offered access remains.")
			root.Delete(section)
			continue
		}
		if err := child.Set(key, left); err != nil {
			return nil, err
		}
		if err := root.SetChild(section, child); err != nil {
			return nil, err
		}
	}
	return files, nil
}

var stagingID = regexp.MustCompile(`^[0-9a-f]{10}$`)

func (c *cli) clearAccount(ctx context.Context, cfg *config.Config, a engine.Account, bot bool) ([]string, error) {
	db, err := sqlite.OpenExisting(cfg.Database)
	if errors.Is(err, sqlite.ErrNoDatabase) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	cleared, err := identity.New(db).Forget(ctx, a, bot, c.now())
	if err != nil {
		return nil, err
	}
	if !cleared.Known {
		fmt.Fprintln(c.out, "The Telegram user is not on record. Its chat list could not be found and was not cleared.")
	}
	// Forget ends approvals but keeps their IDs, including on a retry.
	rows, err := db.QueryContext(ctx, `SELECT id FROM approval WHERE tenant=? AND (account=? OR card_account=?)`, a.Tenant, a.User, a.User)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if stagingID.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// removeTree accepts validated names only. Refuse links on the way down,
// and let RemoveAll unlink any links inside without following them.
func removeTree(base string, parts ...string) error {
	root, err := os.OpenRoot(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir := ""
	for _, part := range parts {
		dir = filepath.Join(dir, part)
		info, err := root.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a folder", filepath.Join(base, dir))
		}
	}
	return root.RemoveAll(dir)
}

// inside reports whether p is dir or lies in it.
func inside(p, dir string) bool {
	if runtime.GOOS == "windows" { // where capital and small letters are the same
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	return p == dir || strings.HasPrefix(p, dir+string(os.PathSeparator))
}
