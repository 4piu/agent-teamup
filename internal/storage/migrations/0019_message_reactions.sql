-- Emoji reactions on messages. A reaction is one member's one emoji on one
-- message. It changes nothing about the message, its recipients, their
-- mailbox entries or read state, and it wakes nobody.
CREATE TABLE message_reactions (
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    member_id TEXT NOT NULL REFERENCES members(member_id),
    emoji TEXT NOT NULL CHECK (length(CAST(emoji AS BLOB)) BETWEEN 1 AND 128),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    event_sequence INTEGER NOT NULL REFERENCES durable_events(sequence),
    PRIMARY KEY (message_id, member_id, emoji)
) STRICT, WITHOUT ROWID;

-- Reactors of one emoji in reactor order, and emoji in order of their
-- earliest current reaction.
CREATE INDEX message_reactions_reactors
    ON message_reactions(message_id, emoji, created_at_us, member_id);
CREATE INDEX message_reactions_emoji_order
    ON message_reactions(message_id, created_at_us, emoji);

-- One row per message that has ever had a reaction: the durable-event
-- sequence of its latest change. It survives the removal of the last
-- reaction, so clients can always order copies of a message's reactions.
CREATE TABLE message_reaction_state (
    message_id TEXT PRIMARY KEY REFERENCES messages(message_id),
    sequence INTEGER NOT NULL REFERENCES durable_events(sequence)
) STRICT;

-- Idempotent reaction requests. A replay returns the original receipt,
-- including whether it changed anything, even after later changes.
CREATE TABLE reaction_requests (
    project_id TEXT NOT NULL REFERENCES project_metadata(project_id),
    actor_scope TEXT NOT NULL CHECK (length(actor_scope) > 0),
    operation TEXT NOT NULL CHECK (operation IN ('reaction.add', 'reaction.remove')),
    idempotency_key TEXT NOT NULL CHECK (
        length(idempotency_key) BETWEEN 1 AND 128
        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
    ),
    request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    emoji TEXT NOT NULL CHECK (length(CAST(emoji AS BLOB)) BETWEEN 1 AND 128),
    changed INTEGER NOT NULL CHECK (changed IN (0, 1)),
    reactions_sequence INTEGER NOT NULL CHECK (reactions_sequence >= 0),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    PRIMARY KEY (project_id, actor_scope, operation, idempotency_key)
) STRICT;

CREATE INDEX reaction_requests_by_message ON reaction_requests(message_id);
