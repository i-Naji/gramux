package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/store/sqlite"

	_ "modernc.org/sqlite"
)

// The journal as the first live database had it: the caller was folded into
// the key behind a zero byte, and neither the request nor the end time was
// kept.
const oldJournal = `
CREATE TABLE bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX bot_action_key ON bot_action (tenant, account, idem_key);`

func TestAnOlderDatabaseIsBroughtUpToDate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(oldJournal); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][]any{
		{"a1", "owner", "key:owner\x00rootvpn-start-1", "done"},
		{"a2", "owner", "auto:a2", "done"},
		{"a3", "owner", "auto:a3", "reserved"},
		{"a4", "agent/x", "key:agent/x\x00rootvpn-start-1", "refused"},
	} {
		if _, err := old.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at)
			VALUES (?, 'home', 'main', ?, ?, 'send', '@shop_bot', 'h', 1, ?, 100)`, r[0], r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	keys := func(db *sql.DB) map[string]string {
		t.Helper()
		rows, err := db.Query(`SELECT id, idem_key, length(idem_key) = length(CAST(idem_key AS BLOB)), finished_at FROM bot_action`)
		if err != nil {
			t.Fatalf("the journal after opening: %v", err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, key string
			var whole bool
			var finished int64
			if err := rows.Scan(&id, &key, &whole, &finished); err != nil {
				t.Fatal(err)
			}
			if !whole || finished != 0 {
				t.Errorf("%s: key %q whole=%v finished %d", id, key, whole, finished)
			}
			out[id] = key
		}
		return out
	}
	// Opening twice changes nothing the second time, also not keys that a
	// caller chose to look like the old form.
	for round := range 2 {
		db, err := sqlite.Open(path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		got := keys(db.DB)
		want := map[string]string{"a1": "rootvpn-start-1", "a2": "", "a3": "", "a4": "rootvpn-start-1"}
		for id, key := range want {
			if got[id] != key {
				t.Errorf("%s has key %q, want %q", id, got[id], key)
			}
		}
		// A key is still one action per caller.
		_, err = db.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at)
			VALUES ('dup', 'home', 'main', 'owner', 'rootvpn-start-1', 'send', '@shop_bot', 'h', 1, 'reserved', 100)`)
		if err == nil {
			t.Error("a second action took a key its caller already used")
		}
		if round == 0 {
			for id, key := range map[string]string{"n1": "key:owner-chose-this", "n2": "auto:likewise"} {
				if _, err := db.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at)
					VALUES (?, 'home', 'main', 'owner', ?, 'send', '@shop_bot', 'h', 1, 'done', 100)`, id, key); err != nil {
					t.Fatal(err)
				}
			}
		} else if got["n1"] != "key:owner-chose-this" || got["n2"] != "auto:likewise" {
			t.Errorf("keys written by this build were rewritten on the next start: %q %q", got["n1"], got["n2"])
		}
		db.Close()
	}
}

func TestLightUpgradeToNormal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "light.db")
	db, err := sqlite.OpenFor(path, sqlite.Features{})
	if err != nil {
		t.Fatal(err)
	}
	var tables int
	// access_hash, bot_action, the audit log and the bot tables (owner,
	// messages, chats, button presses), approvals, cap use, status messages, catch-up marks, OAuth and bot events.
	if err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table'").Scan(&tables); err != nil || tables != 15 {
		t.Fatal(tables, err)
	}
	if _, err = db.Exec("INSERT INTO access_hash VALUES(1,'user',2,3)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = sqlite.OpenFor(path, sqlite.Features{Normal: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("INSERT INTO chat(user_id,ns,peer_id,kind,unread) VALUES(1,'user',2,'user',5)"); err != nil {
		t.Fatal(err)
	}
	var unread int
	if err = db.QueryRow("SELECT unread FROM chat_counts JOIN access_hash USING(user_id,kind) WHERE hash=3").Scan(&unread); err != nil || unread != 1 {
		t.Fatal(unread, err)
	}
}

func TestV1ReceiptMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(oldJournal + `
 ALTER TABLE bot_action ADD COLUMN request TEXT DEFAULT '';
 ALTER TABLE bot_action ADD COLUMN finished_at INTEGER DEFAULT 0;
 INSERT INTO bot_action VALUES('id','home','main','owner','key:keep','send','target','hash',9,'done','{"message_id":12,"answer":{"text":"private"},"messages":[{}]}',0,'secret',1);
 PRAGMA user_version=1;`)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var receipt string
	if err = db.QueryRow("SELECT result FROM bot_action WHERE idem_key='key:keep' AND random_id=9").Scan(&receipt); err != nil || receipt != `{"message_id":12}` {
		t.Fatal(receipt, err)
	}
	if _, err = db.Exec("SELECT request FROM bot_action"); err == nil {
		t.Error("request column retained")
	}
}
