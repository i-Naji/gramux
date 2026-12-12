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

const updatesSchema = `
CREATE TABLE IF NOT EXISTS update_state (
	user_id INTEGER PRIMARY KEY,
	pts INTEGER NOT NULL, qts INTEGER NOT NULL, date INTEGER NOT NULL, seq INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS channel_state (
	user_id INTEGER NOT NULL, channel_id INTEGER NOT NULL, pts INTEGER NOT NULL,
	PRIMARY KEY (user_id, channel_id)
);
`
const hashSchema = `
CREATE TABLE IF NOT EXISTS access_hash (
	user_id INTEGER NOT NULL, kind TEXT NOT NULL, id INTEGER NOT NULL, hash INTEGER NOT NULL,
	PRIMARY KEY (user_id, kind, id)
);
`
const sourcesSchema = `
CREATE TABLE IF NOT EXISTS peer (
	user_id INTEGER NOT NULL, name TEXT NOT NULL, ref TEXT NOT NULL,
	channel_id INTEGER NOT NULL DEFAULT 0, public INTEGER NOT NULL DEFAULT 0, pending INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, name)
);
CREATE UNIQUE INDEX IF NOT EXISTS peer_channel ON peer (user_id, channel_id) WHERE channel_id <> 0;
`
const actionSchema = `
CREATE TABLE IF NOT EXISTS bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
	request TEXT NOT NULL DEFAULT '', finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS bot_action_caller_key ON bot_action (tenant, account, caller, idem_key) WHERE idem_key <> '';
`

