package sqlite

// Run once in the schema transaction. Preserve action identities, retry
// markers and delivery IDs while discarding replayable message bodies.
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
