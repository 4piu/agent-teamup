-- teamup:rebuild
-- AT-71 K1. A resolved coordinator is recorded as its own requester role, and
-- each room action names the logical session that took it.
--
-- Room actions: the session that sent a message and the session that
-- acknowledged a mailbox entry. Older rows stay null; nothing is backfilled.
ALTER TABLE messages ADD COLUMN sender_session_id TEXT REFERENCES logical_sessions(session_id);
ALTER TABLE mailbox_entries ADD COLUMN acknowledged_by_session_id TEXT REFERENCES logical_sessions(session_id);

-- The requester role CHECK is part of the table, so the table is rebuilt with
-- 'coordinator' allowed. A coordinator is an agent: it has the same member
-- scope. Every row and the sequence high-water mark are kept.
CREATE TABLE plugin_service_commands_k1 (
    creation_sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    command_id TEXT NOT NULL UNIQUE CHECK (
        length(command_id) = 30 AND substr(command_id, 1, 4) = 'cmd_'
        AND substr(command_id, 5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
    ),
    service_id TEXT NOT NULL,
    service_session_id TEXT NOT NULL,
    operation_id TEXT NOT NULL CHECK (
        length(operation_id) BETWEEN 1 AND 128 AND operation_id = lower(operation_id)
        AND operation_id NOT GLOB '*[^a-z0-9._-]*'
    ),
    operation_version INTEGER NOT NULL CHECK (operation_version >= 1),
    operation_destructive INTEGER NOT NULL CHECK (operation_destructive IN (0, 1)),
    arguments_json TEXT NOT NULL CHECK (json_valid(arguments_json) AND json_type(arguments_json) = 'object'),
    result_schema_json TEXT NOT NULL CHECK (json_valid(result_schema_json) AND json_type(result_schema_json) = 'object'),
    requester_role TEXT NOT NULL CHECK (requester_role IN ('operator', 'agent', 'coordinator')),
    requester_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
    requester_scope TEXT NOT NULL CHECK (length(requester_scope) BETWEEN 1 AND 256),
    idempotency_key TEXT NOT NULL CHECK (
        length(idempotency_key) BETWEEN 1 AND 128 AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
    ),
    request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
    correlation_id TEXT CHECK (correlation_id IS NULL OR length(correlation_id) BETWEEN 1 AND 256),
    state TEXT NOT NULL CHECK (state IN (
        'accepted', 'dispatched', 'cancelling', 'succeeded', 'failed',
        'outcome_unknown', 'cancelled', 'forced'
    )),
    request_outcome TEXT GENERATED ALWAYS AS (
        CASE WHEN state IN ('succeeded', 'failed', 'cancelled', 'forced') THEN state END
    ) STORED,
    effect_epoch INTEGER NOT NULL DEFAULT 1 CHECK (effect_epoch BETWEEN 1 AND 9007199254740991),
    effect_cutoff_reason TEXT CHECK (
        effect_cutoff_reason IS NULL OR (
            length(effect_cutoff_reason) BETWEEN 1 AND 64
            AND effect_cutoff_reason = lower(effect_cutoff_reason)
            AND effect_cutoff_reason NOT GLOB '*[^a-z0-9._-]*'
        )
    ),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    dispatched_at_us INTEGER,
    terminal_at_us INTEGER,
    terminal_code TEXT CHECK (terminal_code IS NULL OR (
        length(terminal_code) BETWEEN 1 AND 64 AND terminal_code = lower(terminal_code)
        AND terminal_code NOT GLOB '*[^a-z0-9._-]*'
    )),
    terminal_summary TEXT CHECK (terminal_summary IS NULL OR length(terminal_summary) BETWEEN 1 AND 1024),
    result_json TEXT CHECK (result_json IS NULL OR (json_valid(result_json) AND json_type(result_json) = 'object')),
    reporting_session_id TEXT,
    FOREIGN KEY (service_session_id, service_id)
        REFERENCES plugin_service_sessions(session_id, service_id) ON DELETE RESTRICT,
    FOREIGN KEY (service_id) REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
    FOREIGN KEY (reporting_session_id, service_id)
        REFERENCES plugin_service_sessions(session_id, service_id) ON DELETE RESTRICT,
    UNIQUE (requester_scope, idempotency_key),
    CHECK (
        (requester_role IN ('agent', 'coordinator') AND requester_member_id IS NOT NULL
            AND requester_scope = 'member:' || requester_member_id)
        OR (requester_role = 'operator' AND requester_scope = 'operator')
    ),
    CHECK (dispatched_at_us IS NULL OR dispatched_at_us BETWEEN created_at_us AND updated_at_us),
    CHECK (terminal_at_us IS NULL OR (
        terminal_at_us BETWEEN created_at_us AND updated_at_us
        AND (dispatched_at_us IS NULL OR terminal_at_us >= dispatched_at_us)
    )),
    CHECK ((effect_epoch = 1 AND effect_cutoff_reason IS NULL)
        OR (effect_epoch > 1 AND effect_cutoff_reason IS NOT NULL)),
    CHECK (
        (state = 'accepted' AND dispatched_at_us IS NULL AND terminal_at_us IS NULL
            AND terminal_code IS NULL AND terminal_summary IS NULL
            AND result_json IS NULL AND reporting_session_id IS NULL
            AND effect_cutoff_reason IS NULL)
        OR (state = 'dispatched' AND dispatched_at_us IS NOT NULL AND terminal_at_us IS NULL
            AND terminal_code IS NULL AND terminal_summary IS NULL
            AND result_json IS NULL AND reporting_session_id IS NULL)
        OR (state = 'cancelling' AND dispatched_at_us IS NOT NULL AND terminal_at_us IS NULL
            AND terminal_code IS NULL AND terminal_summary IS NULL
            AND result_json IS NULL AND reporting_session_id IS NULL
            AND effect_cutoff_reason IS NOT NULL)
        OR (state = 'cancelled' AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL AND result_json IS NULL
            AND ((dispatched_at_us IS NULL AND reporting_session_id IS NULL)
                OR (dispatched_at_us IS NOT NULL AND effect_cutoff_reason IS NOT NULL
                    AND reporting_session_id IS NOT NULL)))
        OR (state = 'forced' AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL
            AND result_json IS NULL AND reporting_session_id IS NULL
            AND effect_cutoff_reason IS NOT NULL)
        OR (state = 'outcome_unknown' AND dispatched_at_us IS NOT NULL AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL
            AND result_json IS NULL AND reporting_session_id IS NULL)
        OR (state = 'failed' AND dispatched_at_us IS NOT NULL AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL
            AND result_json IS NULL AND reporting_session_id IS NOT NULL)
        OR (state = 'succeeded' AND dispatched_at_us IS NOT NULL AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL
            AND result_json IS NOT NULL AND reporting_session_id IS NOT NULL)
    )
) STRICT;

INSERT INTO plugin_service_commands_k1 (
    creation_sequence, command_id, service_id, service_session_id, operation_id,
    operation_version, operation_destructive, arguments_json, result_schema_json,
    requester_role, requester_member_id, requester_scope, idempotency_key,
    request_digest_sha256, correlation_id, state, effect_epoch, effect_cutoff_reason,
    revision, created_at_us, updated_at_us, dispatched_at_us, terminal_at_us,
    terminal_code, terminal_summary, result_json, reporting_session_id
) SELECT creation_sequence, command_id, service_id, service_session_id, operation_id,
    operation_version, operation_destructive, arguments_json, result_schema_json,
    requester_role, requester_member_id, requester_scope, idempotency_key,
    request_digest_sha256, correlation_id, state, effect_epoch, effect_cutoff_reason,
    revision, created_at_us, updated_at_us, dispatched_at_us, terminal_at_us,
    terminal_code, terminal_summary, result_json, reporting_session_id
FROM plugin_service_commands;

INSERT INTO sqlite_sequence(name, seq)
SELECT 'plugin_service_commands_k1', seq FROM sqlite_sequence
WHERE name = 'plugin_service_commands'
    AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'plugin_service_commands_k1');
