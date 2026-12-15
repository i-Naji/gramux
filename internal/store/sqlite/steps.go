package sqlite

import "database/sql"

// The steps that bring an older database up to date, with the schema text of
// their time. A step that was released is never edited: databases out there
// went through it as it was. What the schema is today is in schema.go.

// journalTables are the tables every database had from the start.
const journalTables = `
CREATE TABLE IF NOT EXISTS access_hash (
	user_id INTEGER NOT NULL, kind TEXT NOT NULL, id INTEGER NOT NULL, hash INTEGER NOT NULL,
	PRIMARY KEY (user_id, kind, id)
);
CREATE TABLE IF NOT EXISTS bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
	request TEXT NOT NULL DEFAULT '', finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS bot_action_caller_key ON bot_action (tenant, account, caller, idem_key) WHERE idem_key <> '';
`

// plainKeys makes the journal keep the request and the end time, and a key
// as the caller gave it. The key used to carry the caller in front, behind a
// zero byte, which tools that read text stop at.
func plainKeys(tx *sql.Tx) error {
	if _, err := tx.Exec(journalTables); err != nil {
		return err
	}
	for _, column := range []struct{ name, def string }{
		{"request", "TEXT NOT NULL DEFAULT ''"},
		{"finished_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if has, err := hasColumn(tx, "bot_action", column.name); err != nil {
			return err
		} else if has {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE bot_action ADD COLUMN ` + column.name + ` ` + column.def); err != nil {
			return err
		}
	}
	// The old index goes first: it allowed one action without a key.
	_, err := tx.Exec(`
DROP INDEX IF EXISTS bot_action_key;
UPDATE bot_action SET idem_key = '' WHERE idem_key LIKE 'auto:%';
UPDATE bot_action SET idem_key = CAST(substr(CAST(idem_key AS BLOB), length(CAST(caller AS BLOB)) + 6) AS TEXT)
 WHERE idem_key LIKE 'key:%';
`)
	return err
}

// compactReceipts preserves action identities, retry markers and delivery
// ids while discarding replayable message bodies.
func compactReceipts(tx *sql.Tx) error {
	if _, err := tx.Exec(journalTables); err != nil {
		return err
	}
	if has, err := hasTable(tx, "chat"); err != nil {
		return err
	} else if has {
		if err := countChats(tx); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`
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
`)
	return err
}

// everyTable gives a database the tables that used to depend on what the
// configuration allowed, and those added since without a version of their own.
func everyTable(tx *sql.Tx) error {
	if _, err := tx.Exec(optionalTables); err != nil {
		return err
	}
	return countChats(tx)
}

const chatTables = `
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

const optionalTables = chatTables + `
CREATE TABLE IF NOT EXISTS update_state (
	user_id INTEGER PRIMARY KEY,
	pts INTEGER NOT NULL, qts INTEGER NOT NULL, date INTEGER NOT NULL, seq INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS channel_state (
	user_id INTEGER NOT NULL, channel_id INTEGER NOT NULL, pts INTEGER NOT NULL,
	PRIMARY KEY (user_id, channel_id)
);
CREATE TABLE IF NOT EXISTS peer (
	user_id INTEGER NOT NULL, name TEXT NOT NULL, ref TEXT NOT NULL,
	channel_id INTEGER NOT NULL DEFAULT 0, public INTEGER NOT NULL DEFAULT 0, pending INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, name)
);
CREATE UNIQUE INDEX IF NOT EXISTS peer_channel ON peer (user_id, channel_id) WHERE channel_id <> 0;
CREATE TABLE IF NOT EXISTS outbox (
	tenant TEXT NOT NULL, account TEXT NOT NULL, key TEXT NOT NULL,
	random_id INTEGER NOT NULL, text TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
	msg_id INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, in_doubt_since INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, key)
);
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
CREATE TABLE IF NOT EXISTS bot_peer (
	user_id INTEGER NOT NULL, username TEXT NOT NULL, bot_id INTEGER NOT NULL, access_hash INTEGER NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (user_id, username)
);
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

// countChats adds the totals of the chat list, which triggers keep, unless
// the database has them.
func countChats(tx *sql.Tx) error {
	if has, err := hasTable(tx, "chat_counts"); err != nil || has {
		return err
	}
	_, err := tx.Exec(chatTables + `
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
 INSERT INTO chat_counts VALUES(NEW.user_id,NEW.kind,1,NEW.unread>0 OR NEW.marked,NEW.folder=1)
 ON CONFLICT(user_id,kind) DO UPDATE SET total=total+1,unread=unread+excluded.unread,archived=archived+excluded.archived;
END;
CREATE TRIGGER chat_removed AFTER DELETE ON chat BEGIN
 UPDATE chat_counts SET total=total-1,unread=unread-(OLD.unread>0 OR OLD.marked),
 archived=archived-(OLD.folder=1) WHERE user_id=OLD.user_id AND kind=OLD.kind;
END;
CREATE TRIGGER chat_changed AFTER UPDATE OF kind,unread,marked,folder ON chat
 WHEN OLD.kind<>NEW.kind OR (OLD.unread>0 OR OLD.marked)<>(NEW.unread>0 OR NEW.marked)
 OR OLD.folder<>NEW.folder BEGIN
 UPDATE chat_counts SET total=total-1,unread=unread-(OLD.unread>0 OR OLD.marked),
 archived=archived-(OLD.folder=1) WHERE user_id=OLD.user_id AND kind=OLD.kind;
 INSERT INTO chat_counts VALUES(NEW.user_id,NEW.kind,1,NEW.unread>0 OR NEW.marked,NEW.folder=1)
 ON CONFLICT(user_id,kind) DO UPDATE SET total=total+1,unread=unread+excluded.unread,archived=archived+excluded.archived;
END;
`)
	return err
}

// credentials ties what outlives a request to the credential that asked, and
// an account to its Telegram user. What is there from before belongs to no
// credential: tokens that OAuth issued end here, and approvals and jobs end
// when the service comes to them.
func credentials(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE account_identity (
	tenant TEXT NOT NULL, account TEXT NOT NULL, tg_id INTEGER NOT NULL, kind TEXT NOT NULL, seen_at INTEGER NOT NULL,
	PRIMARY KEY (tenant, account)
);
ALTER TABLE approval ADD COLUMN credential TEXT NOT NULL DEFAULT '';
ALTER TABLE approval ADD COLUMN grant_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE job ADD COLUMN credential TEXT NOT NULL DEFAULT '';
ALTER TABLE job ADD COLUMN grant_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_request ADD COLUMN family TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_request ADD COLUMN access_credential TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_request ADD COLUMN grant_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_token ADD COLUMN family TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_token ADD COLUMN access_credential TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_token ADD COLUMN grant_digest TEXT NOT NULL DEFAULT '';
CREATE INDEX oauth_token_family ON oauth_token (family);
UPDATE oauth_token SET revoked = 1;
`)
	return err
}

// oneApproval lets a credential wait once for the same write. Of several that
// wait, the newest goes on, and the reason of the others tells the service what
// to say on their cards. It also gives the buttons of a consent card ids of
// their own, which take the place of one secret for all of them.
func oneApproval(tx *sql.Tx) error {
	_, err := tx.Exec(`
UPDATE approval SET state = 'failed', reason = 'asked_again', payload = '', decided = CAST(strftime('%s', 'now') AS INTEGER)
 WHERE state = 'pending' AND rowid NOT IN (
  SELECT id FROM (SELECT rowid AS id, row_number() OVER (PARTITION BY tenant, credential, payload_hash ORDER BY created DESC, rowid DESC) AS n
   FROM approval WHERE state = 'pending') WHERE n = 1);
CREATE UNIQUE INDEX approval_waiting ON approval (tenant, credential, payload_hash) WHERE state = 'pending';
CREATE TABLE saved_sent (
	user_id INTEGER NOT NULL, msg_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, msg_id)
) WITHOUT ROWID;
CREATE TABLE saved_read (
	user_id INTEGER PRIMARY KEY, msg_id INTEGER NOT NULL
);
ALTER TABLE oauth_request DROP COLUMN nonce;
CREATE TABLE oauth_choice (
	id TEXT PRIMARY KEY, request TEXT NOT NULL, tenant TEXT NOT NULL, access TEXT NOT NULL,
	access_credential TEXT NOT NULL, grant_digest TEXT NOT NULL
);
CREATE INDEX oauth_choice_request ON oauth_choice (request);
`)
	return err
}

// downloadedFiles records the chat of each file the service saves. What is in
// the files folder from before is on no record.
func downloadedFiles(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE file (
	tenant TEXT NOT NULL, account TEXT NOT NULL, name TEXT NOT NULL, chat TEXT NOT NULL,
	bytes INTEGER NOT NULL, created INTEGER NOT NULL,
	PRIMARY KEY (tenant, account, name)
);
`)
	return err
}

// consentCode keeps the code that the waiting page and the consent card show.
func consentCode(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE oauth_request ADD COLUMN shown_code TEXT NOT NULL DEFAULT ''`)
	return err
}

