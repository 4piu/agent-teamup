-- BIGDELETE: the hiding commit survives interrupted background cleanup.
CREATE TABLE channel_deletions (
    channel_id TEXT PRIMARY KEY REFERENCES channels(channel_id),
    started_at_us INTEGER NOT NULL CHECK (started_at_us >= 0)
) STRICT;

-- Each purged message checks this incoming foreign key. Avoid scanning every
-- answered question batch while holding the room writer lock.
CREATE INDEX question_batches_by_reply_message ON question_batches(reply_message_id)
WHERE reply_message_id IS NOT NULL;
