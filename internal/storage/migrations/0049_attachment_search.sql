-- ATTACHSEARCH: search also finds messages by their files' names.
DROP TRIGGER messages_fts_insert;
DROP TRIGGER messages_fts_delete;
DROP TRIGGER messages_fts_update;
DROP TABLE messages_fts;
-- The message's file names in send order, separated by a line feed (names hold no control character).
ALTER TABLE messages ADD COLUMN file_names TEXT NOT NULL DEFAULT '';
UPDATE messages SET file_names = (
    SELECT group_concat(a.file_name, char(10) ORDER BY a.position)
    FROM message_attachments a WHERE a.message_id = messages.message_id)
WHERE EXISTS (SELECT 1 FROM message_attachments a WHERE a.message_id = messages.message_id);
CREATE VIRTUAL TABLE messages_fts USING fts5(
    content_text, file_names,
    content = 'messages', content_rowid = 'accepted_sequence',
    tokenize = 'unicode61 remove_diacritics 2');
CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages BEGIN
    INSERT INTO messages_fts(rowid, content_text, file_names) VALUES (new.accepted_sequence, new.content_text, new.file_names);
END;
CREATE TRIGGER messages_fts_delete AFTER DELETE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content_text, file_names) VALUES ('delete', old.accepted_sequence, old.content_text, old.file_names);
END;
CREATE TRIGGER messages_fts_update AFTER UPDATE OF content_text, file_names ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content_text, file_names) VALUES ('delete', old.accepted_sequence, old.content_text, old.file_names);
    INSERT INTO messages_fts(rowid, content_text, file_names) VALUES (new.accepted_sequence, new.content_text, new.file_names);
END;
INSERT INTO messages_fts(messages_fts) VALUES ('rebuild');
