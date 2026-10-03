-- Initial core-alpha SQLite schema.
--
-- This migration intentionally excludes services/plugins, Web UI state,
-- session-manager state, bridges, provider-native state, and text search.
--
-- The migration runner, not this file, MUST:
--   * enable and verify PRAGMA foreign_keys = ON before opening the migration
--     transaction;
--   * execute this whole file in one transaction; and
--   * insert migration 1 and its build-time SHA-256 checksum into
--     schema_migrations in that same transaction after this file succeeds.
-- The storage runner configures foreign keys on every connection, WAL with
-- FULL synchronous durability, a bounded busy timeout, and immediate writes.

CREATE TABLE schema_migrations (
    migration_number INTEGER PRIMARY KEY,
    migration_name   TEXT    NOT NULL,
    checksum_sha256  BLOB    NOT NULL CHECK (length(checksum_sha256) = 32),
    applied_at_us    INTEGER NOT NULL CHECK (applied_at_us >= 0),
    CHECK (migration_number > 0),
    UNIQUE (migration_name)
) STRICT;

-- One database is authoritative for exactly one project. Application bootstrap
-- inserts singleton = 1 and refuses a different project_id thereafter.
CREATE TABLE project_metadata (
    singleton      INTEGER PRIMARY KEY CHECK (singleton = 1),
    project_id     TEXT    NOT NULL UNIQUE
                          CHECK (
                              length(project_id) = 30
                              AND substr(project_id, 1, 4) = 'prj_'
                              AND substr(project_id, 5) NOT GLOB
                                  '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                          ),
    created_at_us  INTEGER NOT NULL CHECK (created_at_us >= 0)
) STRICT;

CREATE TABLE members (
    member_id          TEXT    PRIMARY KEY
                               CHECK (
                                   length(member_id) = 30
                                   AND substr(member_id, 1, 4) = 'mem_'
                                   AND substr(member_id, 5) NOT GLOB
                                       '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                               ),
    kind               TEXT    NOT NULL CHECK (kind IN ('human', 'agent')),
    display_name       TEXT    NOT NULL CHECK (length(display_name) > 0),
    description        TEXT,
    status             TEXT    NOT NULL CHECK (status IN ('active', 'dismissed')),
    revision           INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at_us      INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us      INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    dismissed_at_us    INTEGER,
    last_online_at_us  INTEGER,
    CHECK (
        (status = 'active' AND dismissed_at_us IS NULL)
        OR
        (status = 'dismissed' AND dismissed_at_us IS NOT NULL
                              AND dismissed_at_us >= created_at_us)
    ),
    CHECK (last_online_at_us IS NULL OR last_online_at_us >= created_at_us),
    UNIQUE (member_id, kind)
) STRICT;

-- V1 has one stable human member. Existence is established by project
-- bootstrap; this partial unique index prevents a second one.
CREATE UNIQUE INDEX members_one_human
    ON members (kind)
    WHERE kind = 'human';

-- Session handles and their SHA-256 lookup digests are memory-only. These rows
-- store session identity/state needed for transactional agent fencing and
-- delivery attribution. Startup invalidates every active row and clears every
-- agent_members.current_session_id before accepting requests.
CREATE TABLE logical_sessions (
    session_id          TEXT    PRIMARY KEY
                                CHECK (
                                    length(session_id) = 30
                                    AND substr(session_id, 1, 4) = 'ses_'
                                    AND substr(session_id, 5) NOT GLOB
                                        '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                ),
    server_instance_id  TEXT    NOT NULL CHECK (length(server_instance_id) > 0),
    role                TEXT    NOT NULL CHECK (role IN ('operator', 'agent')),
    acting_member_id    TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    adapter_id          TEXT,
    adapter_version     TEXT,
    status              TEXT    NOT NULL
                                CHECK (status IN ('active', 'closed', 'expired', 'revoked')),
    issued_at_us        INTEGER NOT NULL CHECK (issued_at_us >= 0),
    last_renewed_at_us  INTEGER NOT NULL CHECK (last_renewed_at_us >= issued_at_us),
    expires_at_us       INTEGER NOT NULL CHECK (expires_at_us >= last_renewed_at_us),
    closed_at_us        INTEGER,
    close_code          TEXT,
    CHECK (
        (role = 'operator' AND adapter_id IS NULL AND adapter_version IS NULL)
        OR
        (role = 'agent' AND acting_member_id IS NOT NULL
                        AND adapter_id IS NOT NULL
                        AND length(adapter_id) > 0
                        AND adapter_version IS NOT NULL
                        AND length(adapter_version) > 0)
    ),
    CHECK (
        (status = 'active' AND closed_at_us IS NULL AND close_code IS NULL)
        OR
        (status <> 'active' AND closed_at_us IS NOT NULL
                            AND closed_at_us >= issued_at_us
                            AND close_code IS NOT NULL
                            AND length(close_code) > 0)
    ),
    UNIQUE (session_id, acting_member_id)
) STRICT;

CREATE INDEX logical_sessions_active_expiry
    ON logical_sessions (expires_at_us)
    WHERE status = 'active';

-- Agent-only data is split from members so deliveries can have an FK-enforced
-- agent recipient and connector-subject uniqueness can be authoritative.
CREATE TABLE agent_members (
    member_id                 TEXT PRIMARY KEY,
    member_kind               TEXT NOT NULL DEFAULT 'agent' CHECK (member_kind = 'agent'),
    connector_namespace      TEXT NOT NULL CHECK (length(connector_namespace) > 0),
    connector_subject_value  TEXT NOT NULL CHECK (length(connector_subject_value) > 0),
    profile                   TEXT NOT NULL DEFAULT 'worker'
                                   CHECK (profile IN ('worker', 'coordinator')),
    current_session_id        TEXT UNIQUE,
    FOREIGN KEY (member_id, member_kind)
        REFERENCES members(member_id, kind)
        ON DELETE RESTRICT,
    FOREIGN KEY (current_session_id, member_id)
        REFERENCES logical_sessions(session_id, acting_member_id)
        ON DELETE RESTRICT,
    UNIQUE (connector_namespace, connector_subject_value)
) STRICT;

-- Managed controllers can pause native delivery without dismissing the room
-- member. Keep released rows to fence stale Pause/Resume retries across cycles.
CREATE TABLE managed_delivery_fences (
    member_id       TEXT PRIMARY KEY REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    state           TEXT NOT NULL CHECK (state IN ('fenced', 'released')),
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    pause_generation INTEGER NOT NULL DEFAULT 0 CHECK (pause_generation >= 0),
    operation_token TEXT NOT NULL CHECK (length(operation_token) BETWEEN 1 AND 128
                        AND operation_token NOT GLOB '*[^A-Za-z0-9._~-]*'),
    updated_at_us   INTEGER NOT NULL CHECK (updated_at_us >= 0)
) STRICT;

-- Transactional-code invariant: setting current_session_id MUST atomically
-- verify that the referenced session is active, role='agent', and acts as this
-- same member. Every later agent mutation/start/finish MUST compare the
-- authenticated session ID with this pointer in its write predicate.

CREATE TABLE channels (
    channel_id       TEXT    PRIMARY KEY
                             CHECK (
                                 length(channel_id) = 30
                                 AND substr(channel_id, 1, 4) = 'chn_'
                                 AND substr(channel_id, 5) NOT GLOB
                                     '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                             ),
    name             TEXT    NOT NULL CHECK (length(name) > 0),
    description      TEXT,
    is_global        INTEGER NOT NULL DEFAULT 0 CHECK (is_global IN (0, 1)),
    status           TEXT    NOT NULL DEFAULT 'active'
                             CHECK (status IN ('active', 'archived')),
    revision         INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at_us    INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us    INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    archived_at_us   INTEGER,
    CHECK (
        (is_global = 1 AND name = 'global' AND status = 'active'
                       AND archived_at_us IS NULL)
        OR
        (is_global = 0 AND name <> 'global'
                       AND (
                           (status = 'active' AND archived_at_us IS NULL)
                           OR
                           (status = 'archived' AND archived_at_us IS NOT NULL
                                                AND archived_at_us >= created_at_us)
                       ))
    )
) STRICT;

-- Project bootstrap creates exactly one global row; SQL prevents a second.
CREATE UNIQUE INDEX channels_one_global
    ON channels (is_global)
    WHERE is_global = 1;

CREATE TABLE channel_cohort_members (
    channel_id          TEXT    NOT NULL
                                REFERENCES channels(channel_id) ON DELETE RESTRICT,
    member_id           TEXT    NOT NULL
                                REFERENCES members(member_id) ON DELETE RESTRICT,
    added_at_us         INTEGER NOT NULL CHECK (added_at_us >= 0),
    added_by_member_id  TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    PRIMARY KEY (channel_id, member_id)
) STRICT, WITHOUT ROWID;

CREATE INDEX channel_cohort_members_by_member
    ON channel_cohort_members (member_id, channel_id);

-- Transactional-code invariants:
--   * a newly registered agent is added to global in the bootstrap transaction;
--   * dismissal removes all active cohort rows in the dismissal transaction;
--   * archived channels reject cohort changes even though retained rows remain.

-- Only the current instruction is stored. Durable events preserve update facts;
-- this table is not an instruction-history ledger.
CREATE TABLE channel_instructions (
    channel_id        TEXT    PRIMARY KEY
                              REFERENCES channels(channel_id) ON DELETE RESTRICT,
    instruction_text TEXT    NOT NULL,
    revision         INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    author_role      TEXT    NOT NULL CHECK (author_role IN ('operator', 'agent')),
    author_member_id TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    updated_at_us    INTEGER NOT NULL CHECK (updated_at_us >= 0),
    CHECK (author_role = 'operator' OR author_member_id IS NOT NULL)
) STRICT;

-- Project-sequenced durable change feed. The authoritative resource mutation
-- and its event row(s) MUST commit in the same write transaction. AUTOINCREMENT
-- prevents reuse of a deleted high-water mark if compaction is added later.
CREATE TABLE durable_events (
    sequence             INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id             TEXT    NOT NULL UNIQUE
                                 CHECK (
                                     length(event_id) = 30
                                     AND substr(event_id, 1, 4) = 'evt_'
                                     AND substr(event_id, 5) NOT GLOB
                                         '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                 ),
    event_type           TEXT    NOT NULL CHECK (length(event_type) > 0),
    schema_version       INTEGER NOT NULL CHECK (schema_version > 0),
    committed_at_us      INTEGER NOT NULL CHECK (committed_at_us >= 0),
    actor_role           TEXT    NOT NULL CHECK (actor_role IN ('operator', 'agent', 'system', 'service')),
    actor_member_id      TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    actor_service_id     TEXT    CHECK (actor_service_id IS NULL OR (
                                length(actor_service_id) = 30
                                AND substr(actor_service_id, 1, 4) = 'svc_'
                                AND substr(actor_service_id, 5) NOT GLOB
                                    '*[^0123456789abcdefghjkmnpqrstvwxyz]*')),
    affected_entity_type TEXT    NOT NULL CHECK (length(affected_entity_type) > 0),
    affected_entity_id   TEXT    NOT NULL CHECK (length(affected_entity_id) > 0),
    affected_revision    INTEGER CHECK (affected_revision IS NULL OR affected_revision >= 1),
    operation            TEXT,
    idempotency_key      TEXT,
    correlation_id       TEXT,
    payload_json         TEXT    NOT NULL DEFAULT '{}'
                                 CHECK (json_valid(payload_json)
                                        AND json_type(payload_json) = 'object'),
    CHECK (
        (actor_role = 'system' AND actor_member_id IS NULL AND actor_service_id IS NULL)
        OR (actor_role = 'operator' AND actor_service_id IS NULL)
        OR (actor_role = 'agent' AND actor_member_id IS NOT NULL AND actor_service_id IS NULL)
        OR (actor_role = 'service' AND actor_member_id IS NULL AND actor_service_id IS NOT NULL)
    ),
    CHECK (idempotency_key IS NULL OR
           (length(idempotency_key) BETWEEN 1 AND 128
            AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'))
) STRICT;

CREATE INDEX durable_events_by_type_sequence
    ON durable_events (event_type, sequence);

CREATE TABLE messages (
    message_id               TEXT    PRIMARY KEY
                                     CHECK (
                                         length(message_id) = 30
                                         AND substr(message_id, 1, 4) = 'msg_'
                                         AND substr(message_id, 5) NOT GLOB
                                             '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                     ),
    accepted_sequence        INTEGER NOT NULL UNIQUE
                                     REFERENCES durable_events(sequence) ON DELETE RESTRICT,
    sender_member_id         TEXT    NOT NULL
                                     REFERENCES members(member_id) ON DELETE RESTRICT,
    channel_id               TEXT    NOT NULL
                                     REFERENCES channels(channel_id) ON DELETE RESTRICT,
    content_format           TEXT    NOT NULL
                                     CHECK (content_format IN ('text/plain', 'text/markdown')),
    content_text             TEXT    NOT NULL,
    priority                 TEXT    NOT NULL
                                     CHECK (priority IN ('normal', 'priority')),
    reply_to_message_id      TEXT    REFERENCES messages(message_id) ON DELETE RESTRICT,
    selector_provenance_json TEXT    CHECK (
                                         selector_provenance_json IS NULL
                                         OR (json_valid(selector_provenance_json)
                                             AND json_type(selector_provenance_json) = 'object')
                                     ),
    correlation_id           TEXT,
    created_at_us            INTEGER NOT NULL CHECK (created_at_us >= 0),
    CHECK (reply_to_message_id IS NULL OR reply_to_message_id <> message_id)
) STRICT;

CREATE INDEX messages_by_channel_sequence
    ON messages (channel_id, accepted_sequence);

CREATE INDEX messages_by_sender_sequence
    ON messages (sender_member_id, accepted_sequence);

CREATE INDEX messages_by_reply
    ON messages (reply_to_message_id)
    WHERE reply_to_message_id IS NOT NULL;

-- Message fields and recipient rows are immutable after admission. This is an
-- application/repository invariant in core alpha; ordinary UPDATE/DELETE SQL is
-- not exposed through the public API and no trigger is introduced here.
CREATE TABLE message_recipients (
    message_id           TEXT NOT NULL
                              REFERENCES messages(message_id) ON DELETE RESTRICT,
    recipient_member_id  TEXT NOT NULL
                              REFERENCES members(member_id) ON DELETE RESTRICT,
    PRIMARY KEY (message_id, recipient_member_id)
) STRICT, WITHOUT ROWID;

CREATE INDEX message_recipients_inbox
    ON message_recipients (recipient_member_id, message_id);

-- One monotonically advanced cursor per member. The application updates it as
-- max(existing, requested) and validates that the requested project sequence is
-- not beyond the current durable-event watermark.
CREATE TABLE inbox_cursors (
    member_id      TEXT    PRIMARY KEY
                           REFERENCES members(member_id) ON DELETE RESTRICT,
    through_sequence INTEGER NOT NULL DEFAULT 0 CHECK (through_sequence >= 0),
    updated_at_us  INTEGER NOT NULL CHECK (updated_at_us >= 0)
) STRICT;

CREATE TABLE deliveries (
    delivery_id             TEXT    PRIMARY KEY
                                    CHECK (
                                        length(delivery_id) = 30
                                        AND substr(delivery_id, 1, 4) = 'del_'
                                        AND substr(delivery_id, 5) NOT GLOB
                                            '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                    ),
    message_id              TEXT    NOT NULL,
    recipient_member_id     TEXT    NOT NULL
                                    REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    predecessor_delivery_id TEXT,
    priority TEXT NOT NULL DEFAULT 'normal' CHECK (priority IN ('normal','priority')),
    state                   TEXT    NOT NULL
                                    CHECK (state IN (
                                        'pending', 'executing', 'succeeded',
                                        'failed', 'outcome_unknown', 'cancelled'
                                    )),
    dispatch_mode           TEXT NOT NULL DEFAULT 'deferred' CHECK (dispatch_mode IN ('live','deferred')),
    pending_reason_json     TEXT CHECK (pending_reason_json IS NULL OR json_valid(pending_reason_json)),
    pending_priority_result_json TEXT CHECK (pending_priority_result_json IS NULL OR json_valid(pending_priority_result_json)),
    current_input_id        TEXT,
    revision                INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    executing_session_id    TEXT    REFERENCES logical_sessions(session_id)
                                    ON DELETE RESTRICT,
    created_at_us           INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us           INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    started_at_us           INTEGER,
    terminal_at_us          INTEGER,
    terminal_code           TEXT,
    terminal_summary        TEXT,
    result_json             TEXT    CHECK (
                                        result_json IS NULL
                                        OR (json_valid(result_json)
                                            AND json_type(result_json) = 'object')
                                    ),
    FOREIGN KEY (message_id, recipient_member_id)
        REFERENCES message_recipients(message_id, recipient_member_id)
        ON DELETE RESTRICT,
    FOREIGN KEY (predecessor_delivery_id, message_id, recipient_member_id)
        REFERENCES deliveries(delivery_id, message_id, recipient_member_id)
        ON DELETE RESTRICT,
    UNIQUE (delivery_id, message_id, recipient_member_id),
    UNIQUE (predecessor_delivery_id),
    CHECK (predecessor_delivery_id IS NULL OR predecessor_delivery_id <> delivery_id),
    CHECK (
        (started_at_us IS NULL AND executing_session_id IS NULL)
        OR
        (started_at_us IS NOT NULL AND executing_session_id IS NOT NULL
                                   AND started_at_us >= created_at_us)
    ),
    CHECK (
        (state = 'pending'
            AND started_at_us IS NULL
            AND terminal_at_us IS NULL
            AND terminal_code IS NULL
            AND terminal_summary IS NULL
            AND result_json IS NULL)
        OR
        (state = 'executing'
            AND started_at_us IS NOT NULL
            AND terminal_at_us IS NULL
            AND terminal_code IS NULL
            AND terminal_summary IS NULL
            AND result_json IS NULL)
        OR
        (state = 'cancelled'
            AND started_at_us IS NULL
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL
            AND result_json IS NULL)
        OR
        (state = 'failed'
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL)
        OR
        (state IN ('succeeded', 'outcome_unknown')
            AND started_at_us IS NOT NULL
            AND terminal_at_us IS NOT NULL
            AND terminal_code IS NOT NULL
            AND terminal_summary IS NOT NULL)
    ),
    CHECK (terminal_at_us IS NULL OR terminal_at_us >= created_at_us),
    CHECK (terminal_code IS NULL OR length(terminal_code) > 0)
) STRICT;

-- SQLite treats NULLs as distinct, so this partial index provides the one
-- initial delivery for each addressed online agent. UNIQUE predecessor above
-- provides at most one successor for each failed delivery.
CREATE UNIQUE INDEX deliveries_one_initial
    ON deliveries (message_id, recipient_member_id)
    WHERE predecessor_delivery_id IS NULL;

CREATE INDEX deliveries_pending_by_recipient
    ON deliveries (recipient_member_id, created_at_us)
    WHERE state = 'pending';

CREATE INDEX deliveries_latest_chain_lookup
    ON deliveries (message_id, recipient_member_id, created_at_us, delivery_id);

CREATE TABLE delivery_inputs (
    input_id TEXT PRIMARY KEY,
    recipient_member_id TEXT NOT NULL REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    owner_session_id TEXT NOT NULL REFERENCES logical_sessions(session_id) ON DELETE RESTRICT,
    kind TEXT CHECK (kind IN ('live','backlog')),
    priority TEXT CHECK (priority IN ('normal','priority')),
    state TEXT NOT NULL CHECK (state IN ('executing','finished','consumed')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    delivery_count INTEGER CHECK (delivery_count > 0),
    pause_generation INTEGER CHECK (pause_generation >= 0),
    native_support_json TEXT CHECK (native_support_json IS NULL OR json_valid(native_support_json)),
    created_at_us INTEGER,
    original_assertion_json TEXT CHECK (original_assertion_json IS NULL OR json_valid(original_assertion_json)),
    receipt_json TEXT CHECK (receipt_json IS NULL OR json_valid(receipt_json)),
    CHECK ((state='consumed' AND kind IS NULL AND priority IS NULL AND delivery_count IS NULL AND pause_generation IS NULL AND created_at_us IS NULL AND original_assertion_json IS NULL AND receipt_json IS NULL)
      OR (state<>'consumed' AND kind IS NOT NULL AND priority IS NOT NULL AND delivery_count IS NOT NULL AND pause_generation IS NOT NULL AND created_at_us IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX delivery_inputs_one_unfinished ON delivery_inputs(recipient_member_id) WHERE state = 'executing';
CREATE TABLE delivery_input_deliveries (
    input_id TEXT NOT NULL REFERENCES delivery_inputs(input_id) ON DELETE RESTRICT,
    input_index INTEGER NOT NULL CHECK (input_index > 0),
    delivery_id TEXT NOT NULL REFERENCES deliveries(delivery_id) ON DELETE RESTRICT,
    PRIMARY KEY(input_id,input_index), UNIQUE(input_id,delivery_id)
) STRICT;
CREATE INDEX delivery_input_deliveries_by_delivery ON delivery_input_deliveries(delivery_id,input_id);
CREATE TABLE delivery_input_start_keys (
    owner_session_id TEXT NOT NULL REFERENCES logical_sessions(session_id) ON DELETE RESTRICT,
    idempotency_key TEXT NOT NULL,
    request_json TEXT,
    input_id TEXT REFERENCES delivery_inputs(input_id) ON DELETE RESTRICT,
    consumed INTEGER NOT NULL DEFAULT 0 CHECK (consumed IN (0,1)),
    PRIMARY KEY(owner_session_id,idempotency_key)
) STRICT;
CREATE TABLE queue_clear_results (
    actor_scope TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    member_id TEXT NOT NULL REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    result_json TEXT NOT NULL CHECK (json_valid(result_json)),
    PRIMARY KEY(actor_scope,idempotency_key)
) STRICT;
CREATE TABLE agent_control_owners (
    member_id TEXT PRIMARY KEY REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    control_mode TEXT NOT NULL DEFAULT 'byoc' CHECK (control_mode IN ('byoc','managed')),
    owner_service_id TEXT,
    owner_enablement_revision INTEGER,
    owner_binding_id TEXT NOT NULL,
    owner_acquisition_id TEXT NOT NULL,
    ownership_revision INTEGER NOT NULL CHECK (ownership_revision > 0)
) STRICT;

-- Transactional-code invariants not expressible as row-local CHECK/FK rules:
--   * message admission inserts the message, complete recipient snapshot,
--     required initial deliveries, idempotency row, and durable events in one
--     transaction after validating every recipient;
--   * input start compares pending state, revision, the recipient's current
--     session, Pause generation and native support, then freezes every selected
--     delivery and commits executing ownership before returning the input;
--   * input finish commits one immutable assertion and complete resolved
--     receipt, all delivery transitions, and all events in one transaction;
--   * a redelivery predecessor must be the latest delivery and must be failed
--     with definite no effect; its priority may differ, but message/recipient
--     may not;
--   * state transitions increment revision by one; priority/message/recipient,
--     predecessor, terminal outcome, and other immutable fields never change;
--   * session loss, dismissal, or forced shutdown changes unresolved executing
--     deliveries to outcome_unknown and never back to pending;
--   * dismissal changes pending deliveries to cancelled and removes cohorts in
--     the same transaction while preserving messages and recipient snapshots.

-- Effectful creates include channel creation, message admission, and explicit redelivery.
-- The result columns avoid an unconstrained polymorphic foreign key.
CREATE TABLE idempotency_records (
    idempotency_record_id INTEGER PRIMARY KEY,
    project_id            TEXT    NOT NULL
                                  REFERENCES project_metadata(project_id)
                                  ON DELETE RESTRICT,
    actor_kind            TEXT    NOT NULL CHECK (actor_kind IN ('operator', 'member')),
    actor_member_id       TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    actor_scope           TEXT    NOT NULL CHECK (length(actor_scope) > 0),
    operation             TEXT    NOT NULL
                                  CHECK (operation IN ('channel.create', 'message.create', 'delivery.redeliver')),
    idempotency_key       TEXT    NOT NULL
                                  CHECK (
                                      length(idempotency_key) BETWEEN 1 AND 128
                                      AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
                                  ),
    request_digest_sha256 BLOB    NOT NULL CHECK (length(request_digest_sha256) = 32),
    result_message_id     TEXT    REFERENCES messages(message_id) ON DELETE RESTRICT,
    result_delivery_id    TEXT    REFERENCES deliveries(delivery_id) ON DELETE RESTRICT,
    result_channel_id     TEXT    REFERENCES channels(channel_id) ON DELETE RESTRICT,
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    CHECK (
        (actor_kind = 'operator' AND actor_member_id IS NULL
                                 AND actor_scope = 'operator')
        OR
        (actor_kind = 'member' AND actor_member_id IS NOT NULL
                               AND actor_scope = 'member:' || actor_member_id)
    ),
    CHECK (
        (operation = 'message.create'
            AND actor_kind = 'member'
            AND result_message_id IS NOT NULL
            AND result_delivery_id IS NULL
            AND result_channel_id IS NULL)
        OR
        (operation = 'delivery.redeliver'
            AND result_message_id IS NULL
            AND result_delivery_id IS NOT NULL
            AND result_channel_id IS NULL)
        OR
        (operation = 'channel.create'
            AND result_message_id IS NULL
            AND result_delivery_id IS NULL
            AND result_channel_id IS NOT NULL)
    )
) STRICT;

CREATE UNIQUE INDEX idempotency_records_scope
    ON idempotency_records (
        project_id,
        actor_scope,
        operation,
        idempotency_key
    );

CREATE INDEX idempotency_records_by_message
    ON idempotency_records (result_message_id)
    WHERE result_message_id IS NOT NULL;

CREATE INDEX idempotency_records_by_delivery
    ON idempotency_records (result_delivery_id)
    WHERE result_delivery_id IS NOT NULL;

CREATE INDEX idempotency_records_by_channel
    ON idempotency_records (result_channel_id)
    WHERE result_channel_id IS NOT NULL;

-- A deleted channel consumes its original create key. The channel FK in
-- idempotency_records cannot be retained after a destructive delete.
CREATE TABLE consumed_channel_create_keys (
    project_id            TEXT NOT NULL REFERENCES project_metadata(project_id) ON DELETE RESTRICT,
    actor_scope           TEXT NOT NULL CHECK (length(actor_scope) > 0),
    idempotency_key       TEXT NOT NULL CHECK (
        length(idempotency_key) BETWEEN 1 AND 128
        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
    ),
    request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
    deleted_at_us         INTEGER NOT NULL CHECK (deleted_at_us >= 0),
    PRIMARY KEY (project_id, actor_scope, idempotency_key)
) STRICT, WITHOUT ROWID;

CREATE TABLE activity_records (
    activity_id          TEXT    PRIMARY KEY
                                 CHECK (
                                     length(activity_id) = 30
                                     AND substr(activity_id, 1, 4) = 'act_'
                                     AND substr(activity_id, 5) NOT GLOB
                                         '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                 ),
    occurred_at_us       INTEGER NOT NULL CHECK (occurred_at_us >= 0),
    actor_role           TEXT    NOT NULL CHECK (actor_role IN ('operator', 'agent', 'system')),
    actor_member_id      TEXT    REFERENCES members(member_id) ON DELETE RESTRICT,
    action               TEXT    NOT NULL CHECK (length(action) > 0),
    target_type          TEXT    NOT NULL CHECK (length(target_type) > 0),
    target_id            TEXT    NOT NULL CHECK (length(target_id) > 0),
    outcome              TEXT    NOT NULL CHECK (length(outcome) > 0),
    correlation_id       TEXT,
    summary_json         TEXT    NOT NULL DEFAULT '{}'
                                 CHECK (json_valid(summary_json)
                                        AND json_type(summary_json) = 'object'),
    CHECK (
        (actor_role = 'system' AND actor_member_id IS NULL)
        OR actor_role = 'operator'
        OR (actor_role = 'agent' AND actor_member_id IS NOT NULL)
    )
) STRICT;

CREATE INDEX activity_records_recent
    ON activity_records (occurred_at_us DESC, activity_id);

CREATE INDEX activity_records_by_actor
    ON activity_records (actor_member_id, occurred_at_us DESC)
    WHERE actor_member_id IS NOT NULL;

CREATE INDEX activity_records_by_action
    ON activity_records (action, occurred_at_us DESC);

-- Initialization transaction after migration (not performed by this migration):
--   1. insert project_metadata(singleton=1, configured project_id);
--   2. create the stable human member and inbox cursor;
--   3. create exactly one active global channel; and
--   4. append corresponding durable events/activity where the owning command
--      contract requires them.
