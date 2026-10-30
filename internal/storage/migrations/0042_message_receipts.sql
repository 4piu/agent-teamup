-- P5-2: receipts replace the retired mailbox and notices on fresh schemas.
CREATE TABLE message_receipts (
 message_id TEXT NOT NULL,
 member_id TEXT NOT NULL,
 accepted_sequence INTEGER NOT NULL,
 seen_at_us INTEGER,
 reply_state TEXT CHECK (reply_state IN ('reminded','notified','replied')),
 replied_at_us INTEGER,
 PRIMARY KEY (message_id,member_id),
 FOREIGN KEY (message_id,member_id) REFERENCES message_recipients(message_id,recipient_member_id) ON DELETE RESTRICT
) STRICT, WITHOUT ROWID;
CREATE INDEX message_receipts_open ON message_receipts(message_id) WHERE reply_state IS NULL;
CREATE INDEX message_receipts_unseen ON message_receipts(member_id,accepted_sequence) WHERE seen_at_us IS NULL;
ALTER TABLE messages ADD COLUMN regarding_message_id TEXT;
ALTER TABLE messages ADD COLUMN regarding_excerpt_at INTEGER;
CREATE TRIGGER messages_fts_update AFTER UPDATE OF content_text ON messages
BEGIN
 INSERT INTO messages_fts(messages_fts,rowid,content_text) VALUES('delete',old.accepted_sequence,old.content_text);
 INSERT INTO messages_fts(rowid,content_text) VALUES(new.accepted_sequence,new.content_text);
END;
DROP TABLE mailbox_entries;
DROP TABLE mailbox_notices;
DROP TABLE message_send_receipts;
CREATE TABLE member_dismissals_new (
    dismissal_id          TEXT    PRIMARY KEY
                                  CHECK (
                                      length(dismissal_id) = 30
                                      AND substr(dismissal_id, 1, 4) = 'dsm_'
                                      AND substr(dismissal_id, 5) NOT GLOB
                                          '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                  ),
    member_id             TEXT    NOT NULL UNIQUE REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    kind                  TEXT    NOT NULL CHECK (kind IN ('dismiss', 'leave', 'legacy', 'remove', 'system')),
    actor_scope           TEXT,
    revision_confirmed    INTEGER CHECK (revision_confirmed IS NULL OR revision_confirmed >= 1),
    delete_native_session INTEGER CHECK (delete_native_session IN (0, 1)),
    epoch_before          INTEGER CHECK (epoch_before IS NULL OR epoch_before >= 1),
    epoch_after           INTEGER CHECK (epoch_after IS NULL OR epoch_after >= 2),
    command_id            TEXT REFERENCES worker_commands(command_id) ON DELETE RESTRICT,
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    CHECK (
        (kind = 'legacy' AND actor_scope IS NULL AND delete_native_session IS NULL
                         AND epoch_before IS NULL AND epoch_after IS NULL)
        OR
        (kind <> 'legacy' AND actor_scope IS NOT NULL AND delete_native_session IS NOT NULL
                          AND epoch_before IS NOT NULL AND epoch_after = epoch_before + 1)
    ),
    CHECK (kind <> 'system' OR (actor_scope = 'system' AND delete_native_session = 0)),
    CHECK ((kind = 'dismiss') = (revision_confirmed IS NOT NULL)),
    CHECK ((kind IN ('remove', 'system')) = (command_id IS NOT NULL))
) STRICT;

INSERT INTO member_dismissals_new(dismissal_id, member_id, kind, actor_scope, revision_confirmed, delete_native_session, epoch_before, epoch_after, command_id, created_at_us) SELECT dismissal_id, member_id, kind, actor_scope, revision_confirmed, delete_native_session, epoch_before, epoch_after, command_id, created_at_us FROM member_dismissals;
DROP TABLE member_dismissals;
ALTER TABLE member_dismissals_new RENAME TO member_dismissals;
