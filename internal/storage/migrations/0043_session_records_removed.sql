-- teamup:rebuild
-- AT-222: process-local sessions have no stored mirror.
CREATE TABLE agent_members_new (
    member_id                 TEXT PRIMARY KEY,
    member_kind               TEXT NOT NULL DEFAULT 'agent' CHECK (member_kind = 'agent'),
    connector_namespace      TEXT NOT NULL CHECK (length(connector_namespace) > 0),
    connector_subject_value  TEXT NOT NULL CHECK (length(connector_subject_value) > 0),
    profile                   TEXT NOT NULL DEFAULT 'worker'
                                   CHECK (profile IN ('worker', 'coordinator')),
    byoc_enrolled_at_us       INTEGER,
    byoc_enrollment_revision  INTEGER NOT NULL DEFAULT 0
                                   CHECK (byoc_enrollment_revision >= 0),
    retired_at_us             INTEGER CHECK (retired_at_us IS NULL OR retired_at_us >= 0),
    mail_paused INTEGER NOT NULL DEFAULT 0,
    control_mode TEXT NOT NULL DEFAULT 'byoc' CHECK (control_mode IN ('byoc','managed')),
    FOREIGN KEY (member_id, member_kind)
        REFERENCES members(member_id, kind)
        ON DELETE RESTRICT
) STRICT;
INSERT INTO agent_members_new(member_id,member_kind,connector_namespace,connector_subject_value,profile,byoc_enrolled_at_us,byoc_enrollment_revision,retired_at_us,mail_paused,control_mode) SELECT member_id,member_kind,connector_namespace,connector_subject_value,profile,byoc_enrolled_at_us,byoc_enrollment_revision,retired_at_us,mail_paused,control_mode FROM agent_members;
DROP TABLE agent_members;
ALTER TABLE agent_members_new RENAME TO agent_members;
CREATE UNIQUE INDEX agent_members_live_subject
    ON agent_members (connector_namespace, connector_subject_value)
    WHERE retired_at_us IS NULL;


DROP TRIGGER messages_fts_insert;
DROP TRIGGER messages_fts_delete;
DROP TRIGGER messages_fts_update;
CREATE TABLE messages_new (
 message_id TEXT PRIMARY KEY CHECK (length(message_id)=30 AND substr(message_id,1,4)='msg_' AND substr(message_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
 accepted_sequence INTEGER NOT NULL UNIQUE REFERENCES durable_events(sequence) ON DELETE RESTRICT,
 sender_member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
 channel_id TEXT NOT NULL REFERENCES channels(channel_id) ON DELETE RESTRICT,
 content_format TEXT NOT NULL CHECK (content_format IN ('text/plain','text/markdown')),
 content_text TEXT NOT NULL,
 priority TEXT NOT NULL CHECK (priority IN ('urgent','normal','low')),
 reply_to_message_id TEXT REFERENCES messages_new(message_id) ON DELETE RESTRICT,
 selector_provenance_json TEXT CHECK (selector_provenance_json IS NULL OR (json_valid(selector_provenance_json) AND json_type(selector_provenance_json)='object')),
 correlation_id TEXT,
 created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
 reply_by_us INTEGER CHECK(reply_by_us IS NULL OR reply_by_us >= 0),
 regarding_message_id TEXT,
 regarding_excerpt_at INTEGER,
 CHECK (reply_to_message_id IS NULL OR reply_to_message_id <> message_id)
) STRICT;
INSERT INTO messages_new(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,reply_to_message_id,selector_provenance_json,correlation_id,created_at_us,reply_by_us,regarding_message_id,regarding_excerpt_at) SELECT message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,reply_to_message_id,selector_provenance_json,correlation_id,created_at_us,reply_by_us,regarding_message_id,regarding_excerpt_at FROM messages;
DROP TABLE messages;
ALTER TABLE messages_new RENAME TO messages;
CREATE INDEX messages_by_channel_sequence ON messages(channel_id,accepted_sequence);
CREATE INDEX messages_by_sender_sequence ON messages(sender_member_id,accepted_sequence);
CREATE INDEX messages_by_reply ON messages(reply_to_message_id) WHERE reply_to_message_id IS NOT NULL;
CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages BEGIN INSERT INTO messages_fts(rowid,content_text) VALUES(new.accepted_sequence,new.content_text); END;
CREATE TRIGGER messages_fts_delete AFTER DELETE ON messages BEGIN INSERT INTO messages_fts(messages_fts,rowid,content_text) VALUES('delete',old.accepted_sequence,old.content_text); END;

CREATE INDEX messages_by_reply_author ON messages(reply_to_message_id, sender_member_id, created_at_us) WHERE reply_to_message_id IS NOT NULL;
CREATE INDEX messages_by_reply_due ON messages(reply_by_us, message_id) WHERE reply_by_us IS NOT NULL;
CREATE TRIGGER messages_fts_update AFTER UPDATE OF content_text ON messages
BEGIN
 INSERT INTO messages_fts(messages_fts,rowid,content_text) VALUES('delete',old.accepted_sequence,old.content_text);
 INSERT INTO messages_fts(rowid,content_text) VALUES(new.accepted_sequence,new.content_text);
END;

DROP TABLE logical_sessions;
