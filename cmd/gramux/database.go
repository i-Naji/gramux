package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/filelock"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// openDatabase opens the database for a command that may run beside the
// service. It neither creates nor upgrades one.
func openDatabase(cfg *config.Config) (*sqlite.DB, error) {
	db, err := sqlite.OpenExisting(cfg.Database)
	return db, explainMissing(cfg, err)
}

func explainMissing(cfg *config.Config, err error) error {
	if errors.Is(err, sqlite.ErrNoDatabase) {
		return fmt.Errorf("no database at %s yet: it starts when gramux serve first runs", cfg.Database)
	}
	return err
}

// lockDatabase takes the database for this process, making its folder if
// needed. Where a command also needs sessions, their locks come after it.
func lockDatabase(cfg *config.Config) (release func(), err error) {
	if err := os.MkdirAll(filepath.Dir(cfg.Database), 0o700); err != nil {
		return nil, err
	}
	return sqlite.Lock(cfg.Database)
}

// sessionFile is where an account's own authorization lives.
func sessionFile(cfg *config.Config, a engine.Account) string {
	return filepath.Join(cfg.Sessions, a.Tenant, a.User+".session")
}

// lockSessions takes the locks of the accounts' session files for this
// process, all or none, in the order of the files' names. Whoever signs in
// with a session or replaces it holds its lock.
func lockSessions(cfg *config.Config, accounts ...engine.Account) (release func(), err error) {
	var held []func()
	free := func() {
		for _, r := range slices.Backward(held) {
			r()
		}
	}
	defer func() {
		if err != nil {
			free()
		}
	}()
	of := map[string]engine.Account{}
	var files []string
	for _, a := range accounts {
		file := sessionFile(cfg, a)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return nil, err
		}
		if file, err = filelock.Real(file); err != nil {
			return nil, err
		}
		if other, ok := of[file]; ok {
			return nil, fmt.Errorf("accounts %s and %s have one session file, %s", other, a, file)
		}
		of[file] = a
		files = append(files, file)
	}
	slices.Sort(files)
	for _, file := range files {
		r, err := filelock.Beside(file)
		if err != nil {
			return nil, fmt.Errorf("session file of %s: %w", of[file], err)
		}
		held = append(held, r)
	}
	return free, nil
}

// ownSessions are the accounts that keep an authorization in a session file
// of their own. The others use one of another app in place, which is never
// written.
func ownSessions(cfg *config.Config) []engine.Account {
	if cfg.Engine != config.EngineGotd {
		return nil
	}
	elsewhere := cfg.SessionSources()
	var out []engine.Account
	for a := range cfg.Accounts() {
		if _, ok := elsewhere[a]; !ok {
			out = append(out, a)
		}
	}
	return out
}

// claim takes the database and the sessions for the service and brings the
// database up to date.
func claim(ctx context.Context, cfg *config.Config, log *slog.Logger) (release func(), err error) {
	freeDatabase, err := lockDatabase(cfg)
	if err != nil {
		return nil, err
	}
	freeSessions, err := lockSessions(cfg, ownSessions(cfg)...)
	if err != nil {
		freeDatabase()
		return nil, err
	}
	release = func() { freeSessions(); freeDatabase() }
	backup, err := sqlite.Migrate(ctx, cfg.Database)
	if err != nil && !errors.Is(err, sqlite.ErrNoDatabase) { // a missing one is made when it is opened
		release()
		return nil, err
	}
	if backup != "" {
		log.Info("database upgraded", "database", cfg.Database, "backup", backup)
	}
	return release, nil
}

// migrateCmd upgrades the database without starting the service.
func (c *cli) migrateCmd(ctx context.Context, args []string) error {
	fs := c.flags("migrate", c.out)
	path := fs.String("config", "", "configuration file")
	if done, err := parse(fs, args); done {
		return err
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(cfg.Database); errors.Is(err, os.ErrNotExist) {
		return explainMissing(cfg, sqlite.ErrNoDatabase)
	}
	release, err := lockDatabase(cfg)
	if err != nil {
		return err
	}
	defer release()
	if err := c.notServing(ctx, cfg, file); err != nil {
		return err
	}
	backup, err := sqlite.Migrate(ctx, cfg.Database)
	if err != nil {
		return explainMissing(cfg, err)
	}
	if backup == "" {
		fmt.Fprintf(c.out, "%s is up to date.\n", cfg.Database)
		return nil
	}
	fmt.Fprintf(c.out, "Upgraded %s. The database as it was is in %s\n", cfg.Database, backup)
	return nil
}

// backupCmd copies the database, also while the service runs.
func (c *cli) backupCmd(ctx context.Context, args []string) error {
	fs := c.flags("backup", c.out)
	path := fs.String("config", "", "configuration file")
	file, done, err := parseWithName(fs, args, "the FILE to write")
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
	if err := db.Backup(ctx, file); err != nil {
		return fmt.Errorf("no backup was made: %w", err)
	}
	fmt.Fprintf(c.out, "Copied %s to %s. Sessions, the configuration and tokens are not in it.\n", cfg.Database, file)
	if left := sqlite.Unfinished(file); len(left) > 0 {
		fmt.Fprintln(c.out, "Beside it are copies that a backup did not finish. They are no backups: delete them, unless another backup runs just now.")
		for _, f := range left {
			fmt.Fprintf(c.out, "  %s\n", f)
		}
	}
	return nil
}
