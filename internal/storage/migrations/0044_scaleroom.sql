-- teamup:rebuild
-- SCALEROOM: no foreign key to durable_events so the change log can be pruned; deadline, attachment and lookup indexes; empty event payloads.
DROP TRIGGER messages_fts_insert;
DROP TRIGGER messages_fts_delete;
DROP TRIGGER messages_fts_update;
DROP TRIGGER service_command_final_outcome_immutable;
CREATE TABLE messages_new (
 message_id TEXT PRIMARY KEY CHECK (length(message_id)=30 AND substr(message_id,1,4)='msg_' AND substr(message_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
 accepted_sequence INTEGER NOT NULL UNIQUE ,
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
INSERT INTO messages_new(message_id, accepted_sequence, sender_member_id, channel_id, content_format, content_text, priority, reply_to_message_id, selector_provenance_json, correlation_id, created_at_us, reply_by_us, regarding_message_id, regarding_excerpt_at) SELECT message_id, accepted_sequence, sender_member_id, channel_id, content_format, content_text, priority, reply_to_message_id, selector_provenance_json, correlation_id, created_at_us, reply_by_us, regarding_message_id, regarding_excerpt_at FROM messages;
DROP TABLE messages;
ALTER TABLE messages_new RENAME TO messages;

CREATE TABLE message_reactions_new (
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    member_id TEXT NOT NULL REFERENCES members(member_id),
    emoji TEXT NOT NULL CHECK (length(CAST(emoji AS BLOB)) BETWEEN 1 AND 128),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    event_sequence INTEGER NOT NULL ,
    PRIMARY KEY (message_id, member_id, emoji)
) STRICT, WITHOUT ROWID;
INSERT INTO message_reactions_new(message_id, member_id, emoji, created_at_us, event_sequence) SELECT message_id, member_id, emoji, created_at_us, event_sequence FROM message_reactions;
DROP TABLE message_reactions;
ALTER TABLE message_reactions_new RENAME TO message_reactions;

CREATE TABLE message_reaction_state_new (
    message_id TEXT PRIMARY KEY REFERENCES messages(message_id),
    sequence INTEGER NOT NULL 
) STRICT;
INSERT INTO message_reaction_state_new(message_id, sequence) SELECT message_id, sequence FROM message_reaction_state;
DROP TABLE message_reaction_state;
ALTER TABLE message_reaction_state_new RENAME TO message_reaction_state;

CREATE TABLE question_batches_new (
    message_id TEXT PRIMARY KEY REFERENCES messages(message_id),
    answerer_member_id TEXT NOT NULL REFERENCES members(member_id),
    state TEXT NOT NULL CHECK (state IN ('open', 'answered', 'withdrawn')),
    questions_json TEXT NOT NULL CHECK (json_valid(questions_json)),
    answers_json TEXT CHECK (answers_json IS NULL OR json_valid(answers_json)),
    -- The source message's accepted sequence; it never changes.
    created_sequence INTEGER NOT NULL ,
    closed_sequence INTEGER ,
    closed_by_member_id TEXT REFERENCES members(member_id),
    closed_at_us INTEGER CHECK (closed_at_us IS NULL OR closed_at_us >= 0),
    reply_status TEXT CHECK (reply_status IS NULL OR reply_status IN ('sent', 'asker_unavailable')),
    reply_message_id TEXT REFERENCES messages(message_id),
    CHECK (
        (state = 'open'
            AND answers_json IS NULL AND closed_sequence IS NULL AND closed_by_member_id IS NULL
            AND closed_at_us IS NULL AND reply_status IS NULL AND reply_message_id IS NULL)
        OR (state = 'withdrawn'
            AND answers_json IS NULL AND closed_sequence IS NOT NULL AND closed_by_member_id IS NOT NULL
            AND closed_at_us IS NOT NULL AND reply_status IS NULL AND reply_message_id IS NULL)
        OR (state = 'answered'
            AND answers_json IS NOT NULL AND closed_sequence IS NOT NULL AND closed_by_member_id IS NOT NULL
            AND closed_at_us IS NOT NULL
            AND ((reply_status = 'sent' AND reply_message_id IS NOT NULL)
              OR (reply_status = 'asker_unavailable' AND reply_message_id IS NULL)))
    )
) STRICT;
INSERT INTO question_batches_new(message_id, answerer_member_id, state, questions_json, answers_json, created_sequence, closed_sequence, closed_by_member_id, closed_at_us, reply_status, reply_message_id) SELECT message_id, answerer_member_id, state, questions_json, answers_json, created_sequence, closed_sequence, closed_by_member_id, closed_at_us, reply_status, reply_message_id FROM question_batches;
DROP TABLE question_batches;
ALTER TABLE question_batches_new RENAME TO question_batches;

CREATE TABLE plugin_service_commands_new (
  creation_sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  command_id TEXT NOT NULL UNIQUE CHECK (length(command_id)=30 AND substr(command_id,1,4)='cmd_' AND substr(command_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  service_id TEXT NOT NULL REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
  operation_id TEXT NOT NULL CHECK (length(operation_id) BETWEEN 1 AND 128 AND operation_id = lower(operation_id) AND operation_id NOT GLOB '*[^a-z0-9._-]*'),
  operation_version INTEGER NOT NULL CHECK (operation_version >= 1),
  operation_destructive INTEGER NOT NULL CHECK (operation_destructive IN (0,1)),
  arguments_json TEXT NOT NULL CHECK (json_valid(arguments_json) AND json_type(arguments_json)='object'),
  result_schema_json TEXT NOT NULL CHECK (json_valid(result_schema_json) AND json_type(result_schema_json)='object'),
  requester_role TEXT NOT NULL CHECK (requester_role IN ('operator','agent','coordinator')),
  requester_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
  requester_scope TEXT NOT NULL CHECK (length(requester_scope) BETWEEN 1 AND 256),
  idempotency_key TEXT NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128 AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
  request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
  correlation_id TEXT CHECK (correlation_id IS NULL OR length(correlation_id) BETWEEN 1 AND 256),
  state TEXT NOT NULL CHECK (state IN ('accepted','dispatched','succeeded','failed','outcome_unknown')),
  revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
  updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
  dispatched_session_id TEXT,
  dispatched_at_us INTEGER,
  terminal_at_us INTEGER,
  terminal_code TEXT CHECK (terminal_code IS NULL OR (length(terminal_code) BETWEEN 1 AND 64 AND terminal_code = lower(terminal_code) AND terminal_code NOT GLOB '*[^a-z0-9._-]*')),
  terminal_summary TEXT CHECK (terminal_summary IS NULL OR length(terminal_summary) BETWEEN 1 AND 1024),
  result_json TEXT CHECK (result_json IS NULL OR (json_valid(result_json) AND json_type(result_json)='object')),
  accepted_event_sequence INTEGER ,
  UNIQUE (requester_scope, idempotency_key),
  CHECK ((requester_role IN ('agent','coordinator') AND requester_member_id IS NOT NULL AND requester_scope = 'member:' || requester_member_id)
      OR (requester_role='operator' AND requester_scope='operator')),
  CHECK (
    (state='accepted' AND dispatched_at_us IS NULL AND terminal_at_us IS NULL AND result_json IS NULL)
 OR (state='dispatched' AND dispatched_at_us IS NOT NULL AND dispatched_session_id IS NOT NULL AND terminal_at_us IS NULL AND result_json IS NULL)
 OR (state IN ('failed','outcome_unknown') AND terminal_at_us IS NOT NULL AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL AND result_json IS NULL)
 OR (state='succeeded' AND terminal_at_us IS NOT NULL AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL AND result_json IS NOT NULL))
) STRICT;
INSERT INTO plugin_service_commands_new(creation_sequence, command_id, service_id, operation_id, operation_version, operation_destructive, arguments_json, result_schema_json, requester_role, requester_member_id, requester_scope, idempotency_key, request_digest_sha256, correlation_id, state, revision, created_at_us, updated_at_us, dispatched_session_id, dispatched_at_us, terminal_at_us, terminal_code, terminal_summary, result_json, accepted_event_sequence) SELECT creation_sequence, command_id, service_id, operation_id, operation_version, operation_destructive, arguments_json, result_schema_json, requester_role, requester_member_id, requester_scope, idempotency_key, request_digest_sha256, correlation_id, state, revision, created_at_us, updated_at_us, dispatched_session_id, dispatched_at_us, terminal_at_us, terminal_code, terminal_summary, result_json, accepted_event_sequence FROM plugin_service_commands;
DROP TABLE plugin_service_commands;
ALTER TABLE plugin_service_commands_new RENAME TO plugin_service_commands;

CREATE TABLE bridge_event_attribution_new (
    event_sequence         INTEGER PRIMARY KEY
                                   ,
    service_id             TEXT NOT NULL
                                   REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
    represented_member_id  TEXT NOT NULL
                                   REFERENCES members(member_id) ON DELETE RESTRICT
) STRICT;
INSERT INTO bridge_event_attribution_new(event_sequence, service_id, represented_member_id) SELECT event_sequence, service_id, represented_member_id FROM bridge_event_attribution;
DROP TABLE bridge_event_attribution;
ALTER TABLE bridge_event_attribution_new RENAME TO bridge_event_attribution;

CREATE INDEX messages_by_channel_sequence ON messages(channel_id,accepted_sequence);
CREATE INDEX messages_by_sender_sequence ON messages(sender_member_id,accepted_sequence);
CREATE INDEX messages_by_reply ON messages(reply_to_message_id) WHERE reply_to_message_id IS NOT NULL;
CREATE INDEX messages_by_reply_author ON messages(reply_to_message_id, sender_member_id, created_at_us) WHERE reply_to_message_id IS NOT NULL;
CREATE INDEX message_reactions_reactors
    ON message_reactions(message_id, emoji, created_at_us, member_id);
CREATE INDEX message_reactions_emoji_order
    ON message_reactions(message_id, created_at_us, emoji);
CREATE INDEX question_batches_by_answerer
    ON question_batches(answerer_member_id, state, created_sequence);
CREATE INDEX plugin_service_commands_service_state ON plugin_service_commands (service_id, state, creation_sequence);
CREATE INDEX plugin_service_commands_requester ON plugin_service_commands (requester_scope, creation_sequence);
CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages BEGIN INSERT INTO messages_fts(rowid,content_text) VALUES(new.accepted_sequence,new.content_text); END;
CREATE TRIGGER messages_fts_delete AFTER DELETE ON messages BEGIN INSERT INTO messages_fts(messages_fts,rowid,content_text) VALUES('delete',old.accepted_sequence,old.content_text); END;
CREATE TRIGGER messages_fts_update AFTER UPDATE OF content_text ON messages
BEGIN
 INSERT INTO messages_fts(messages_fts,rowid,content_text) VALUES('delete',old.accepted_sequence,old.content_text);
 INSERT INTO messages_fts(rowid,content_text) VALUES(new.accepted_sequence,new.content_text);
END;
CREATE TRIGGER service_command_final_outcome_immutable BEFORE UPDATE ON plugin_service_commands
WHEN OLD.state IN ('succeeded','failed') AND (NEW.state IS NOT OLD.state OR NEW.result_json IS NOT OLD.result_json OR NEW.terminal_summary IS NOT OLD.terminal_summary)
BEGIN SELECT RAISE(ABORT, 'service command final outcome is immutable'); END;
CREATE INDEX messages_by_regarding ON messages (regarding_message_id) WHERE regarding_message_id IS NOT NULL;

ALTER TABLE message_receipts ADD COLUMN open_reply_by_us INTEGER;
UPDATE message_receipts SET open_reply_by_us=(SELECT m.reply_by_us FROM messages m WHERE m.message_id=message_receipts.message_id)
 WHERE reply_state IS NULL
   AND EXISTS(SELECT 1 FROM messages m JOIN members r ON r.member_id=message_receipts.member_id AND r.kind='agent'
              WHERE m.message_id=message_receipts.message_id AND m.reply_by_us IS NOT NULL AND m.sender_member_id<>message_receipts.member_id
                AND NOT EXISTS(SELECT 1 FROM question_batches q WHERE q.message_id=m.message_id AND q.state='withdrawn'));
CREATE INDEX message_receipts_open_deadline ON message_receipts (open_reply_by_us, message_id, member_id) WHERE open_reply_by_us IS NOT NULL;

DROP TRIGGER message_attachments_immutable;
ALTER TABLE message_attachments ADD COLUMN accepted_sequence INTEGER NOT NULL DEFAULT 0;
UPDATE message_attachments SET accepted_sequence=(SELECT m.accepted_sequence FROM messages m WHERE m.message_id=message_attachments.message_id);
CREATE TRIGGER message_attachments_immutable
BEFORE UPDATE ON message_attachments
WHEN NEW.attachment_id IS NOT OLD.attachment_id
  OR NEW.message_id IS NOT OLD.message_id
  OR NEW.position IS NOT OLD.position
  OR NEW.file_name IS NOT OLD.file_name
  OR NEW.media_type IS NOT OLD.media_type
  OR NEW.size_bytes IS NOT OLD.size_bytes
  OR NEW.sha256 IS NOT OLD.sha256
  OR OLD.removed_at_us IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'message attachment metadata is immutable and removal is final');
END;
CREATE INDEX message_attachments_by_sequence ON message_attachments (accepted_sequence DESC, attachment_id DESC) WHERE removed_at_us IS NULL;

CREATE INDEX durable_events_by_entity ON durable_events (affected_entity_type, affected_entity_id);
CREATE INDEX activity_records_by_target ON activity_records (target_id);
CREATE INDEX bridge_activity_records_by_target ON bridge_activity_records (target_id);

CREATE INDEX idempotency_records_by_age ON idempotency_records (created_at_us);
CREATE INDEX consumed_channel_create_keys_by_age ON consumed_channel_create_keys (deleted_at_us);
CREATE INDEX bridge_message_idempotency_by_age ON bridge_message_idempotency (created_at_us);
CREATE INDEX reaction_requests_by_age ON reaction_requests (created_at_us);
CREATE INDEX question_batch_requests_by_age ON question_batch_requests (created_at_us);

UPDATE durable_events SET payload_json='{}' WHERE payload_json<>'{}';
