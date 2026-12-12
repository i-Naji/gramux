package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

func (c *cli) auditCmd(ctx context.Context, args []string) error {
	fs := c.flags("audit", c.out)
	path := fs.String("config", "", "configuration file")
	caller := fs.String("access", "", "only this access (caller)")
	account := fs.String("account", "", "only this account")
	since := fs.String("since", "7d", "from: a date, RFC 3339, or a span back such as 48h or 30d")
	denied := fs.Bool("denied", false, "only refused calls")
	limit := fs.Int("limit", 100, "at most this many entries, newest first (up to 1000)")
	asJSON := fs.Bool("json", false, "one JSON object per line")
	if done, err := parse(fs, args); done {
		return err
	}
	cfg, _, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	from, err := app.ParseWhen("since", *since, c.now())
	if err != nil {
		return err
	}
	if _, err := os.Stat(cfg.Database); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no database at %s yet: the audit log starts when gramux serve first runs", cfg.Database)
	}
	db, err := sqlite.OpenFor(cfg.Database, databaseFeatures(cfg, cfg.Light()))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	list, err := audit.New(db, c.now, time.Duration(cfg.AuditDays)*24*time.Hour).List(ctx, audit.Query{
		Caller: *caller, Account: *account, Since: from, DeniedOnly: *denied, Limit: *limit})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(c.out)
		for _, e := range list {
			if err := enc.Encode(e); err != nil {
				return err
			}
		}
		return nil
	}
	if len(list) == 0 {
		fmt.Fprintln(c.out, "No entries.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME (UTC)\tACCESS\tACCOUNT\tACTION\tTARGET\tOUTCOME\tMESSAGES\tPAYLOAD")
	for _, e := range list {
		hash := e.PayloadHash
		if len(hash) > 12 {
			hash = hash[:12]
		}
		fmt.Fprintf(tw, "%s\t%s\t%s/%s\t%s\t%s\t%s\t%s\t%s\n", e.At.Format("2006-01-02 15:04:05"), e.Caller, e.Tenant, e.Account,
			e.Action, e.Target, e.Outcome, e.MessageIDs, hash)
	}
	return tw.Flush()
}