// auditSchema keeps the audit log. It is created whatever the features, and
// without a new schema version, so that older builds open the database and
// leave the table alone.
const auditSchema = `
CREATE TABLE IF NOT EXISTS audit (
	id INTEGER PRIMARY KEY, at INTEGER NOT NULL,
	tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL, action TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '', outcome TEXT NOT NULL, action_id TEXT NOT NULL DEFAULT '',
	payload_hash TEXT NOT NULL DEFAULT '', message_ids TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_caller ON audit (tenant, caller, at);
CREATE INDEX IF NOT EXISTS audit_at ON audit (at);
CREATE TABLE IF NOT EXISTS cap_use (
	id INTEGER PRIMARY KEY, at INTEGER NOT NULL,
	tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL, class TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '', fresh INTEGER NOT NULL DEFAULT 0, n INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS oauth_client (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, redirect_uris TEXT NOT NULL, created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS oauth_request (
	id TEXT PRIMARY KEY, nonce TEXT NOT NULL, client TEXT NOT NULL, redirect_uri TEXT NOT NULL,
	challenge TEXT NOT NULL, state TEXT NOT NULL DEFAULT '', access TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL, code TEXT NOT NULL DEFAULT '', expires INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_request_code ON oauth_request (code);
CREATE TABLE IF NOT EXISTS oauth_token (
	hash TEXT PRIMARY KEY, kind TEXT NOT NULL, client TEXT NOT NULL, access TEXT NOT NULL,
	expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS catch_up_mark (
	tenant TEXT NOT NULL, caller TEXT NOT NULL, account TEXT NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (tenant, caller, account)
);
CREATE TABLE IF NOT EXISTS owner_status (
	tenant TEXT NOT NULL, caller TEXT NOT NULL, key TEXT NOT NULL,
	message_id INTEGER NOT NULL, updated INTEGER NOT NULL,
	PRIMARY KEY (tenant, caller, key)
);
CREATE INDEX IF NOT EXISTS cap_use_account ON cap_use (tenant, account, class, at);
CREATE INDEX IF NOT EXISTS cap_use_caller ON cap_use (tenant, caller, class, at);
CREATE TABLE IF NOT EXISTS bot_message (
	tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL,
	date INTEGER NOT NULL, edited INTEGER NOT NULL DEFAULT 0, out INTEGER NOT NULL DEFAULT 0,
	from_id TEXT NOT NULL DEFAULT '', from_name TEXT NOT NULL DEFAULT '', from_username TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '', media TEXT NOT NULL DEFAULT '', reply_to INTEGER NOT NULL DEFAULT 0,
	mentions_me INTEGER NOT NULL DEFAULT 0, deleted INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, chat, msg_id)
);
CREATE INDEX IF NOT EXISTS bot_message_date ON bot_message (date);
CREATE TABLE IF NOT EXISTS bot_chat (
	tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, kind TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '', kept_since INTEGER NOT NULL,
	last_id INTEGER NOT NULL DEFAULT 0, last_date INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, chat)
);
CREATE TABLE IF NOT EXISTS bot_press (
	id INTEGER PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL,
	from_id TEXT NOT NULL, from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL, at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS bot_press_chat ON bot_press (tenant, account, chat, id);
CREATE TABLE IF NOT EXISTS bot_event (
	id INTEGER PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, kind TEXT NOT NULL, chat TEXT NOT NULL DEFAULT '',
	from_id TEXT NOT NULL DEFAULT '', from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL DEFAULT '',
	query_id TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS bot_event_account ON bot_event (tenant, account, id);
CREATE TABLE IF NOT EXISTS approval (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL, action TEXT NOT NULL,
	chat TEXT NOT NULL, payload TEXT NOT NULL DEFAULT '', payload_hash TEXT NOT NULL, grant_json TEXT NOT NULL DEFAULT '',
	nonce TEXT NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '',
	created INTEGER NOT NULL, expires INTEGER NOT NULL, decided INTEGER NOT NULL DEFAULT 0,
	card_account TEXT NOT NULL DEFAULT '', card_chat TEXT NOT NULL DEFAULT '', card_msg INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS bot_owner (
	tenant TEXT NOT NULL, account TEXT NOT NULL, owner_id INTEGER NOT NULL, owner_name TEXT NOT NULL DEFAULT '',
	paired_at INTEGER NOT NULL,
	PRIMARY KEY (tenant, account)
);
`
const botSchema = `
CREATE TABLE IF NOT EXISTS bot_peer (
	user_id INTEGER NOT NULL, username TEXT NOT NULL, bot_id INTEGER NOT NULL, access_hash INTEGER NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (user_id, username)
);
`
const chatSchema = `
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
`
const outboxSchema = `
CREATE TABLE IF NOT EXISTS outbox (
	tenant TEXT NOT NULL, account TEXT NOT NULL, key TEXT NOT NULL,
	random_id INTEGER NOT NULL, text TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
	msg_id INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, in_doubt_since INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, key)
);
`
const mirrorSchema = `
CREATE TABLE IF NOT EXISTS mirror_gap (
	tenant TEXT NOT NULL, account TEXT NOT NULL, peer TEXT NOT NULL, reason TEXT NOT NULL,
	upto INTEGER NOT NULL DEFAULT 0, gen INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (tenant, account, peer)
);
CREATE TABLE IF NOT EXISTS mirror_seen (
	tenant TEXT NOT NULL, account TEXT NOT NULL, peer TEXT NOT NULL, msg_id INTEGER NOT NULL,
	edited INTEGER NOT NULL, hash TEXT NOT NULL,
	PRIMARY KEY (tenant, account, peer, msg_id, edited, hash)
);
CREATE TABLE IF NOT EXISTS mirror_message (
	tenant TEXT NOT NULL, account TEXT NOT NULL, peer TEXT NOT NULL, msg_id INTEGER NOT NULL,
	version INTEGER NOT NULL, deleted INTEGER NOT NULL DEFAULT 0,
	date INTEGER NOT NULL, edited INTEGER NOT NULL DEFAULT 0,
	text TEXT NOT NULL, norm TEXT NOT NULL, author TEXT NOT NULL, link TEXT NOT NULL,
	public INTEGER NOT NULL, fwd_peer TEXT NOT NULL DEFAULT '', fwd_id INTEGER NOT NULL DEFAULT 0,
	reply_to INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, peer, msg_id)
);
`
const jobsSchema = `
CREATE TABLE IF NOT EXISTS job (
	id TEXT PRIMARY KEY,
	tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, request_hash TEXT NOT NULL, request TEXT NOT NULL,
	state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', phase TEXT NOT NULL DEFAULT '',
	cancel_requested INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL, deadline_at INTEGER NOT NULL, next_run_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0,
	lease_owner TEXT NOT NULL DEFAULT '', lease_until INTEGER NOT NULL DEFAULT 0, fence INTEGER NOT NULL DEFAULT 0,
	failures INTEGER NOT NULL DEFAULT 0,
	result TEXT NOT NULL DEFAULT '',
	delivery TEXT NOT NULL DEFAULT '', delivery_reason TEXT NOT NULL DEFAULT '',
	delivery_parts INTEGER NOT NULL DEFAULT 0, delivery_tries INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS job_idem ON job (tenant, account, idem_key);
CREATE INDEX IF NOT EXISTS job_runnable ON job (state, next_run_at);
CREATE INDEX IF NOT EXISTS job_newest ON job (tenant, created_at);
CREATE TABLE IF NOT EXISTS job_source (
	job_id TEXT NOT NULL, idx INTEGER NOT NULL, ref TEXT NOT NULL, peer TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', join_state TEXT NOT NULL DEFAULT '',
	cursor TEXT NOT NULL DEFAULT '', pages INTEGER NOT NULL DEFAULT 0, searched INTEGER NOT NULL DEFAULT 0,
	records INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (job_id, idx)
);
CREATE TABLE IF NOT EXISTS job_record (
	job_id TEXT NOT NULL, peer TEXT NOT NULL, msg_id INTEGER NOT NULL,
	date INTEGER NOT NULL, edited INTEGER NOT NULL DEFAULT 0,
	text TEXT NOT NULL, author TEXT NOT NULL, public INTEGER NOT NULL,
	fwd_peer TEXT NOT NULL DEFAULT '', fwd_id INTEGER NOT NULL DEFAULT 0, reply_to INTEGER NOT NULL DEFAULT 0,
	link TEXT NOT NULL DEFAULT '', linked INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (job_id, peer, msg_id)
);
`

