-- Preserve the current policy while allowing a coordinator's agent attribution.
ALTER TABLE room_instructions RENAME TO room_instructions_v31;
CREATE TABLE room_instructions (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1)
        REFERENCES project_metadata(singleton) ON DELETE RESTRICT,
    instruction_text TEXT NOT NULL
        CHECK (length(CAST(instruction_text AS BLOB)) <= 65536),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    author_role TEXT NOT NULL CHECK (author_role IN ('system', 'operator', 'agent')),
    author_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
    updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= 0),
    CHECK (author_role != 'system' OR author_member_id IS NULL),
    CHECK (author_role != 'agent' OR author_member_id IS NOT NULL)
) STRICT;
INSERT INTO room_instructions SELECT * FROM room_instructions_v31;
DROP TABLE room_instructions_v31;

-- Exact retries of send-plus-ack return the original immutable receipt.
CREATE TABLE message_send_receipts (
    message_id TEXT PRIMARY KEY REFERENCES messages(message_id) ON DELETE RESTRICT,
    result_json TEXT NOT NULL CHECK (json_valid(result_json) AND json_type(result_json) = 'object')
) STRICT;