// actionParts lets the journal keep what was asked of Telegram, part by part.
// What was open before may have been sent at any time since, so it is never
// sent again. The digests of requests from before left out fields, and are
// marked as such. An approval gets the states that its outcome used to stand
// for; one without an outcome was cut off in the middle.
func actionParts(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE bot_action ADD COLUMN attempted_at INTEGER NOT NULL DEFAULT 0;
UPDATE bot_action SET request_hash = 'v1:' || request_hash;
UPDATE bot_action SET attempted_at = max(created_at, 1), state = 'uncertain', result = '' WHERE state = 'reserved';
CREATE TABLE action_part (
	action_id TEXT NOT NULL, idx INTEGER NOT NULL, body TEXT NOT NULL, state TEXT NOT NULL,
	attempted_at INTEGER NOT NULL DEFAULT 0, msg_id INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (action_id, idx)
) WITHOUT ROWID;

ALTER TABLE cap_use ADD COLUMN action_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX cap_use_action ON cap_use (action_id) WHERE action_id <> '';
CREATE TABLE cap_recipient (
	tenant TEXT NOT NULL, account TEXT NOT NULL, target TEXT NOT NULL, at INTEGER NOT NULL, settled INTEGER NOT NULL,
	PRIMARY KEY (tenant, account, target)
);
INSERT INTO cap_recipient SELECT tenant, account, target, max(at), 1 FROM cap_use WHERE class = 'message' AND target LIKE 'user:%' GROUP BY tenant, account, target;

ALTER TABLE approval ADD COLUMN action_id TEXT NOT NULL DEFAULT '';
UPDATE approval SET state = 'uncertain' WHERE state = 'approved' AND reason <> '';
UPDATE approval SET state = 'done' WHERE state = 'approved' AND result <> '';
UPDATE approval SET state = 'uncertain', reason = 'interrupted', payload = '' WHERE state = 'approved';
UPDATE approval SET state = 'partly_sent' WHERE state = 'failed' AND reason = 'partly_sent';
`)
	return err
}

// sourceAliases lets a channel have several names, and says what is known of a
// request to join it. A request that was on record as out may have had an
// answer or not, which was not kept apart. It also adds an index for what the
// service asks of the approvals every few seconds.
func sourceAliases(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE source_alias (
	user_id INTEGER NOT NULL, name TEXT NOT NULL, peer TEXT NOT NULL,
	PRIMARY KEY (user_id, name)
) WITHOUT ROWID;
ALTER TABLE peer ADD COLUMN join_state TEXT NOT NULL DEFAULT '';
UPDATE peer SET join_state = 'uncertain' WHERE pending <> 0;
ALTER TABLE peer DROP COLUMN pending;
CREATE INDEX approval_state ON approval (state);
`)
	return err
}

