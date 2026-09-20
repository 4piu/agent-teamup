-- Durable, single-dispatch commands for one exact service activation. Command
-- idempotency is kept on the command row because the core idempotency table is
-- intentionally specialized for messages and deliveries.
CREATE TABLE plugin_service_commands (
    creation_sequence      INTEGER PRIMARY KEY AUTOINCREMENT,
    command_id             TEXT    NOT NULL UNIQUE
                                    CHECK (
                                        length(command_id) = 30
                                        AND substr(command_id, 1, 4) = 'cmd_'
                                        AND substr(command_id, 5) NOT GLOB
                                            '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                    ),
    service_id             TEXT    NOT NULL,
    service_session_id     TEXT    NOT NULL,
    operation_id           TEXT    NOT NULL
                                    CHECK (
                                        length(operation_id) BETWEEN 1 AND 128
                                        AND operation_id = lower(operation_id)
                                        AND operation_id NOT GLOB '*[^a-z0-9._-]*'
                                    ),
    operation_version      INTEGER NOT NULL CHECK (operation_version >= 1),
    operation_destructive  INTEGER NOT NULL CHECK (operation_destructive IN (0, 1)),
    arguments_json         TEXT    NOT NULL
                                    CHECK (json_valid(arguments_json)
                                           AND json_type(arguments_json) = 'object'),
    result_schema_json     TEXT    NOT NULL
                                    CHECK (json_valid(result_schema_json)
                                           AND json_type(result_schema_json) = 'object'),
    requester_role         TEXT    NOT NULL CHECK (requester_role IN ('operator', 'agent')),
    requester_member_id    TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    requester_scope        TEXT    NOT NULL CHECK (length(requester_scope) BETWEEN 1 AND 256),
    idempotency_key        TEXT    NOT NULL
                                    CHECK (
                                        length(idempotency_key) BETWEEN 1 AND 128
                                        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
                                    ),
    request_digest_sha256  BLOB    NOT NULL CHECK (length(request_digest_sha256) = 32),
    correlation_id         TEXT    CHECK (
                                        correlation_id IS NULL
                                        OR length(correlation_id) BETWEEN 1 AND 256
                                    ),
    state                  TEXT    NOT NULL
                                    CHECK (state IN (
                                        'accepted', 'dispatched', 'succeeded',
                                        'failed', 'outcome_unknown', 'cancelled'
                                    )),
    revision               INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at_us          INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us          INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    dispatched_at_us       INTEGER,
    terminal_at_us         INTEGER,
    terminal_code          TEXT    CHECK (
                                        terminal_code IS NULL
                                        OR (length(terminal_code) BETWEEN 1 AND 64
                                            AND terminal_code = lower(terminal_code)
                                            AND terminal_code NOT GLOB '*[^a-z0-9._-]*')
                                    ),
    terminal_summary       TEXT    CHECK (
                                        terminal_summary IS NULL
                                        OR length(terminal_summary) BETWEEN 1 AND 1024
                                    ),
    result_json            TEXT    CHECK (
                                        result_json IS NULL
                                        OR (json_valid(result_json)
                                            AND json_type(result_json) = 'object')
                                    ),
    reporting_session_id   TEXT,
    FOREIGN KEY (service_session_id, service_id)
        REFERENCES plugin_service_sessions(session_id, service_id)
        ON DELETE RESTRICT,
    FOREIGN KEY (service_id)
        REFERENCES plugin_enablements(service_id)
        ON DELETE RESTRICT,
    FOREIGN KEY (reporting_session_id, service_id)
        REFERENCES plugin_service_sessions(session_id, service_id)
        ON DELETE RESTRICT,
    UNIQUE (requester_scope, idempotency_key),
    CHECK (
        (requester_role = 'agent'
            AND requester_member_id IS NOT NULL
            AND requester_scope = 'member:' || requester_member_id)
        OR
        (requester_role = 'operator' AND requester_scope = 'operator')
    ),
    CHECK (dispatched_at_us IS NULL
           OR dispatched_at_us BETWEEN created_at_us AND updated_at_us),
    CHECK (terminal_at_us IS NULL
           OR (terminal_at_us BETWEEN created_at_us AND updated_at_us
               AND (dispatched_at_us IS NULL OR terminal_at_us >= dispatched_at_us))),
    CHECK (
        (state = 'accepted'
            AND dispatched_at_us IS NULL
            AND terminal_at_us IS NULL
            AND terminal_code IS NULL
            AND terminal_summary IS NULL
            AND result_json IS NULL
            AND reporting_session_id IS NULL)
        OR
        (state = 'dispatched'
            AND dispatched_at_us IS NOT NULL
            AND terminal_at_us IS NULL
            AND terminal_code IS NULL
            AND terminal_summary IS NULL
            AND result_json IS NULL
            AND reporting_session_id IS NULL)
        OR
        (state = 'cancelled'
            AND dispatched_at_us IS NULL
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL
            AND result_json IS NULL
            AND reporting_session_id IS NULL)
        OR
        (state = 'outcome_unknown'
            AND dispatched_at_us IS NOT NULL
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL
            AND result_json IS NULL
            AND reporting_session_id IS NULL)
        OR
        (state = 'failed'
            AND dispatched_at_us IS NOT NULL
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL
            AND result_json IS NULL
            AND reporting_session_id IS NOT NULL)
        OR
        (state = 'succeeded'
            AND dispatched_at_us IS NOT NULL
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL
            AND result_json IS NOT NULL
            AND reporting_session_id IS NOT NULL)
    )
) STRICT;

CREATE INDEX plugin_service_commands_claim
    ON plugin_service_commands (service_session_id, state, creation_sequence);

CREATE INDEX plugin_service_commands_service_state
    ON plugin_service_commands (service_id, state, creation_sequence);

CREATE INDEX plugin_service_commands_requester
    ON plugin_service_commands (requester_scope, creation_sequence);
