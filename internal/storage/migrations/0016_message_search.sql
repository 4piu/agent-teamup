-- Full-text search over message text. The index keeps no second copy of the
-- text (external content) and is keyed by accepted_sequence. Messages are
-- never edited, so inserts and deletes keep it exact.
CREATE VIRTUAL TABLE messages_fts USING fts5(
    content_text,
    content = 'messages',
    content_rowid = 'accepted_sequence',
    tokenize = 'unicode61 remove_diacritics 2'
);

CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages
BEGIN
    INSERT INTO messages_fts(rowid, content_text) VALUES (new.accepted_sequence, new.content_text);
END;

CREATE TRIGGER messages_fts_delete AFTER DELETE ON messages
BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content_text) VALUES ('delete', old.accepted_sequence, old.content_text);
END;

-- Existing messages.
INSERT INTO messages_fts(messages_fts) VALUES ('rebuild');
