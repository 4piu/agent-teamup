-- Stable @member and #channel mentions. A mention annotates one span of a
-- message's immutable text with the member or channel it names; readers show
-- the target's current name. Mentions never change the text, recipients,
-- mailbox entries or read state, and they route, notify and wake no one.
CREATE TABLE message_mentions (
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    position INTEGER NOT NULL CHECK (position >= 0),
    -- Code points into content_text; a span is '@' or '#' plus at least one.
    start INTEGER NOT NULL CHECK (start >= 0),
    length INTEGER NOT NULL CHECK (length >= 2),
    kind TEXT NOT NULL CHECK (kind IN ('member', 'channel')),
    -- No foreign key: a mentioned channel may later be deleted, and the
    -- annotation is kept and read as deleted.
    target_id TEXT NOT NULL CHECK (
        (kind = 'member' AND length(target_id) = 30 AND substr(target_id, 1, 4) = 'mem_')
        OR (kind = 'channel' AND length(target_id) = 30 AND substr(target_id, 1, 4) = 'chn_')
    ),
    source TEXT NOT NULL CHECK (source IN ('author', 'backfill')),
    rule_id TEXT CHECK ((source = 'author' AND rule_id IS NULL) OR (source = 'backfill' AND rule_id IS NOT NULL)),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    PRIMARY KEY (message_id, position)
) STRICT, WITHOUT ROWID;

-- The Mentions filter: messages that mention one member.
CREATE INDEX message_mentions_by_target ON message_mentions(kind, target_id, message_id);

-- A message's annotations are written once, by its sender or one backfill,
-- and never change; channel delete removes them with their message.
CREATE TRIGGER message_mentions_immutable
BEFORE UPDATE ON message_mentions
BEGIN
    SELECT RAISE(ABORT, 'message mentions are immutable');
END;

-- Idempotent backfill applies. A replay returns the recorded result: counts
-- and the digest, never message IDs, so a channel purge leaves nothing
-- dangling. Rows are kept for the room's lifetime.
CREATE TABLE mention_backfill_requests (
    project_id TEXT NOT NULL REFERENCES project_metadata(project_id),
    actor_scope TEXT NOT NULL CHECK (length(actor_scope) > 0),
    idempotency_key TEXT NOT NULL CHECK (
        length(idempotency_key) BETWEEN 1 AND 128
        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
    ),
    request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
    result_json TEXT NOT NULL CHECK (json_valid(result_json)),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    PRIMARY KEY (project_id, actor_scope, idempotency_key)
) STRICT;
