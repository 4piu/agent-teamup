-- teamup:rebuild
-- P5-1 R-16/R-19: room-owned identity and recipient-private channels.
-- The rebuild runner disables foreign keys before BEGIN, checks every foreign
-- key before COMMIT and restores enforcement on the pinned connection.
CREATE TABLE members_p5 (
    member_id          TEXT    PRIMARY KEY
                               CHECK (
                                   length(member_id) = 30
                                   AND substr(member_id, 1, 4) = 'mem_'
                                   AND substr(member_id, 5) NOT GLOB
                                       '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                               ),
    kind               TEXT    NOT NULL CHECK (kind IN ('human', 'agent', 'system')),
    display_name       TEXT    NOT NULL CHECK (length(display_name) > 0),
    description        TEXT,
    status             TEXT    NOT NULL CHECK (status IN ('active', 'dismissed')),
    revision           INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at_us      INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us      INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    dismissed_at_us    INTEGER,
    last_online_at_us  INTEGER,
    authority_epoch INTEGER NOT NULL DEFAULT 1 CHECK (authority_epoch >= 1),
    human_status TEXT NOT NULL DEFAULT 'available' CHECK (human_status IN ('available', 'busy', 'away')),
    human_status_automatic INTEGER NOT NULL DEFAULT 0 CHECK (human_status_automatic IN (0, 1) AND (human_status_automatic = 0 OR human_status = 'away')),
    human_status_updated_at_us INTEGER CHECK (human_status_updated_at_us IS NULL OR human_status_updated_at_us >= 0),
    avatar_seed TEXT CHECK (avatar_seed IS NULL OR (length(avatar_seed) BETWEEN 1 AND 64 AND avatar_seed NOT GLOB '*[^A-Za-z0-9_-]*')),
    CHECK (
        (status = 'active' AND dismissed_at_us IS NULL)
        OR
        (status = 'dismissed' AND dismissed_at_us IS NOT NULL
                              AND dismissed_at_us >= created_at_us)
    ),
    CHECK (last_online_at_us IS NULL OR last_online_at_us >= created_at_us),
    UNIQUE (member_id, kind)
) STRICT;

INSERT INTO members_p5(member_id,kind,display_name,description,status,revision,created_at_us,updated_at_us,dismissed_at_us,last_online_at_us,authority_epoch,human_status,human_status_automatic,human_status_updated_at_us,avatar_seed) SELECT member_id,kind,display_name,description,status,revision,created_at_us,updated_at_us,dismissed_at_us,last_online_at_us,authority_epoch,human_status,human_status_automatic,human_status_updated_at_us,avatar_seed FROM members;
DROP TABLE members;
ALTER TABLE members_p5 RENAME TO members;
CREATE UNIQUE INDEX members_one_human ON members(kind) WHERE kind='human';

-- Stable room identity. It is not an agent and has no agent/session row.
INSERT INTO members(member_id,kind,display_name,status,created_at_us,updated_at_us)
VALUES('mem_7f3n8j4q2x6r9t0v5w1y2z3a4b','system','Teamup','active',0,0);

ALTER TABLE channels ADD COLUMN kind TEXT NOT NULL DEFAULT 'room' CHECK (kind IN ('room','private_mail'));
ALTER TABLE channels ADD COLUMN private_member_id TEXT REFERENCES members(member_id);
CREATE UNIQUE INDEX channels_private_member ON channels(private_member_id) WHERE private_member_id IS NOT NULL;
