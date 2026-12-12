package sqlite_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

// What was open in an older journal may have been sent, so it never is again.
// What an approval's state used to leave open is said by the state.
func TestTheUpgradeOfTheJournalLeavesNothingToRepeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 2, Features: sqlitetest.EveryFeatures()[len(sqlitetest.EveryFeatures())-1]}.Write(t, path)
	if _, err := sqlite.MigrateWith(ctx, path, sqlite.Migrations[:7]); err != nil {
		t.Fatal(err)
	}
	old := sqlitetest.OpenFile(t, path)
	for _, q := range []string{
		`DELETE FROM bot_action`, `DELETE FROM approval`, `DELETE FROM cap_use`,
		`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, result, created_at) VALUES
			('open', 't', 'a', 'c', 'k1', 'message', 'user:1', 'h', 1, 'reserved', '', 500), ('pressed', 't', 'a', 'c', 'k2', 'press', '@b', 'h', 2, 'reserved', 'attempted', 600),
			('done', 't', 'a', 'c', 'k3', 'message', 'user:1', 'h', 3, 'done', '{"message_id":1}', 700), ('refused', 't', 'a', 'c', 'k4', 'message', 'user:1', 'h', 4, 'refused', '', 800)`,
		`INSERT INTO approval (id, tenant, account, caller, action, chat, payload, payload_hash, nonce, state, result, reason, created, expires) VALUES
			('waits', 't', 'a', 'c', 'send', 'user:1', 'p', 'h1', 'n', 'pending', '', '', 1, 2), ('sent', 't', 'a', 'c', 'send', 'user:1', '', 'h2', 'n', 'approved', '{}', '', 1, 2),
			('lost', 't', 'a', 'c', 'send', 'user:1', '', 'h3', 'n', 'approved', '{}', 'uncertain', 1, 2), ('cut', 't', 'a', 'c', 'send', 'user:1', 'p', 'h4', 'n', 'approved', '', '', 1, 2),
			('part', 't', 'a', 'c', 'send', 'user:1', '', 'h5', 'n', 'failed', '{}', 'partly_sent', 1, 2), ('not', 't', 'a', 'c', 'send', 'user:1', '', 'h6', 'n', 'failed', '', 'flood_wait', 1, 2)`,
		`INSERT INTO cap_use (at, tenant, account, caller, class, target, fresh, n) VALUES (10, 't', 'a', 'c', 'message', 'user:1', 1, 1), (20, 't', 'a', 'd', 'message', 'user:1', 0, 1),
			(30, 't', 'a', 'c', 'message', 'chat:2', 0, 1), (40, 't', 'a', 'c', 'delete', 'user:3', 0, 1)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = old.Close()
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, path)
	read := func(query string) string {
		t.Helper()
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out = append(out, line)
		}
		return strings.Join(out, " ")
	}
	for query, want := range map[string]string{
		`SELECT id || ':' || state || ':' || attempted_at || ':' || request_hash FROM bot_action ORDER BY created_at`: "open:uncertain:500:v1:h pressed:uncertain:600:v1:h done:done:0:v1:h refused:refused:0:v1:h",
		`SELECT id || ':' || state || ':' || payload FROM approval ORDER BY payload_hash`:                             "waits:pending:p sent:done: lost:uncertain: cut:uncertain: part:partly_sent: not:failed:",
		`SELECT target || ':' || at || ':' || settled FROM cap_recipient`:                                             "user:1:20:1",
	} {
		if got := read(query); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

// A request to join that was on record as out may have had no answer.
func TestAWaitingJoinIsUncertainAfterTheUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 2, Features: sqlitetest.EveryFeatures()[len(sqlitetest.EveryFeatures())-1]}.Write(t, path)
	if _, err := sqlite.MigrateWith(ctx, path, sqlite.Migrations[:8]); err != nil {
		t.Fatal(err)
	}
	old := sqlitetest.OpenFile(t, path)
	if _, err := old.Exec(`DELETE FROM peer; INSERT INTO peer (user_id, name, ref, channel_id, public, pending) VALUES (1, '@a', '@a', 5, 1, 1), (1, '+b', '+b', 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := testkit.DBAt(t, path).QueryRow(`SELECT group_concat(name || ':' || channel_id || ':' || join_state, ' ') FROM (SELECT * FROM peer ORDER BY name DESC)`).Scan(&got); err != nil || got != "@a:5:uncertain +b:0:" {
		t.Errorf("%q %v", got, err)
	}
}
