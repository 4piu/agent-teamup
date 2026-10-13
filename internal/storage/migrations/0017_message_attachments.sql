-- Files attached to a message. The bytes live in data/attachments/<attachment_id>;
-- this row owns each file's state. A removed attachment keeps its row so the
-- message still shows it was there; only its file is deleted.
CREATE TABLE message_attachments (
    attachment_id TEXT PRIMARY KEY
        CHECK (attachment_id GLOB 'att_*' AND length(attachment_id) = 30),
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    position INTEGER NOT NULL CHECK (position >= 0),
    file_name TEXT NOT NULL CHECK (length(CAST(file_name AS BLOB)) BETWEEN 1 AND 255),
    media_type TEXT NOT NULL CHECK (length(media_type) BETWEEN 1 AND 255),
    size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0),
    sha256 BLOB NOT NULL CHECK (length(sha256) = 32),
    removed_at_us INTEGER CHECK (removed_at_us IS NULL OR removed_at_us >= 0),
    removed_by_member_id TEXT REFERENCES members(member_id),
    CHECK ((removed_at_us IS NULL) = (removed_by_member_id IS NULL)),
    UNIQUE (message_id, position)
) STRICT;

-- The operator's file lists page by size or by message order, active rows only.
CREATE INDEX message_attachments_by_size
    ON message_attachments(size_bytes DESC, attachment_id DESC)
    WHERE removed_at_us IS NULL;

-- Metadata is immutable; removal is final.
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
