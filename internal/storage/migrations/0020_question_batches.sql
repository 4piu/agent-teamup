-- Q&A batches. One ordinary message (the source) may carry one immutable
-- batch of questions for one recipient (the answerer); the message ID is the
-- batch's identity and its sender is the asker. The batch is open until the
-- answerer submits every answer or the asker withdraws it; both are final.
CREATE TABLE question_batches (
    message_id TEXT PRIMARY KEY REFERENCES messages(message_id),
    answerer_member_id TEXT NOT NULL REFERENCES members(member_id),
    state TEXT NOT NULL CHECK (state IN ('open', 'answered', 'withdrawn')),
    questions_json TEXT NOT NULL CHECK (json_valid(questions_json)),
    answers_json TEXT CHECK (answers_json IS NULL OR json_valid(answers_json)),
    -- The source message's accepted sequence; it never changes.
    created_sequence INTEGER NOT NULL REFERENCES durable_events(sequence),
    closed_sequence INTEGER REFERENCES durable_events(sequence),
    closed_by_member_id TEXT REFERENCES members(member_id),
    closed_at_us INTEGER CHECK (closed_at_us IS NULL OR closed_at_us >= 0),
    reply_status TEXT CHECK (reply_status IS NULL OR reply_status IN ('sent', 'asker_unavailable')),
    reply_message_id TEXT REFERENCES messages(message_id),
    CHECK (
        (state = 'open'
            AND answers_json IS NULL AND closed_sequence IS NULL AND closed_by_member_id IS NULL
            AND closed_at_us IS NULL AND reply_status IS NULL AND reply_message_id IS NULL)
        OR (state = 'withdrawn'
            AND answers_json IS NULL AND closed_sequence IS NOT NULL AND closed_by_member_id IS NOT NULL
            AND closed_at_us IS NOT NULL AND reply_status IS NULL AND reply_message_id IS NULL)
        OR (state = 'answered'
            AND answers_json IS NOT NULL AND closed_sequence IS NOT NULL AND closed_by_member_id IS NOT NULL
            AND closed_at_us IS NOT NULL
            AND ((reply_status = 'sent' AND reply_message_id IS NOT NULL)
              OR (reply_status = 'asker_unavailable' AND reply_message_id IS NULL)))
    )
) STRICT;

-- An answerer's queue: open (or answered) batches, oldest first.
CREATE INDEX question_batches_by_answerer
    ON question_batches(answerer_member_id, state, created_sequence);

-- Idempotent submit and withdraw requests. A replay returns the recorded
-- result; only a request that committed its transition has a row.
CREATE TABLE question_batch_requests (
    project_id TEXT NOT NULL REFERENCES project_metadata(project_id),
    actor_scope TEXT NOT NULL CHECK (length(actor_scope) > 0),
    operation TEXT NOT NULL CHECK (operation IN ('question_batch.submit', 'question_batch.withdraw')),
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

CREATE INDEX question_batch_requests_by_message ON question_batch_requests(message_id);
