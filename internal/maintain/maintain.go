// Package maintain deletes what the service has kept for long enough: the rows
// of things that are over, and the files that it saved itself.
package maintain

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	saved "github.com/i-Naji/gramux/internal/files"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/recovery"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Retention is how long each kind is kept after it is over, or arrived. 0 keeps
// it for ever.
type Retention struct {
	Jobs, Approvals, OAuthRequests, BotEvents, BotMessages, Audit, Actions, Files time.Duration
	// FilesBytes is how much the saved files of one account may take together.
	// Beyond that the oldest go first. 0 is no limit.
	FilesBytes int64
	// FilesDir is the files folder.
	FilesDir string
}

const (
	every   = time.Hour
	batch   = 500              // rows in one transaction
	atMost  = 10 * time.Second // of one round, so that others get to write
	aDay    = 24 * time.Hour
	ownSent = 1000 // numbers kept of messages sent to a person's Saved Messages
)

// String says what is deleted and when, for the log.
func (r Retention) String() string {
	var out []string
	for _, k := range []struct {
		name string
		keep time.Duration
	}{{"research jobs", r.Jobs}, {"approvals", r.Approvals}, {"oauth requests", r.OAuthRequests}, {"bot events", r.BotEvents},
		{"bot messages", r.BotMessages}, {"audit log", r.Audit}, {"idempotency keys", r.Actions}, {"saved files", r.Files}} {
		if k.keep > 0 {
			out = append(out, fmt.Sprintf("%s after %d days", k.name, int(k.keep/aDay)))
		} else {
			out = append(out, k.name+" never")
		}
	}
	if r.FilesBytes > 0 {
		out = append(out, fmt.Sprintf("saved files over %d MB an account, the oldest first", r.FilesBytes>>20))
	}
	return strings.Join(out, ", ")
}

