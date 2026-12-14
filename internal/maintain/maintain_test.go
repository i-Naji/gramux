package maintain_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/maintain"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

const day = 24 * time.Hour

var (
	ctx   = context.Background()
	quiet = slog.New(slog.DiscardHandler)
	now   = time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
)

func exec(t *testing.T, db *sqlite.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func count(t *testing.T, db *sqlite.DB, from string) (n int) {
	t.Helper()
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+from).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// fill puts one old and one new row of each kind into a database.
func fill(t *testing.T, db *sqlite.DB) {
	for i, at := range []int64{now.Add(-200 * day).Unix(), now.Unix()} {
		id := strconv.Itoa(i) + "1234567890123456789012345678901"
		exec(t, db, `INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request, state, created_at, deadline_at, next_run_at, finished_at)
			VALUES (?1, 'T', 'a', 'c', ?1, 'h', '{}', 'done', ?2, ?2, ?2, ?2)`, id, at)
		exec(t, db, `INSERT INTO job_source (job_id, idx, ref, state) VALUES (?, 0, '@x', 'complete')`, id)
		exec(t, db, `INSERT INTO outbox (tenant, account, key, random_id, text, state) VALUES ('T', 'a', 'job/' || ? || '/1', ?, 'x', 'sent')`, id, i)
		exec(t, db, `INSERT INTO approval (id, tenant, account, caller, action, chat, payload_hash, nonce, state, created, expires) VALUES (?1, 'T', 'a', 'c', 'x', '', ?1, 'n', 'done', ?2, ?2)`, id, at)
		exec(t, db, `INSERT INTO oauth_request (id, client, redirect_uri, challenge, status, expires) VALUES (?, 'c', '', '', 'denied', ?)`, id, at)
		exec(t, db, `INSERT INTO bot_event (tenant, account, kind, at) VALUES ('T', 'a', 'joined', ?)`, at)
		exec(t, db, `INSERT INTO owner_question (tenant,account,owner,caller,credential,idem_key,msg_id,expires,buttons_only,options,state,edited) VALUES ('T','a','user:1','c','test',?,?,?,1,'[]','cancelled',1)`, id, i, at*1000)
		exec(t, db, `INSERT INTO bot_press (tenant, account, chat, msg_id, from_id, data, at) VALUES ('T', 'a', 'user:1', 1, 'user:1', 'x', ?)`, at)
		exec(t, db, `INSERT INTO bot_message (tenant, account, chat, msg_id, date) VALUES ('T', 'a', 'user:1', ?, ?)`, i, at)
		exec(t, db, `INSERT INTO bot_deleted VALUES ('T', 'a', '', ?, ?)`, i, at)
		exec(t, db, `INSERT INTO audit (at, tenant, account, caller, action, outcome) VALUES (?, 'T', 'a', 'c', 'x', 'done')`, at*1000)
		exec(t, db, `INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at) VALUES (?1, 'T', 'a', 'c', ?1, 'x', '', 'h', 1, 'done', ?2)`, id, at)
	}
}

var (
	tables = []string{"job", "job_source", "outbox", "approval", "oauth_request", "bot_event", "owner_question", "bot_press", "bot_message", "bot_deleted", "audit", "bot_action"}
	keep   = maintain.Retention{Jobs: 30 * day, Approvals: 90 * day, OAuthRequests: day, BotEvents: 90 * day, BotMessages: 90 * day, Audit: 90 * day, Actions: 30 * day, Files: 30 * day}
)

func TestWhatIsOldGoesAndZeroKeeps(t *testing.T) {
	db := testkit.DB(t)
	fill(t, db)
	for _, c := range []struct {
		keep maintain.Retention
		left int
	}{{maintain.Retention{}, 2}, {keep, 1}} {
		if err := maintain.Round(ctx, db, c.keep, now, quiet); err != nil {
			t.Fatal(err)
		}
		for _, table := range tables {
			if n := count(t, db, table); n != c.left {
				t.Errorf("%s has %d rows, want %d", table, n, c.left)
			}
		}
	}
}

// What was there at the upgrade is kept for as long again from then.
func TestAnUpgradeDeletesNothingAtFirst(t *testing.T) {
	db, dir := testkit.DB(t), t.TempDir()
	fill(t, db)
	exec(t, db, `INSERT INTO upkeep VALUES (?)`, now.Unix())
	path := saved(t, db, dir, "old.bin", now.Add(-200*day), 10)
	k := keep
	k.FilesDir, k.FilesBytes = dir, 1
	if err := maintain.Round(ctx, db, k, now, quiet); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "bot_action"); n != 2 || !there(path) {
		t.Errorf("on the day of the upgrade: %d actions, the file is there: %v", n, there(path))
	}
	if err := maintain.Round(ctx, db, k, now.Add(31*day), quiet); err != nil {
		t.Fatal(err)
	}
	if n, a := count(t, db, "bot_action"), count(t, db, "audit"); n != 0 || a != 2 || there(path) {
		t.Errorf("a month later: %d actions, %d audit entries, the file is there: %v", n, a, there(path))
	}
}

func there(path string) bool { _, err := os.Lstat(path); return err == nil }

// saved puts a file into the managed folder of T/a, with its row.
func saved(t *testing.T, db *sqlite.DB, dir, name string, at time.Time, bytes int) string {
	t.Helper()
	folder := filepath.Join(dir, "T", "a", maintain.Managed)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, name)
	if err := os.WriteFile(path, make([]byte, bytes), 0o600); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO file (tenant, account, name, chat, bytes, created) VALUES ('T', 'a', ?, 'user:1', ?, ?)`, name, bytes, at.Unix())
	return path
}

func TestOnlyOldFilesOfTheServiceAreDeleted(t *testing.T) {
	db, dir := testkit.DB(t), t.TempDir()
	k := keep
	k.FilesDir, k.FilesBytes = dir, 100
	old := saved(t, db, dir, "old.bin", now.Add(-40*day), 10)
	first, second := saved(t, db, dir, "first.bin", now.Add(-3*day), 60), saved(t, db, dir, "second.bin", now.Add(-2*day), 60)
	unknown := filepath.Join(filepath.Dir(old), "no-row.bin")
	mine := filepath.Join(dir, "T", "a", "owner", "mine.bin")
	outside := filepath.Join(t.TempDir(), "outside.bin")
	_ = os.MkdirAll(filepath.Dir(mine), 0o700)
	for _, path := range []string{unknown, mine, outside} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Rows that lead out of the folder, and an account whose folder is a link.
	for _, name := range []string{"../owner/mine.bin", outside} {
		exec(t, db, `INSERT INTO file (tenant, account, name, chat, bytes, created) VALUES ('T', 'a', ?, 'user:1', 1, 1)`, name)
	}
	_ = os.MkdirAll(filepath.Join(dir, "T", "b"), 0o700)
	if err := os.Symlink(filepath.Dir(mine), filepath.Join(dir, "T", "b", maintain.Managed)); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO file (tenant, account, name, chat, bytes, created) VALUES ('T', 'b', 'mine.bin', 'user:1', 1, 1)`)
	if err := maintain.Round(ctx, db, k, now, quiet); err == nil {
		t.Error("nobody is told of the rows that lead elsewhere")
	}
	for path, want := range map[string]bool{old: false, first: false, second: true, unknown: true, mine: true, outside: true} {
		if there(path) != want {
			t.Errorf("%s is there: %v, want %v", filepath.Base(path), !want, want)
		}
	}
	if n := count(t, db, "file WHERE name IN ('old.bin', 'first.bin')"); n != 0 {
		t.Errorf("%d rows of deleted files are left", n)
	}
}
