-- P2 configuration layer. Room and channel instruction bodies live in files
-- under .teamup/config/instructions/; the database keeps each instruction's
-- ordered revision and the digest of the body it last saw. A member's avatar
-- seed is a member detail; absent means the member ID is the seed. The room
-- policy table goes: allow_dismissed_rejoin is a key of settings.json.

ALTER TABLE members ADD COLUMN avatar_seed TEXT
    CHECK (avatar_seed IS NULL OR (length(avatar_seed) BETWEEN 1 AND 64
                                   AND avatar_seed NOT GLOB '*[^A-Za-z0-9_-]*'));

ALTER TABLE room_instructions RENAME TO room_instructions_v33;
CREATE TABLE room_instructions (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1)
        REFERENCES project_metadata(singleton) ON DELETE RESTRICT,
    instruction_digest TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision >= 1),
    author_role TEXT NOT NULL CHECK (author_role IN ('system', 'operator', 'agent')),
    author_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
    updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= 0),
    CHECK (author_role != 'system' OR author_member_id IS NULL),
    CHECK (author_role != 'agent' OR author_member_id IS NOT NULL)
) STRICT;
INSERT INTO room_instructions
SELECT singleton, '', revision, author_role, author_member_id, updated_at_us FROM room_instructions_v33;
DROP TABLE room_instructions_v33;

ALTER TABLE channel_instructions RENAME TO channel_instructions_v33;
CREATE TABLE channel_instructions (
    channel_id        TEXT    PRIMARY KEY
                              REFERENCES channels(channel_id) ON DELETE RESTRICT,
    instruction_digest TEXT   NOT NULL,
    revision         INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    author_role      TEXT    NOT NULL CHECK (author_role IN ('operator', 'agent')),
    author_member_id TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    updated_at_us    INTEGER NOT NULL CHECK (updated_at_us >= 0),
    CHECK (author_role = 'operator' OR author_member_id IS NOT NULL)
) STRICT;
INSERT INTO channel_instructions
SELECT channel_id, '', revision, author_role, author_member_id, updated_at_us FROM channel_instructions_v33;
DROP TABLE channel_instructions_v33;

DROP TABLE room_settings;
