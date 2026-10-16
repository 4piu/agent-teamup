-- Current room policy only. Existing rooms remain uninitialized: no backfill.
CREATE TABLE room_instructions (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1)
        REFERENCES project_metadata(singleton) ON DELETE RESTRICT,
    instruction_text TEXT NOT NULL
        CHECK (length(CAST(instruction_text AS BLOB)) <= 65536),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    author_role TEXT NOT NULL CHECK (author_role IN ('system', 'operator')),
    author_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
    updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= 0),
    CHECK (author_role != 'system' OR author_member_id IS NULL)
) STRICT;
