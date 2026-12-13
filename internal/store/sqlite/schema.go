package sqlite

// schema is every table, index and trigger of a new database. An older one
// gets to the same by the migrations: a change here needs a migration that
// makes it too, and a column that a migration adds stands last in its table,
// where ALTER TABLE puts it.
const schema = `
-- The Telegram user that each account is.
CREATE TABLE account_identity (
	tenant TEXT NOT NULL, account TEXT NOT NULL, tg_id INTEGER NOT NULL, kind TEXT NOT NULL, seen_at INTEGER NOT NULL,
	PRIMARY KEY (tenant, account)
);

-- Telegram peers and how far each account's updates were read.
CREATE TABLE access_hash (
	user_id INTEGER NOT NULL, kind TEXT NOT NULL, id INTEGER NOT NULL, hash INTEGER NOT NULL,
	PRIMARY KEY (user_id, kind, id)
) WITHOUT ROWID;
CREATE TABLE peer (
	user_id INTEGER NOT NULL, name TEXT NOT NULL, ref TEXT NOT NULL,
	channel_id INTEGER NOT NULL DEFAULT 0, public INTEGER NOT NULL DEFAULT 0, join_state TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (user_id, name)
);
-- The other names of a channel that has a record in peer.
CREATE TABLE source_alias (
	user_id INTEGER NOT NULL, name TEXT NOT NULL, peer TEXT NOT NULL,
	PRIMARY KEY (user_id, name)
) WITHOUT ROWID;
CREATE UNIQUE INDEX peer_channel ON peer (user_id, channel_id) WHERE channel_id <> 0;
CREATE TABLE bot_peer (
	user_id INTEGER NOT NULL, username TEXT NOT NULL, bot_id INTEGER NOT NULL, access_hash INTEGER NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (user_id, username)
);
CREATE TABLE update_state (
	user_id INTEGER PRIMARY KEY,
	pts INTEGER NOT NULL, qts INTEGER NOT NULL, date INTEGER NOT NULL, seq INTEGER NOT NULL
);
CREATE TABLE channel_state (
	user_id INTEGER NOT NULL, channel_id INTEGER NOT NULL, pts INTEGER NOT NULL,
	PRIMARY KEY (user_id, channel_id)
);

-- Each account's chat list. Triggers keep the totals in chat_counts.
CREATE TABLE chat (
	user_id INTEGER NOT NULL, ns TEXT NOT NULL, peer_id INTEGER NOT NULL, kind TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '',
	top_id INTEGER NOT NULL DEFAULT 0, top_date INTEGER NOT NULL DEFAULT 0,
	unread INTEGER NOT NULL DEFAULT 0, mentions INTEGER NOT NULL DEFAULT 0,
	read_in INTEGER NOT NULL DEFAULT 0, read_out INTEGER NOT NULL DEFAULT 0,
	pinned INTEGER NOT NULL DEFAULT 0, folder INTEGER NOT NULL DEFAULT 0,
	marked INTEGER NOT NULL DEFAULT 0, muted_until INTEGER NOT NULL DEFAULT 0,
	repair INTEGER NOT NULL DEFAULT 0,
	rev INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, ns, peer_id)
);
CREATE TABLE chat_load_state (
	user_id INTEGER PRIMARY KEY, folder INTEGER NOT NULL, date INTEGER NOT NULL, msg_id INTEGER NOT NULL,
	kind TEXT NOT NULL, peer_id INTEGER NOT NULL,
	stale_gen INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE chat_load (
	user_id INTEGER NOT NULL, ns TEXT NOT NULL, peer_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, ns, peer_id)
);
CREATE TABLE chat_message (
	user_id INTEGER NOT NULL, msg_id INTEGER NOT NULL, ns TEXT NOT NULL, peer_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, msg_id)
);
CREATE TABLE chat_sync (
	user_id INTEGER PRIMARY KEY, loaded_at INTEGER NOT NULL DEFAULT 0, stale INTEGER NOT NULL DEFAULT 0,
	stale_gen INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE run_state (
	user_id INTEGER PRIMARY KEY, running INTEGER NOT NULL
);
CREATE INDEX chat_order ON chat(user_id,pinned DESC,top_date DESC,peer_id);
CREATE INDEX chat_top ON chat (user_id, top_id) WHERE ns <> 'channel';
CREATE INDEX chat_repair ON chat(user_id,ns,peer_id) WHERE repair=1;
CREATE TABLE chat_counts(
 user_id INTEGER NOT NULL,kind TEXT NOT NULL,total INTEGER NOT NULL,
 unread INTEGER NOT NULL, archived INTEGER NOT NULL,PRIMARY KEY(user_id,kind)
) WITHOUT ROWID;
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

-- When this kind of database first had rows deleted by age: what was there then
-- is kept for as long again. Empty in a new one.
CREATE TABLE upkeep (at INTEGER NOT NULL);

-- Which chat each file came from that the service saved.
CREATE TABLE file (
	tenant TEXT NOT NULL, account TEXT NOT NULL, name TEXT NOT NULL, chat TEXT NOT NULL,
	bytes INTEGER NOT NULL, created INTEGER NOT NULL,
	PRIMARY KEY (tenant, account, name)
);

-- What agents did, what was refused, and what counts against their limits.
CREATE TABLE bot_action (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL,
	idem_key TEXT NOT NULL, kind TEXT NOT NULL, bot TEXT NOT NULL, request_hash TEXT NOT NULL,
	random_id INTEGER NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0, attempted_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX bot_action_caller_key ON bot_action (tenant, account, caller, idem_key) WHERE idem_key <> '';
CREATE INDEX action_age ON bot_action (created_at);
-- The messages of an action that sends several. The body goes when it is over.
CREATE TABLE action_part (
	action_id TEXT NOT NULL, idx INTEGER NOT NULL, body TEXT NOT NULL, state TEXT NOT NULL,
	attempted_at INTEGER NOT NULL DEFAULT 0, msg_id INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (action_id, idx)
) WITHOUT ROWID;
CREATE TABLE audit (
	id INTEGER PRIMARY KEY, at INTEGER NOT NULL,
	tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL, action TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '', outcome TEXT NOT NULL, action_id TEXT NOT NULL DEFAULT '',
	payload_hash TEXT NOT NULL DEFAULT '', message_ids TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_caller ON audit (tenant, caller, at);
CREATE INDEX audit_at ON audit (at);
CREATE TABLE cap_use (
	id INTEGER PRIMARY KEY, at INTEGER NOT NULL,
	tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL, class TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '', fresh INTEGER NOT NULL DEFAULT 0, n INTEGER NOT NULL DEFAULT 1,
	action_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX cap_use_at ON cap_use (at);
CREATE INDEX cap_use_account ON cap_use (tenant, account, class, at);
CREATE INDEX cap_use_caller ON cap_use (tenant, caller, class, at);
CREATE UNIQUE INDEX cap_use_action ON cap_use (action_id) WHERE action_id <> '';
-- The people an account wrote to. settled says that something arrived.
CREATE TABLE cap_recipient (
	tenant TEXT NOT NULL, account TEXT NOT NULL, target TEXT NOT NULL, at INTEGER NOT NULL, settled INTEGER NOT NULL,
	PRIMARY KEY (tenant, account, target)
);
CREATE TABLE catch_up_mark (
	tenant TEXT NOT NULL, caller TEXT NOT NULL, account TEXT NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (tenant, caller, account)
);
CREATE TABLE catch_up_left (
	tenant TEXT NOT NULL, caller TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, since INTEGER NOT NULL,
	PRIMARY KEY (tenant, caller, account, chat)
) WITHOUT ROWID;
CREATE TABLE owner_status (
	tenant TEXT NOT NULL, caller TEXT NOT NULL, key TEXT NOT NULL,
	message_id INTEGER NOT NULL, updated INTEGER NOT NULL,
	bot TEXT NOT NULL DEFAULT '', owner TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (tenant, caller, key)
);

-- What bot accounts received, and who owns them.
CREATE TABLE bot_message (
	tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL,
	date INTEGER NOT NULL, edited INTEGER NOT NULL DEFAULT 0, out INTEGER NOT NULL DEFAULT 0,
	from_id TEXT NOT NULL DEFAULT '', from_name TEXT NOT NULL DEFAULT '', from_username TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '', media TEXT NOT NULL DEFAULT '', reply_to INTEGER NOT NULL DEFAULT 0,
	mentions_me INTEGER NOT NULL DEFAULT 0, deleted INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, chat, msg_id)
);
CREATE INDEX bot_message_id ON bot_message (tenant, account, msg_id);
CREATE INDEX bot_message_date ON bot_message (date);
CREATE TABLE bot_chat (
	tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, kind TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '', kept_since INTEGER NOT NULL,
	last_id INTEGER NOT NULL DEFAULT 0, last_date INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, chat)
);
CREATE TABLE bot_press (
	id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, msg_id INTEGER NOT NULL,
	from_id TEXT NOT NULL, from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL, at INTEGER NOT NULL,
	once TEXT NOT NULL DEFAULT ''
);
CREATE INDEX bot_press_chat ON bot_press (tenant, account, chat, id);
CREATE UNIQUE INDEX bot_press_once ON bot_press (tenant, account, once) WHERE once <> '';
CREATE TABLE bot_event (
	id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, account TEXT NOT NULL, kind TEXT NOT NULL, chat TEXT NOT NULL DEFAULT '',
	from_id TEXT NOT NULL DEFAULT '', from_name TEXT NOT NULL DEFAULT '', data TEXT NOT NULL DEFAULT '',
	query_id TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL, once TEXT NOT NULL DEFAULT ''
);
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
CREATE TABLE bot_owner (
	tenant TEXT NOT NULL, account TEXT NOT NULL, owner_id INTEGER NOT NULL, owner_name TEXT NOT NULL DEFAULT '',
	paired_at INTEGER NOT NULL,
	PRIMARY KEY (tenant, account)
);

-- What waits for the owner's decision, and who signed in from elsewhere.
CREATE TABLE approval (
	id TEXT PRIMARY KEY, tenant TEXT NOT NULL, account TEXT NOT NULL, caller TEXT NOT NULL, action TEXT NOT NULL,
	chat TEXT NOT NULL, payload TEXT NOT NULL DEFAULT '', payload_hash TEXT NOT NULL, grant_json TEXT NOT NULL DEFAULT '',
	nonce TEXT NOT NULL, state TEXT NOT NULL, result TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '',
	created INTEGER NOT NULL, expires INTEGER NOT NULL, decided INTEGER NOT NULL DEFAULT 0,
	card_account TEXT NOT NULL DEFAULT '', card_chat TEXT NOT NULL DEFAULT '', card_msg INTEGER NOT NULL DEFAULT 0,
	credential TEXT NOT NULL DEFAULT '', grant_digest TEXT NOT NULL DEFAULT '', action_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX approval_state ON approval (state, expires);
CREATE UNIQUE INDEX approval_waiting ON approval (tenant, credential, payload_hash) WHERE state = 'pending';
-- What the service sent to a person's own chat, where approval cards are
-- answered, and how far the answers there were read.
CREATE TABLE saved_sent (
	user_id INTEGER NOT NULL, msg_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, msg_id)
) WITHOUT ROWID;
CREATE TABLE saved_read (
	user_id INTEGER PRIMARY KEY, msg_id INTEGER NOT NULL
);
CREATE TABLE oauth_client (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, redirect_uris TEXT NOT NULL, created INTEGER NOT NULL
);
CREATE TABLE oauth_request (
	id TEXT PRIMARY KEY, client TEXT NOT NULL, redirect_uri TEXT NOT NULL,
	challenge TEXT NOT NULL, state TEXT NOT NULL DEFAULT '', access TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL, code TEXT NOT NULL DEFAULT '', expires INTEGER NOT NULL,
	family TEXT NOT NULL DEFAULT '', access_credential TEXT NOT NULL DEFAULT '', grant_digest TEXT NOT NULL DEFAULT '',
	shown_code TEXT NOT NULL DEFAULT ''
);
CREATE INDEX oauth_request_code ON oauth_request (code);
-- The buttons of a consent card, by the random id that each carries.
CREATE TABLE oauth_choice (
	id TEXT PRIMARY KEY, request TEXT NOT NULL, tenant TEXT NOT NULL, access TEXT NOT NULL,
	access_credential TEXT NOT NULL, grant_digest TEXT NOT NULL
);
CREATE INDEX oauth_choice_request ON oauth_choice (request);
CREATE TABLE oauth_token (
	hash TEXT PRIMARY KEY, kind TEXT NOT NULL, client TEXT NOT NULL, access TEXT NOT NULL,
	expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0,
	family TEXT NOT NULL DEFAULT '', access_credential TEXT NOT NULL DEFAULT '', grant_digest TEXT NOT NULL DEFAULT ''
);
CREATE INDEX oauth_token_family ON oauth_token (family);

-- Research jobs and the messages that deliver them.
CREATE TABLE job (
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
	delivery_parts INTEGER NOT NULL DEFAULT 0, delivery_tries INTEGER NOT NULL DEFAULT 0,
	credential TEXT NOT NULL DEFAULT '', grant_digest TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX job_idem ON job (tenant, account, idem_key);
CREATE INDEX job_runnable ON job (state, next_run_at);
CREATE INDEX job_newest ON job (tenant, created_at);
CREATE TABLE job_source (
	job_id TEXT NOT NULL, idx INTEGER NOT NULL, ref TEXT NOT NULL, peer TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', join_state TEXT NOT NULL DEFAULT '',
	cursor TEXT NOT NULL DEFAULT '', pages INTEGER NOT NULL DEFAULT 0, searched INTEGER NOT NULL DEFAULT 0,
	records INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (job_id, idx)
);
CREATE TABLE job_record (
	job_id TEXT NOT NULL, peer TEXT NOT NULL, msg_id INTEGER NOT NULL,
	date INTEGER NOT NULL, edited INTEGER NOT NULL DEFAULT 0,
	text TEXT NOT NULL, author TEXT NOT NULL, public INTEGER NOT NULL,
	fwd_peer TEXT NOT NULL DEFAULT '', fwd_id INTEGER NOT NULL DEFAULT 0, reply_to INTEGER NOT NULL DEFAULT 0,
	link TEXT NOT NULL DEFAULT '', linked INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (job_id, peer, msg_id)
);
-- What a job read goes as soon as it ends, in whatever way.
CREATE TRIGGER job_ended AFTER UPDATE OF state ON job WHEN NEW.state IN ('done', 'cancelled', 'failed') BEGIN
 DELETE FROM job_record WHERE job_id = NEW.id;
END;
CREATE TABLE outbox (
	tenant TEXT NOT NULL, account TEXT NOT NULL, key TEXT NOT NULL,
	random_id INTEGER NOT NULL, text TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
	msg_id INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, in_doubt_since INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, key)
);

-- Posts of known sources, kept as they arrive.
CREATE TABLE mirror_gap (
	tenant TEXT NOT NULL, account TEXT NOT NULL, peer TEXT NOT NULL, reason TEXT NOT NULL,
	upto INTEGER NOT NULL DEFAULT 0, gen INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (tenant, account, peer)
);
CREATE TABLE mirror_seen (
	tenant TEXT NOT NULL, account TEXT NOT NULL, peer TEXT NOT NULL, msg_id INTEGER NOT NULL,
	edited INTEGER NOT NULL, hash TEXT NOT NULL,
	PRIMARY KEY (tenant, account, peer, msg_id, edited, hash)
);
CREATE TABLE mirror_message (
	tenant TEXT NOT NULL, account TEXT NOT NULL, peer TEXT NOT NULL, msg_id INTEGER NOT NULL,
	version INTEGER NOT NULL, deleted INTEGER NOT NULL DEFAULT 0,
	date INTEGER NOT NULL, edited INTEGER NOT NULL DEFAULT 0,
	text TEXT NOT NULL, norm TEXT NOT NULL, author TEXT NOT NULL, link TEXT NOT NULL,
	public INTEGER NOT NULL, fwd_peer TEXT NOT NULL DEFAULT '', fwd_id INTEGER NOT NULL DEFAULT 0,
	reply_to INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (tenant, account, peer, msg_id)
);
`
