-- P0 foundations (inert until P1–P3).
--
-- Authority epochs: a member's epoch advances when its authority is cut off
-- (P1). An agent session records the epoch it was issued under. Nothing
-- authorizes against either column yet.
ALTER TABLE members ADD COLUMN authority_epoch INTEGER NOT NULL DEFAULT 1
    CHECK (authority_epoch >= 1);
ALTER TABLE logical_sessions ADD COLUMN member_epoch INTEGER
    CHECK (member_epoch IS NULL OR member_epoch >= 1);

-- Report grants: evidence-only credentials bound to one admission record
-- (an invocation, C3, or a cleanup creator, C2). A grant stores only the
-- reference; its scope is read from the immutable admission row. Several
-- grants may be valid for one admission (an admission replay adds one and
-- never retires another); all are retired when the admission's retention
-- ends. No production code issues grants in P0.
CREATE TABLE report_grants (
    grant_id        TEXT    PRIMARY KEY
                            CHECK (
                                length(grant_id) = 30
                                AND substr(grant_id, 1, 4) = 'rgr_'
                                AND substr(grant_id, 5) NOT GLOB
                                    '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                            ),
    secret_sha256   BLOB    NOT NULL UNIQUE CHECK (length(secret_sha256) = 32),
    kind            TEXT    NOT NULL CHECK (kind IN ('invocation', 'creator')),
    admission_table TEXT    NOT NULL CHECK (admission_table IN ('invocations', 'cleanup_creators')),
    admission_id    TEXT    NOT NULL CHECK (length(admission_id) > 0),
    grant_revision  INTEGER NOT NULL CHECK (grant_revision >= 1),
    issued_at_us    INTEGER NOT NULL CHECK (issued_at_us >= 0),
    retired_at_us   INTEGER CHECK (retired_at_us IS NULL OR retired_at_us >= issued_at_us),
    CHECK (
        (kind = 'invocation' AND admission_table = 'invocations')
        OR (kind = 'creator' AND admission_table = 'cleanup_creators')
    ),
    UNIQUE (admission_table, admission_id, grant_revision)
) STRICT;

CREATE INDEX report_grants_by_admission
    ON report_grants (admission_table, admission_id);
