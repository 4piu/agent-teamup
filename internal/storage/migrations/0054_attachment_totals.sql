CREATE TABLE channel_attachment_totals (
    channel_id TEXT PRIMARY KEY REFERENCES channels(channel_id),
    current_count INTEGER NOT NULL CHECK (current_count >= 0),
    current_bytes INTEGER NOT NULL CHECK (current_bytes >= 0)
) WITHOUT ROWID;

INSERT INTO channel_attachment_totals (channel_id, current_count, current_bytes)
SELECT m.channel_id, count(*), sum(a.size_bytes)
FROM message_attachments a JOIN messages m USING (message_id)
WHERE a.removed_at_us IS NULL
GROUP BY m.channel_id;

-- The attachment mutations and these updates commit together. The purge
-- deletes attachment rows before deleting their parent messages.
CREATE TRIGGER channel_attachment_totals_insert AFTER INSERT ON message_attachments
WHEN NEW.removed_at_us IS NULL
BEGIN
    INSERT INTO channel_attachment_totals (channel_id, current_count, current_bytes)
    SELECT channel_id, 1, NEW.size_bytes FROM messages WHERE message_id = NEW.message_id
    ON CONFLICT (channel_id) DO UPDATE SET
        current_count = current_count + excluded.current_count,
        current_bytes = current_bytes + excluded.current_bytes;
END;

CREATE TRIGGER channel_attachment_totals_remove AFTER UPDATE OF removed_at_us ON message_attachments
WHEN OLD.removed_at_us IS NULL AND NEW.removed_at_us IS NOT NULL
BEGIN
    UPDATE channel_attachment_totals
    SET current_count = current_count - 1, current_bytes = current_bytes - OLD.size_bytes
    WHERE channel_id = (SELECT channel_id FROM messages WHERE message_id = OLD.message_id);
    DELETE FROM channel_attachment_totals WHERE current_count = 0
        AND channel_id = (SELECT channel_id FROM messages WHERE message_id = OLD.message_id);
END;

CREATE TRIGGER channel_attachment_totals_purge AFTER DELETE ON message_attachments
WHEN OLD.removed_at_us IS NULL
BEGIN
    UPDATE channel_attachment_totals
    SET current_count = current_count - 1, current_bytes = current_bytes - OLD.size_bytes
    WHERE channel_id = (SELECT channel_id FROM messages WHERE message_id = OLD.message_id);
    DELETE FROM channel_attachment_totals WHERE current_count = 0
        AND channel_id = (SELECT channel_id FROM messages WHERE message_id = OLD.message_id);
END;