UPDATE sqlite_sequence SET seq = max(seq, coalesce(
    (SELECT seq FROM sqlite_sequence WHERE name = 'plugin_service_commands'), 0
)) WHERE name = 'plugin_service_commands_k1';

DROP TABLE plugin_service_commands;
ALTER TABLE plugin_service_commands_k1 RENAME TO plugin_service_commands;
CREATE INDEX plugin_service_commands_claim ON plugin_service_commands (service_session_id, state, creation_sequence);
CREATE INDEX plugin_service_commands_service_state ON plugin_service_commands (service_id, state, creation_sequence);
CREATE INDEX plugin_service_commands_requester ON plugin_service_commands (requester_scope, creation_sequence);

CREATE TRIGGER service_command_final_outcome_immutable
BEFORE UPDATE ON plugin_service_commands
WHEN OLD.request_outcome IS NOT NULL AND (
    NEW.state IS NOT OLD.state OR NEW.dispatched_at_us IS NOT OLD.dispatched_at_us
    OR NEW.terminal_at_us IS NOT OLD.terminal_at_us
    OR NEW.terminal_code IS NOT OLD.terminal_code OR NEW.terminal_summary IS NOT OLD.terminal_summary
    OR NEW.result_json IS NOT OLD.result_json OR NEW.reporting_session_id IS NOT OLD.reporting_session_id
)
BEGIN
    SELECT RAISE(ABORT, 'service command final outcome is immutable');
END;

-- A reason is a cutoff category, not a decision identity. Distinct decisions
-- may advance the epoch with the same reason. Admission's durable decision key
-- owns replay idempotency; this trigger enforces one-step monotonic changes and
-- prevents clearing a cutoff, without inventing a one-cutoff-per-kind limit.
CREATE TRIGGER service_command_effect_cutoff_monotonic
BEFORE UPDATE ON plugin_service_commands
WHEN NEW.effect_epoch < OLD.effect_epoch
    OR (NEW.effect_cutoff_reason IS NOT OLD.effect_cutoff_reason
        AND NEW.effect_epoch != OLD.effect_epoch + 1)
    OR (NEW.effect_epoch != OLD.effect_epoch AND NEW.effect_epoch != OLD.effect_epoch + 1)
    OR (OLD.effect_cutoff_reason IS NOT NULL AND NEW.effect_cutoff_reason IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'service command effect cutoff cannot be reset or replayed');
END;