// Open opens the database at path, in WAL mode with full synchronous
// commits and a 5 s busy timeout, and brings its schema up to date.
func Open(path string) (*DB, error) {
	return OpenFor(path, Features{Normal: true, Research: true, Mirror: true, Bots: true})
}

// Features chooses which tables to create. Disabling a feature preserves
// existing tables so it can be turned back on without losing state.
type Features struct{ Normal, Research, Mirror, Bots, Join bool }

func OpenFor(path string, features Features) (*DB, error) {
	// The file holds post text and access hashes. It is created private;
	// SQLite gives its journal files the mode of the database file.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	writer, err := pool(path, 1, "journal_mode(WAL)", "synchronous(FULL)", "busy_timeout(5000)", "cache_size(-8192)", "foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	if err := migrate(writer, features); err != nil {
		writer.Close()
		return nil, fmt.Errorf("bring the database up to date: %w", err)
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

// version is the schema version this build writes to PRAGMA user_version.
const version = 2

func hasColumn(tx *sql.Tx, table, column string) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	return n > 0, err
}

// migrate changes a database written by an older build. The schema above
// only creates what is missing; what has to change in place is done here,
// once, in one transaction.
func migrate(db *sql.DB, f Features) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var have int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	if have > version {
		return fmt.Errorf("unsupported database version %d", have)
	}
	schema := hashSchema + actionSchema + auditSchema
	if f.Normal {
		schema += updatesSchema + chatSchema
	}
	if f.Research || f.Join || f.Mirror {
		schema += sourcesSchema
	}
	if f.Research {
		schema += outboxSchema + jobsSchema
	}
	if f.Mirror {
		schema += mirrorSchema
	}
	if f.Bots {
		schema += botSchema
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	// A v1 database may already have normal chats even in a light-only deployment.
	var chats, counts bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='chat'), EXISTS(SELECT 1 FROM sqlite_master WHERE name='chat_counts')").Scan(&chats, &counts); err != nil {
		return err
	}
	if chats && !counts {
		if _, err := tx.Exec(upgradeChats); err != nil {
			return err
		}
	}
	if have == version {
		return tx.Commit()
	}
	if have < 1 {
		// 1: the journal keeps the request and the end time, and a key is
		// stored as the caller gave it. It used to carry the caller in front,
		// behind a zero byte, which tools that read text stop at.
		for column, def := range map[string]string{
			"request":     "TEXT NOT NULL DEFAULT ''",
			"finished_at": "INTEGER NOT NULL DEFAULT 0",
		} {
			has, err := hasColumn(tx, "bot_action", column)
			if err != nil {
				return err
			}
			if !has {
				if _, err := tx.Exec(`ALTER TABLE bot_action ADD COLUMN ` + column + ` ` + def); err != nil {
					return err
				}
			}
		}
		for _, stmt := range []string{
			// The old index goes first: it allowed one action without a key.
			`DROP INDEX IF EXISTS bot_action_key`,
			`UPDATE bot_action SET idem_key = '' WHERE idem_key LIKE 'auto:%'`,
			`UPDATE bot_action SET idem_key = CAST(substr(CAST(idem_key AS BLOB), length(CAST(caller AS BLOB)) + 6) AS TEXT)
			WHERE idem_key LIKE 'key:%'`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(upgradeV2); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
		return err
	}
	return tx.Commit()
}
