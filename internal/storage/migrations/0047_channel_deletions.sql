-- BIGDELETE: the hiding commit survives interrupted background cleanup.
CREATE TABLE channel_deletions (
    channel_id TEXT PRIMARY KEY REFERENCES channels(channel_id),
    started_at_us INTEGER NOT NULL CHECK (started_at_us >= 0)
) STRICT;