// chatRevisions lets an answer about a chat be compared with what happened to
// the chat since it was asked for.
func chatRevisions(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE chat ADD COLUMN rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE chat_sync ADD COLUMN stale_gen INTEGER NOT NULL DEFAULT 0;
ALTER TABLE chat_load_state ADD COLUMN stale_gen INTEGER NOT NULL DEFAULT 0;
`)
	return err
}

// botUpdatesOnce lets what a bot receives come again without being stored twice,
// keeps what was deleted, and the presses on approval cards until they are
// taken. Cursors into the two tables that are made anew never go back.
func botUpdatesOnce(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE bot_press_new (
	id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL,
	from_id TEXT NOT NULL, from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL, at INTEGER NOT NULL,
	once TEXT NOT NULL DEFAULT ''
);
INSERT INTO bot_press_new (id, tenant, account, chat, msg_id, from_id, from_name, data, at)
	SELECT id, tenant, account, chat, msg_id, from_id, from_name, data, at FROM bot_press ORDER BY id;
DROP TABLE bot_press;
ALTER TABLE bot_press_new RENAME TO bot_press;
CREATE INDEX bot_press_chat ON bot_press (tenant, account, chat, id);
CREATE UNIQUE INDEX bot_press_once ON bot_press (tenant, account, once) WHERE once <> '';
CREATE TABLE bot_event_new (
	id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, account TEXT NOT NULL, kind TEXT NOT NULL, chat TEXT NOT NULL DEFAULT '',
	from_id TEXT NOT NULL DEFAULT '', from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL DEFAULT '',
	query_id TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL, once TEXT NOT NULL DEFAULT ''
);
INSERT INTO bot_event_new (id, tenant, account, kind, chat, from_id, from_name, data, query_id, at)
	SELECT id, tenant, account, kind, chat, from_id, from_name, data, query_id, at FROM bot_event ORDER BY id;
DROP TABLE bot_event;
ALTER TABLE bot_event_new RENAME TO bot_event;
CREATE INDEX bot_event_account ON bot_event (tenant, account, id);
CREATE UNIQUE INDEX bot_event_once ON bot_event (tenant, account, kind, chat, from_id, once) WHERE once <> '';
CREATE INDEX bot_event_query ON bot_event (tenant, account, query_id) WHERE query_id <> '';
CREATE TABLE bot_approval_press (
	id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL,
	from_id TEXT NOT NULL, from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL, at INTEGER NOT NULL, once TEXT NOT NULL,
	UNIQUE (tenant, account, once)
);
CREATE TABLE bot_deleted (
	tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (tenant, account, chat, msg_id)
) WITHOUT ROWID;
`)
	return err
}

