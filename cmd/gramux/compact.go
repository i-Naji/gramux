package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

func (c *cli) compactCmd(ctx context.Context, args []string) error {
	fs := c.flags("compact", c.out)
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
	free, err := lockSessions(cfg, ownSessions(cfg)...)
	if err != nil {
		return err
	}
	defer free()
	db, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	before, err := os.Stat(cfg.Database)
	if err != nil {
		return err
	}
	if available, ok := freeBytes(cfg.Database); ok && available < 2*before.Size() {
		return fmt.Errorf("compact needs %d bytes free beside %s, have %d", 2*before.Size(), cfg.Database, available)
	}
	if _, err := db.DB.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("compact %s: %w", cfg.Database, err)
	}
	var busy, pages, written int
	if err := db.DB.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &written); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("database busy during checkpoint, close other readers and retry compact")
	}
	after, err := os.Stat(cfg.Database)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%s: %d bytes before, %d bytes after.\n", cfg.Database, before.Size(), after.Size())
	return nil
}
