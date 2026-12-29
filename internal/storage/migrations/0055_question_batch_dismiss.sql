-- teamup:rebuild
-- A batch can close without an answer, by withdrawal or dismissal.
CREATE TABLE question_batches_new (
    message_id TEXT PRIMARY KEY REFERENCES messages(message_id),
    answerer_member_id TEXT NOT NULL REFERENCES members(member_id),
    state TEXT NOT NULL CHECK (state IN ('open', 'answered', 'withdrawn', 'dismissed')),
    questions_json TEXT NOT NULL CHECK (json_valid(questions_json)),
    answers_json TEXT CHECK (answers_json IS NULL OR json_valid(answers_json)),
    -- The source message's accepted sequence; it never changes.
    created_sequence INTEGER NOT NULL,
    closed_sequence INTEGER,
    closed_by_member_id TEXT REFERENCES members(member_id),
    closed_at_us INTEGER CHECK (closed_at_us IS NULL OR closed_at_us >= 0),
    reply_status TEXT CHECK (reply_status IS NULL OR reply_status = 'sent'),
    reply_message_id TEXT REFERENCES messages(message_id),
    CHECK (
        (state = 'open'
            AND answers_json IS NULL AND closed_sequence IS NULL AND closed_by_member_id IS NULL
            AND closed_at_us IS NULL AND reply_status IS NULL AND reply_message_id IS NULL)
        OR (state IN ('withdrawn', 'dismissed')
            AND answers_json IS NULL AND closed_sequence IS NOT NULL AND closed_by_member_id IS NOT NULL
            AND closed_at_us IS NOT NULL AND reply_status IS NULL AND reply_message_id IS NULL)
        OR (state = 'answered'
            AND answers_json IS NOT NULL AND closed_sequence IS NOT NULL AND closed_by_member_id IS NOT NULL
            AND closed_at_us IS NOT NULL
            AND reply_status IS NOT NULL AND reply_status = 'sent' AND reply_message_id IS NOT NULL)
    )
) STRICT;
INSERT INTO question_batches_new(
    message_id, answerer_member_id, state, questions_json, answers_json, created_sequence,
    closed_sequence, closed_by_member_id, closed_at_us, reply_status, reply_message_id
)
SELECT message_id, answerer_member_id, state, questions_json, answers_json, created_sequence,
    closed_sequence, closed_by_member_id, closed_at_us, reply_status, reply_message_id
FROM question_batches;
DROP TABLE question_batches;
ALTER TABLE question_batches_new RENAME TO question_batches;

CREATE INDEX question_batches_by_answerer ON question_batches(answerer_member_id, state, created_sequence);
CREATE INDEX question_batches_by_reply_message ON question_batches(reply_message_id)
WHERE reply_message_id IS NOT NULL;

CREATE TABLE question_batch_requests_new (
    project_id TEXT NOT NULL REFERENCES project_metadata(project_id),
    actor_scope TEXT NOT NULL CHECK (length(actor_scope) > 0),
    operation TEXT NOT NULL CHECK (operation IN ('question_batch.submit', 'question_batch.withdraw', 'question_batch.dismiss')),
    idempotency_key TEXT NOT NULL CHECK (
        length(idempotency_key) BETWEEN 1 AND 128
        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
    ),
    request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    result_json TEXT NOT NULL CHECK (json_valid(result_json)),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    PRIMARY KEY (project_id, actor_scope, operation, idempotency_key)
) STRICT;

INSERT INTO question_batch_requests_new(
    project_id, actor_scope, operation, idempotency_key, request_digest_sha256, message_id, result_json, created_at_us
)
SELECT project_id, actor_scope, operation, idempotency_key, request_digest_sha256, message_id, result_json, created_at_us
FROM question_batch_requests;
DROP TABLE question_batch_requests;
ALTER TABLE question_batch_requests_new RENAME TO question_batch_requests;

CREATE INDEX question_batch_requests_by_message ON question_batch_requests(message_id);
CREATE INDEX question_batch_requests_by_age ON question_batch_requests(created_at_us);
