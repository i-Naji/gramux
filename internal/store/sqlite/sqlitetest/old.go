package sqlitetest

// The schema text of versions 0 to 2, as those builds had it. It never
// changes.

// firstJournal is the journal of the first live database: the caller was
// folded into the key behind a zero byte, and neither the request nor the end
// time was kept.
const firstJournal = `
CREATE TABLE bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX bot_action_key ON bot_action (tenant, account, idem_key);`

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

const upgradeV2 = `
ALTER TABLE bot_action DROP COLUMN request;
UPDATE bot_action SET result=json_remove(result,'$.messages','$.answer','$.deleted')
 WHERE state='done' AND json_valid(result);
CREATE INDEX action_age ON bot_action(created_at);

CREATE TABLE hashes_v2(
 user_id INTEGER NOT NULL,kind TEXT NOT NULL,id INTEGER NOT NULL,hash INTEGER NOT NULL,
 PRIMARY KEY(user_id,kind,id)
) WITHOUT ROWID;
INSERT INTO hashes_v2 SELECT user_id,kind,id,hash FROM access_hash;
DROP TABLE access_hash;
ALTER TABLE hashes_v2 RENAME TO access_hash;

`
const upgradeChats = `
DELETE FROM chat WHERE user_id<0;
DELETE FROM chat_sync WHERE user_id<0;
DELETE FROM chat_message WHERE user_id<0;
DELETE FROM chat_load WHERE user_id<0;
DELETE FROM chat_load_state WHERE user_id<0;

CREATE INDEX chat_order ON chat(user_id,pinned DESC,top_date DESC,peer_id);
CREATE INDEX chat_repair ON chat(user_id,ns,peer_id) WHERE repair=1;
CREATE TABLE chat_counts(
 user_id INTEGER NOT NULL,kind TEXT NOT NULL,total INTEGER NOT NULL,
 unread INTEGER NOT NULL, archived INTEGER NOT NULL,PRIMARY KEY(user_id,kind)
) WITHOUT ROWID;
INSERT INTO chat_counts SELECT user_id,kind,count(*),sum(unread>0 OR marked),sum(folder=1)
 FROM chat GROUP BY user_id,kind;
CREATE TRIGGER chat_added AFTER INSERT ON chat BEGIN
 ` + addCount + `
END;
CREATE TRIGGER chat_removed AFTER DELETE ON chat BEGIN
 ` + removeCount + `
END;
CREATE TRIGGER chat_changed AFTER UPDATE OF kind,unread,marked,folder ON chat
 WHEN OLD.kind<>NEW.kind OR (OLD.unread>0 OR OLD.marked)<>(NEW.unread>0 OR NEW.marked)
 OR OLD.folder<>NEW.folder BEGIN
 ` + removeCount + addCount + `
END;`

const addCount = `
 INSERT INTO chat_counts VALUES(NEW.user_id,NEW.kind,1,NEW.unread>0 OR NEW.marked,NEW.folder=1)
 ON CONFLICT(user_id,kind) DO UPDATE SET total=total+1,unread=unread+excluded.unread,archived=archived+excluded.archived;
`
const removeCount = `
 UPDATE chat_counts SET total=total-1,unread=unread-(OLD.unread>0 OR OLD.marked),
 archived=archived-(OLD.folder=1) WHERE user_id=OLD.user_id AND kind=OLD.kind;
`
