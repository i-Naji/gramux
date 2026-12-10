// Package sqlite opens the single service database with its settings
// and applies the schema.
package sqlite

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"

	_ "modernc.org/sqlite" // pure-Go driver, no cgo
)

const schema = `
CREATE TABLE IF NOT EXISTS update_state (
	user_id INTEGER PRIMARY KEY,
	pts INTEGER NOT NULL, qts INTEGER NOT NULL, date INTEGER NOT NULL, seq INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS channel_state (
	user_id INTEGER NOT NULL, channel_id INTEGER NOT NULL, pts INTEGER NOT NULL,
	PRIMARY KEY (user_id, channel_id)
);
CREATE TABLE IF NOT EXISTS access_hash (
	user_id INTEGER NOT NULL, kind TEXT NOT NULL, id INTEGER NOT NULL, hash INTEGER NOT NULL,
	PRIMARY KEY (user_id, kind, id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS bot_action_caller_key ON bot_action (tenant, account, caller, idem_key) WHERE idem_key <> '';
CREATE INDEX IF NOT EXISTS action_age ON bot_action (created_at);
CREATE TABLE IF NOT EXISTS bot_peer (
	user_id INTEGER NOT NULL, username TEXT NOT NULL, bot_id INTEGER NOT NULL, access_hash INTEGER NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (user_id, username)
);
CREATE TABLE IF NOT EXISTS chat (
	user_id INTEGER NOT NULL, ns TEXT NOT NULL, peer_id INTEGER NOT NULL, kind TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '',
	top_id INTEGER NOT NULL DEFAULT 0, top_date INTEGER NOT NULL DEFAULT 0,
	unread INTEGER NOT NULL DEFAULT 0, mentions INTEGER NOT NULL DEFAULT 0,
	read_in INTEGER NOT NULL DEFAULT 0, read_out INTEGER NOT NULL DEFAULT 0,
	pinned INTEGER NOT NULL DEFAULT 0, folder INTEGER NOT NULL DEFAULT 0,
	marked INTEGER NOT NULL DEFAULT 0, muted_until INTEGER NOT NULL DEFAULT 0,
	repair INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, ns, peer_id)
);
CREATE TABLE IF NOT EXISTS chat_load_state (
	user_id INTEGER PRIMARY KEY, folder INTEGER NOT NULL, date INTEGER NOT NULL, msg_id INTEGER NOT NULL,
	kind TEXT NOT NULL, peer_id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS chat_load (
	user_id INTEGER NOT NULL, ns TEXT NOT NULL, peer_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, ns, peer_id)
);
CREATE TABLE IF NOT EXISTS chat_message (
	user_id INTEGER NOT NULL, msg_id INTEGER NOT NULL, ns TEXT NOT NULL, peer_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, msg_id)
);
CREATE TABLE IF NOT EXISTS chat_sync (
	user_id INTEGER PRIMARY KEY, loaded_at INTEGER NOT NULL DEFAULT 0, stale INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS run_state (
	user_id INTEGER PRIMARY KEY, running INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS chat_order ON chat(user_id,pinned DESC,top_date DESC,peer_id);
CREATE INDEX IF NOT EXISTS chat_repair ON chat(user_id,ns,peer_id) WHERE repair=1;
CREATE TABLE IF NOT EXISTS chat_counts(
 user_id INTEGER NOT NULL,kind TEXT NOT NULL,total INTEGER NOT NULL,
 unread INTEGER NOT NULL, archived INTEGER NOT NULL,PRIMARY KEY(user_id,kind)
) WITHOUT ROWID;
CREATE TRIGGER IF NOT EXISTS chat_added AFTER INSERT ON chat BEGIN
 INSERT INTO chat_counts VALUES(NEW.user_id,NEW.kind,1,NEW.unread>0 OR NEW.marked,NEW.folder=1)
 ON CONFLICT(user_id,kind) DO UPDATE SET total=total+1,unread=unread+excluded.unread,archived=archived+excluded.archived;
END;
CREATE TRIGGER IF NOT EXISTS chat_removed AFTER DELETE ON chat BEGIN
 UPDATE chat_counts SET total=total-1,unread=unread-(OLD.unread>0 OR OLD.marked),
 archived=archived-(OLD.folder=1) WHERE user_id=OLD.user_id AND kind=OLD.kind;
END;
CREATE TRIGGER IF NOT EXISTS chat_changed AFTER UPDATE OF kind,unread,marked,folder ON chat
 WHEN OLD.kind<>NEW.kind OR (OLD.unread>0 OR OLD.marked)<>(NEW.unread>0 OR NEW.marked)
 OR OLD.folder<>NEW.folder BEGIN
 UPDATE chat_counts SET total=total-1,unread=unread-(OLD.unread>0 OR OLD.marked),
 archived=archived-(OLD.folder=1) WHERE user_id=OLD.user_id AND kind=OLD.kind;
 INSERT INTO chat_counts VALUES(NEW.user_id,NEW.kind,1,NEW.unread>0 OR NEW.marked,NEW.folder=1)
 ON CONFLICT(user_id,kind) DO UPDATE SET total=total+1,unread=unread+excluded.unread,archived=archived+excluded.archived;
END;
`

// Open opens the database at path, in WAL mode with full synchronous
// commits and a 5 s busy timeout, and creates what is missing in it.
func Open(path string) (*DB, error) {
	// The file holds post text and access hashes. It is created private;
	// SQLite gives its journal files the mode of the database file.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	writer, err := pool(path, 1, "journal_mode(WAL)", "synchronous(FULL)", "busy_timeout(5000)", "cache_size(-8192)", "foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	if _, err := writer.Exec(schema); err != nil {
		writer.Close()
		return nil, fmt.Errorf("create the tables: %w", err)
	}
	reader, err := pool(path, readers, "query_only(ON)", "busy_timeout(5000)", "cache_size(-2048)")
	if err != nil {
		writer.Close()
		return nil, err
	}
	return &DB{DB: writer, reader: reader}, nil
}

// pool is up to n connections to the file, each with the pragmas.
func pool(path string, n int, pragmas ...string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?"+url.Values{"_pragma": pragmas}.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(n)
	db.SetMaxIdleConns(n)
	return db, nil
}