// catchUpLeft keeps the chats that a catch-up did not read, for the next one, and
// which bot and owner a status message belongs to.
func catchUpLeft(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE catch_up_left (
	tenant TEXT NOT NULL, caller TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, since INTEGER NOT NULL,
	PRIMARY KEY (tenant, caller, account, chat)
) WITHOUT ROWID;
ALTER TABLE owner_status ADD COLUMN bot TEXT NOT NULL DEFAULT '';
ALTER TABLE owner_status ADD COLUMN owner TEXT NOT NULL DEFAULT '';
`)
	return err
}

// upkeep prepares the deletion of what is old, and notes when that began.
func upkeep(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE upkeep (at INTEGER NOT NULL);
INSERT INTO upkeep VALUES (unixepoch());
DROP INDEX approval_state;
CREATE INDEX approval_state ON approval (state, expires);
CREATE INDEX cap_use_at ON cap_use (at);
CREATE INDEX bot_message_id ON bot_message (tenant, account, msg_id);
CREATE INDEX chat_top ON chat (user_id, top_id) WHERE ns <> 'channel';
CREATE TRIGGER job_ended AFTER UPDATE OF state ON job WHEN NEW.state IN ('done', 'cancelled', 'failed') BEGIN
 DELETE FROM job_record WHERE job_id = NEW.id;
END;
`)
	return err
}

// noMirror drops the posts that older builds kept and nothing ever read.
func noMirror(tx *sql.Tx) error {
	_, err := tx.Exec(`DROP TABLE mirror_message; DROP TABLE mirror_seen; DROP TABLE mirror_gap;`)
	return err
}

// termsDone counts the search terms read for each source. A source that was
// searched has read all of its job's terms.
func termsDone(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE job_source ADD COLUMN terms_done INTEGER NOT NULL DEFAULT 0;
UPDATE job_source SET terms_done = COALESCE((SELECT json_array_length(json_extract(job.request, '$.terms')) FROM job WHERE job.id = job_source.job_id), 0)
	WHERE searched = 1;
`)
	return err
}

func hasTable(tx *sql.Tx, table string) (has bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&has)
	return has, err
}

func hasColumn(tx *sql.Tx, table, column string) (has bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE name = ?)`, table, column).Scan(&has)
	return has, err
}

const questionSchema = `
CREATE TABLE owner_question (
    tenant TEXT NOT NULL, account TEXT NOT NULL, owner TEXT NOT NULL,
    caller TEXT NOT NULL, credential TEXT NOT NULL, idem_key TEXT NOT NULL,
    msg_id INTEGER NOT NULL, expires INTEGER NOT NULL, buttons_only INTEGER NOT NULL,
    options TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'waiting', answered INTEGER NOT NULL DEFAULT 0,
    choice INTEGER NOT NULL DEFAULT -1, reply TEXT NOT NULL DEFAULT '', edited INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant, account, owner, msg_id),
    UNIQUE (tenant, account, caller, credential, idem_key)
);
CREATE INDEX question_end ON owner_question (edited, state, expires);
`

const questionCard = "ALTER TABLE owner_question ADD COLUMN card TEXT NOT NULL DEFAULT '';"
