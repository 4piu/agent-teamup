-- Recipient presentation is metadata, not acknowledgment. Historical entries
-- keep NULL: a past acknowledgment does not establish a presentation time.
ALTER TABLE mailbox_entries ADD COLUMN seen_at_us INTEGER
    CHECK (seen_at_us IS NULL OR seen_at_us >= 0);

-- Retain the first observation and never refine final entries. Acknowledgment
-- may set it together with the unread-to-acknowledged transition.
CREATE TRIGGER mailbox_entries_seen_first
BEFORE UPDATE OF seen_at_us ON mailbox_entries
WHEN OLD.seen_at_us IS NOT NULL OR OLD.state <> 'unread'
BEGIN
    SELECT RAISE(ABORT, 'mailbox entry seen time is final');
END;
