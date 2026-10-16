-- teamup:rebuild
DROP TRIGGER messages_fts_insert;
DROP TRIGGER messages_fts_delete;
DROP TRIGGER mailbox_entries_never_replaced;
DROP TRIGGER mailbox_entries_identity_immutable;
DROP TRIGGER mailbox_entries_state_forward;
DROP TRIGGER mailbox_entries_delete_closed_only;
DROP TRIGGER mailbox_entries_seen_first;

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
 CHECK (reply_to_message_id IS NULL OR reply_to_message_id <> message_id)
) STRICT;
INSERT INTO messages_new SELECT message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,
 CASE priority WHEN 'priority' THEN 'urgent' ELSE priority END,reply_to_message_id,selector_provenance_json,correlation_id,created_at_us FROM messages;
DROP TABLE messages;
ALTER TABLE messages_new RENAME TO messages;
CREATE INDEX messages_by_channel_sequence ON messages(channel_id,accepted_sequence);
CREATE INDEX messages_by_sender_sequence ON messages(sender_member_id,accepted_sequence);
CREATE INDEX messages_by_reply ON messages(reply_to_message_id) WHERE reply_to_message_id IS NOT NULL;
CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages BEGIN INSERT INTO messages_fts(rowid,content_text) VALUES(new.accepted_sequence,new.content_text); END;
CREATE TRIGGER messages_fts_delete AFTER DELETE ON messages BEGIN INSERT INTO messages_fts(messages_fts,rowid,content_text) VALUES('delete',old.accepted_sequence,old.content_text); END;

CREATE TABLE mailbox_entries_new (
 message_id TEXT NOT NULL,
 recipient_member_id TEXT NOT NULL,
 channel_id TEXT NOT NULL REFERENCES channels(channel_id) ON DELETE RESTRICT,
 sequence INTEGER NOT NULL CHECK (sequence >= 1),
 priority TEXT NOT NULL CHECK (priority IN ('urgent','normal','low')),
 state TEXT NOT NULL CHECK (state IN ('unread','acknowledged','closed')),
 acknowledged_at_us INTEGER CHECK (acknowledged_at_us IS NULL OR acknowledged_at_us >= 0),
 closed_reason TEXT CHECK (closed_reason IS NULL OR closed_reason IN ('recipient_dismissed','channel_deleted')),
 closed_at_us INTEGER CHECK (closed_at_us IS NULL OR closed_at_us >= 0),
 seen_at_us INTEGER CHECK (seen_at_us IS NULL OR seen_at_us >= 0),
 low_woken INTEGER NOT NULL DEFAULT 0 CHECK (low_woken IN (0,1)),
 PRIMARY KEY(message_id,recipient_member_id),
 FOREIGN KEY(message_id,recipient_member_id) REFERENCES message_recipients(message_id,recipient_member_id) ON DELETE RESTRICT,
 CHECK ((state='unread' AND acknowledged_at_us IS NULL AND closed_reason IS NULL AND closed_at_us IS NULL)
 OR (state='acknowledged' AND acknowledged_at_us IS NOT NULL AND closed_reason IS NULL AND closed_at_us IS NULL)
 OR (state='closed' AND acknowledged_at_us IS NULL AND closed_reason IS NOT NULL AND closed_at_us IS NOT NULL))
) STRICT, WITHOUT ROWID;
INSERT INTO mailbox_entries_new(message_id,recipient_member_id,channel_id,sequence,priority,state,acknowledged_at_us,closed_reason,closed_at_us,seen_at_us)
 SELECT message_id,recipient_member_id,channel_id,sequence,CASE priority WHEN 'priority' THEN 'urgent' ELSE priority END,state,acknowledged_at_us,closed_reason,closed_at_us,seen_at_us FROM mailbox_entries;
DROP TABLE mailbox_entries;
ALTER TABLE mailbox_entries_new RENAME TO mailbox_entries;
CREATE INDEX mailbox_entries_by_recipient ON mailbox_entries(recipient_member_id,state,sequence);
CREATE TRIGGER mailbox_entries_never_replaced BEFORE INSERT ON mailbox_entries WHEN EXISTS(SELECT 1 FROM mailbox_entries WHERE message_id=NEW.message_id AND recipient_member_id=NEW.recipient_member_id) BEGIN SELECT RAISE(ABORT,'mailbox entry already exists'); END;
CREATE TRIGGER mailbox_entries_identity_immutable BEFORE UPDATE OF message_id,recipient_member_id,channel_id,sequence,priority ON mailbox_entries BEGIN SELECT RAISE(ABORT,'mailbox entry identity is immutable'); END;
CREATE TRIGGER mailbox_entries_state_forward BEFORE UPDATE OF state,acknowledged_at_us,closed_reason,closed_at_us ON mailbox_entries WHEN OLD.state<>'unread' BEGIN SELECT RAISE(ABORT,'mailbox entry state is final'); END;
CREATE TRIGGER mailbox_entries_delete_closed_only BEFORE DELETE ON mailbox_entries WHEN OLD.state='unread' BEGIN SELECT RAISE(ABORT,'an unread mailbox entry must be closed before it is deleted'); END;
CREATE TRIGGER mailbox_entries_seen_first BEFORE UPDATE OF seen_at_us ON mailbox_entries WHEN OLD.seen_at_us IS NOT NULL OR OLD.state<>'unread' BEGIN SELECT RAISE(ABORT,'mailbox entry seen time is final'); END;