// Run does a round now and every hour until ctx ends.
func Run(ctx context.Context, db *sqlite.DB, keep Retention, log *slog.Logger) {
	for ctx.Err() == nil {
		if err := recovery.Do(log, "upkeep", func() error { return Round(ctx, db, keep, time.Now(), log) }); err != nil && ctx.Err() == nil {
			log.Error("upkeep", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// Round deletes what is over its time at now. What was there when this kind of
// deletion came with an upgrade is kept for as long again from then.
func Round(ctx context.Context, db *sqlite.DB, keep Retention, now time.Time, log *slog.Logger) error {
	var upgraded int64
	if err := db.QueryRowContext(ctx, `SELECT ifnull(max(at), 0) FROM upkeep`).Scan(&upgraded); err != nil {
		return err
	}
	until := time.Now().Add(atMost)
	// cut is the time before which a kind goes, and false if nothing can yet.
	cut := func(keep time.Duration) (int64, bool) {
		at := now.Add(-keep).Unix()
		return at, keep > 0 && at > upgraded
	}
	errs := []error{journal.NewStore(db, func() time.Time { return now }).Settle(ctx)}
	if at, ok := cut(keep.Files); (ok || keep.FilesBytes > 0) && keep.FilesDir != "" {
		if !ok {
			at = 0
		}
		errs = append(errs, files(ctx, db, keep, at, upgraded, until, log))
	}
	for _, d := range []struct {
		keep time.Duration
		what string // the rows, by the time ?1
		with []string
	}{
		{keep.Jobs, `job WHERE id IN (SELECT id FROM job WHERE finished_at > 0 AND finished_at < ?1 AND state IN ('done', 'cancelled', 'failed') LIMIT ?2)`, []string{
			`DELETE FROM job_source WHERE job_id NOT IN (SELECT id FROM job)`,
			`DELETE FROM job_record WHERE job_id NOT IN (SELECT id FROM job)`,
			`DELETE FROM outbox WHERE key LIKE 'job/%' AND substr(key, 5, 32) NOT IN (SELECT id FROM job)`}},
		{keep.Approvals, `approval WHERE id IN (SELECT id FROM approval WHERE state NOT IN ('pending', 'approved', 'carrying_out') AND max(created, expires, decided) < ?1 LIMIT ?2)`, nil},
		{keep.OAuthRequests, `oauth_request WHERE id IN (SELECT id FROM oauth_request WHERE expires < ?1 LIMIT ?2)`, []string{
			`DELETE FROM oauth_choice WHERE request NOT IN (SELECT id FROM oauth_request)`}},
		{keep.BotEvents, `bot_event WHERE id IN (SELECT id FROM bot_event WHERE at < ?1 LIMIT ?2)`, nil},
		{keep.BotEvents, `owner_question WHERE rowid IN (SELECT rowid FROM owner_question WHERE expires < ?1 * 1000 LIMIT ?2)`, nil},
		{keep.BotEvents, `bot_press WHERE id IN (SELECT id FROM bot_press WHERE at < ?1 LIMIT ?2)`, nil},
		{keep.BotMessages, `bot_message WHERE rowid IN (SELECT rowid FROM bot_message WHERE date < ?1 LIMIT ?2)`, nil},
		{keep.BotMessages, `bot_deleted WHERE (tenant, account, chat, msg_id) IN (SELECT tenant, account, chat, msg_id FROM bot_deleted WHERE at < ?1 LIMIT ?2)`, nil},
		{keep.Audit, `audit WHERE id IN (SELECT id FROM audit WHERE at < ?1 * 1000 LIMIT ?2)`, nil},
		// What may have happened without an answer, or is sent in part, stays:
		// its key must never be new again.
		{keep.Actions, `bot_action WHERE id IN (SELECT id FROM bot_action WHERE max(created_at, finished_at) < ?1
			AND (state IN ('done', 'refused') OR attempted_at = 0) LIMIT ?2)`, []string{
			`DELETE FROM action_part WHERE action_id NOT IN (SELECT id FROM bot_action)`}},
		{aDay, `saved_sent WHERE ?1 > 0 AND (user_id, msg_id) IN (SELECT user_id, msg_id FROM saved_sent s WHERE msg_id <
			(SELECT msg_id FROM saved_sent n WHERE n.user_id = s.user_id ORDER BY msg_id DESC LIMIT 1 OFFSET ` + fmt.Sprint(ownSent-1) + `) LIMIT ?2)`, nil},
	} {
		if at, ok := cut(d.keep); ok {
			errs = append(errs, rows(ctx, db, d.what, d.with, at, until))
		}
	}
	// What the planner knows, and the log, after many rows have gone.
	_, _ = db.ExecContext(ctx, `PRAGMA optimize`)
	_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	return errors.Join(errs...)
}

// rows deletes in batches until none are left or the time is over; what depends
// on them goes in the same transaction.
func rows(ctx context.Context, db *sqlite.DB, what string, with []string, at int64, until time.Time) error {
	for time.Now().Before(until) {
		n, err := one(ctx, db, what, with, at)
		if err != nil {
			return fmt.Errorf("delete old rows: %w", err)
		}
		if n < batch {
			return nil
		}
	}
	return nil // the next round goes on
}

func one(ctx context.Context, db *sqlite.DB, what string, with []string, at int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM `+what, at, batch)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return 0, err
	}
	for _, q := range with {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// Managed is the part of an account's files folder that the service writes to.
const Managed = "managed"

type file struct {
	tenant, account, name string
	bytes, created        int64
}

// files deletes saved files that are older than at, or over an account's limit,
// each before its row. The limit does not touch files from before the upgrade,
// until they are old.
func files(ctx context.Context, db *sqlite.DB, keep Retention, at, upgraded int64, until time.Time, log *slog.Logger) error {
	found, err := db.QueryContext(ctx, `SELECT tenant, account, name, bytes, created FROM file ORDER BY tenant, account, created DESC, name`)
	if err != nil {
		return err
	}
	defer found.Close()
	var gone []file
	var sum int64
	var last file
	for found.Next() {
		var f file
		if err := found.Scan(&f.tenant, &f.account, &f.name, &f.bytes, &f.created); err != nil {
			return err
		}
		if f.tenant != last.tenant || f.account != last.account {
			sum = 0
		}
		sum, last = sum+f.bytes, f
		if f.created < at || keep.FilesBytes > 0 && sum > keep.FilesBytes && f.created > upgraded {
			gone = append(gone, f)
		}
	}
	if err := errors.Join(found.Err(), found.Close()); err != nil || len(gone) == 0 {
		return err
	}
	root, err := os.OpenRoot(keep.FilesDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var errs []error
	for _, f := range gone {
		if ctx.Err() != nil || time.Now().After(until) {
			break
		}
		if err := expire(ctx, db, root, f, log); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func expire(ctx context.Context, db *sqlite.DB, root *os.Root, f file, log *slog.Logger) error {
	defer saved.Lock()()
	var still bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM file WHERE tenant = ? AND account = ? AND name = ? AND created = ?)`,
		f.tenant, f.account, f.name, f.created).Scan(&still); err != nil || !still {
		return err
	}
	if err := remove(root, f); err != nil {
		return fmt.Errorf("delete a saved file: %w", err)
	}
	log.Info("saved file deleted", "account", f.tenant+"/"+f.account, "file", f.name)
	_, err := db.ExecContext(ctx, `DELETE FROM file WHERE tenant = ? AND account = ? AND name = ? AND created = ?`, f.tenant, f.account, f.name, f.created)
	return err
}

// remove deletes a file that lies itself in its account's managed folder. It
// follows no link on the way there.
func remove(root *os.Root, f file) error {
	for _, part := range []string{f.tenant, f.account, f.name} {
		if part == "" || part == "." || part == ".." || part != filepath.Base(part) || strings.ContainsAny(part, `/\`) {
			return fmt.Errorf("%q is no file of the service", f.name)
		}
	}
	dir := ""
	for _, part := range []string{f.tenant, f.account, Managed} {
		dir = path.Join(dir, part)
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a folder", dir)
		}
	}
	name := path.Join(dir, f.name)
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", name)
	}
	return root.Remove(name)
}
