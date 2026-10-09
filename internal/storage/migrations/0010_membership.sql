-- teamup:rebuild
-- P1 membership (contract C1). Dismissal is final: a dismissed member's subject
-- binding is retired (kept as history and tombstone), its authority epoch
-- advances, and a replacement for the same subject is a new member.

-- agent_members: subject uniqueness covers live (non-retired) rows only.
CREATE TABLE agent_members_new (
    member_id                 TEXT PRIMARY KEY,
    member_kind               TEXT NOT NULL DEFAULT 'agent' CHECK (member_kind = 'agent'),
    connector_namespace      TEXT NOT NULL CHECK (length(connector_namespace) > 0),
    connector_subject_value  TEXT NOT NULL CHECK (length(connector_subject_value) > 0),
    profile                   TEXT NOT NULL DEFAULT 'worker'
                                   CHECK (profile IN ('worker', 'coordinator')),
    current_session_id        TEXT UNIQUE,
    byoc_enrolled_at_us       INTEGER,
    byoc_enrollment_revision  INTEGER NOT NULL DEFAULT 0
                                   CHECK (byoc_enrollment_revision >= 0),
    retired_at_us             INTEGER CHECK (retired_at_us IS NULL OR retired_at_us >= 0),
    FOREIGN KEY (member_id, member_kind)
        REFERENCES members(member_id, kind)
        ON DELETE RESTRICT,
    FOREIGN KEY (current_session_id, member_id)
        REFERENCES logical_sessions(session_id, acting_member_id)
        ON DELETE RESTRICT,
    CHECK (retired_at_us IS NULL OR current_session_id IS NULL)
) STRICT;

INSERT INTO agent_members_new(
    member_id, member_kind, connector_namespace, connector_subject_value, profile,
    current_session_id, byoc_enrolled_at_us, byoc_enrollment_revision, retired_at_us)
SELECT a.member_id, a.member_kind, a.connector_namespace, a.connector_subject_value, a.profile,
       CASE WHEN m.status = 'dismissed' THEN NULL ELSE a.current_session_id END,
       a.byoc_enrolled_at_us, a.byoc_enrollment_revision,
       CASE WHEN m.status = 'dismissed' THEN m.dismissed_at_us END
FROM agent_members a JOIN members m ON m.member_id = a.member_id;

DROP TABLE agent_members;
ALTER TABLE agent_members_new RENAME TO agent_members;

CREATE UNIQUE INDEX agent_members_live_subject
    ON agent_members (connector_namespace, connector_subject_value)
    WHERE retired_at_us IS NULL;

-- agent_join_intents: a new key for a subject with only retired rows is
-- refused and the refusal is kept for that key.
CREATE TABLE agent_join_intents_new (
    connector_namespace     TEXT    NOT NULL CHECK (length(connector_namespace) > 0),
    connector_subject_value TEXT    NOT NULL CHECK (length(connector_subject_value) > 0),
    idempotency_key         TEXT    NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128
                                        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
    payload_fingerprint     BLOB    NOT NULL CHECK (length(payload_fingerprint) = 32),
    outcome                 TEXT    NOT NULL
                                    CHECK (outcome IN ('applied', 'refused_managed', 'refused_dismissed')),
    member_id               TEXT    REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    enrollment_revision     INTEGER NOT NULL CHECK (enrollment_revision >= 0),
    created_at_us           INTEGER NOT NULL,
    PRIMARY KEY (connector_namespace, connector_subject_value, idempotency_key),
    CHECK ((outcome = 'refused_dismissed') = (member_id IS NULL))
) STRICT;

INSERT INTO agent_join_intents_new
SELECT connector_namespace, connector_subject_value, idempotency_key, payload_fingerprint,
       outcome, member_id, enrollment_revision, created_at_us
FROM agent_join_intents;

DROP TABLE agent_join_intents;
ALTER TABLE agent_join_intents_new RENAME TO agent_join_intents;

-- One dismissal per member: dismissal is final. Dispositions record what P1
-- did for deliveries and notices, so P2 and P4 can close those obligations.
CREATE TABLE member_dismissals (
    dismissal_id          TEXT    PRIMARY KEY
                                  CHECK (
                                      length(dismissal_id) = 30
                                      AND substr(dismissal_id, 1, 4) = 'dsm_'
                                      AND substr(dismissal_id, 5) NOT GLOB
                                          '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                  ),
    member_id             TEXT    NOT NULL UNIQUE REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    kind                  TEXT    NOT NULL CHECK (kind IN ('dismiss', 'leave', 'legacy')),
    actor_scope           TEXT,
    revision_confirmed    INTEGER CHECK (revision_confirmed IS NULL OR revision_confirmed >= 1),
    delete_native_session INTEGER CHECK (delete_native_session IN (0, 1)),
    epoch_before          INTEGER CHECK (epoch_before IS NULL OR epoch_before >= 1),
    epoch_after           INTEGER CHECK (epoch_after IS NULL OR epoch_after >= 2),
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    delivery_disposition  TEXT    NOT NULL
                                  CHECK (delivery_disposition IN ('p1_cancel_or_unknown', 'not_recorded')),
    notice_disposition    TEXT    NOT NULL CHECK (notice_disposition IN ('pending', 'not_recorded')),
    CHECK (
        (kind = 'legacy' AND actor_scope IS NULL AND delete_native_session IS NULL
                         AND epoch_before IS NULL AND epoch_after IS NULL
                         AND delivery_disposition = 'not_recorded' AND notice_disposition = 'not_recorded')
        OR
        (kind <> 'legacy' AND actor_scope IS NOT NULL AND delete_native_session IS NOT NULL
                          AND epoch_before IS NOT NULL AND epoch_after = epoch_before + 1
                          AND delivery_disposition <> 'not_recorded' AND notice_disposition <> 'not_recorded')
    ),
    CHECK ((kind = 'dismiss') = (revision_confirmed IS NOT NULL))
) STRICT;

-- Scoped replay of dismiss and leave requests. The response snapshot is
-- immutable: a replay returns it with only `replayed` changed.
CREATE TABLE member_control_requests (
    actor_scope            TEXT    NOT NULL CHECK (length(actor_scope) > 0),
    kind                   TEXT    NOT NULL CHECK (kind IN ('dismiss', 'leave')),
    idempotency_key        TEXT    NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128
                                       AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
    request_fingerprint    BLOB    NOT NULL CHECK (length(request_fingerprint) = 32),
    target_member_id       TEXT    NOT NULL REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    requested_options_json TEXT    NOT NULL CHECK (json_valid(requested_options_json)),
    result_code            TEXT    NOT NULL
                                   CHECK (result_code IN ('dismissed', 'already_dismissed', 'option_not_applied')),
    dismissal_id           TEXT    NOT NULL REFERENCES member_dismissals(dismissal_id) ON DELETE RESTRICT,
    response_json          TEXT    NOT NULL CHECK (json_valid(response_json)),
    created_at_us          INTEGER NOT NULL CHECK (created_at_us >= 0),
    PRIMARY KEY (actor_scope, kind, idempotency_key)
) STRICT;

-- Managed worker bindings registered by the session manager before any
-- worker-effect launch. A binding links to at most one member, once, and the
-- link is never changed or removed by a manager-side failure.
CREATE TABLE worker_bindings (
    binding_id                     TEXT    PRIMARY KEY
                                           CHECK (length(binding_id) BETWEEN 1 AND 256
                                                  AND instr(binding_id, char(0)) = 0),
    service_id                     TEXT,
    plugin_id                      TEXT,
    enablement_revision_registered INTEGER CHECK (enablement_revision_registered IS NULL
                                                  OR enablement_revision_registered >= 1),
    origin                         TEXT    NOT NULL CHECK (origin IN ('spawn', 'enroll', 'legacy')),
    command_id                     TEXT,
    subject_namespace              TEXT,
    subject_value                  TEXT,
    registered_at_us               INTEGER CHECK (registered_at_us IS NULL OR registered_at_us >= 0),
    member_id                      TEXT    REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    member_epoch                   INTEGER CHECK (member_epoch IS NULL OR member_epoch >= 1),
    linked_at_us                   INTEGER CHECK (linked_at_us IS NULL OR linked_at_us >= 0),
    -- Whether the binding was linked when it was registered. A new-mode
    -- replay reports this original snapshot; a later claim links the row
    -- without changing it. A link, once made, never changes.
    linked_at_registration         INTEGER NOT NULL DEFAULT 0 CHECK (linked_at_registration IN (0, 1)),
    CHECK (linked_at_registration = 0 OR member_id IS NOT NULL),
    CHECK ((member_id IS NULL) = (member_epoch IS NULL)),
    CHECK (linked_at_us IS NULL OR member_id IS NOT NULL),
    CHECK ((subject_namespace IS NULL) = (subject_value IS NULL)),
    CHECK ((origin = 'enroll') = (subject_namespace IS NOT NULL)),
    CHECK (
        (origin = 'legacy' AND command_id IS NULL)
        OR
        (origin <> 'legacy' AND command_id IS NOT NULL AND service_id IS NOT NULL
                            AND plugin_id IS NOT NULL AND enablement_revision_registered IS NOT NULL
                            AND registered_at_us IS NOT NULL)
    )
) STRICT;

CREATE INDEX worker_bindings_member ON worker_bindings (member_id) WHERE member_id IS NOT NULL;

-- Core-to-manager controls. Written in the dismissal's cutoff transaction;
-- consumed by the session manager (P3).
CREATE TABLE control_outbox (
    control_id            TEXT    PRIMARY KEY
                                  CHECK (
                                      length(control_id) = 30
                                      AND substr(control_id, 1, 4) = 'ctl_'
                                      AND substr(control_id, 5) NOT GLOB
                                          '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                  ),
    target_kind           TEXT    NOT NULL CHECK (target_kind = 'binding'),
    binding_id            TEXT    NOT NULL REFERENCES worker_bindings(binding_id) ON DELETE RESTRICT,
    member_id             TEXT    NOT NULL REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    member_epoch_captured INTEGER NOT NULL CHECK (member_epoch_captured >= 1),
    kind                  TEXT    NOT NULL CHECK (kind = 'remove'),
    options_json          TEXT    NOT NULL CHECK (json_valid(options_json)),
    dismissal_id          TEXT    NOT NULL REFERENCES member_dismissals(dismissal_id) ON DELETE RESTRICT,
    created_at_us         INTEGER NOT NULL CHECK (created_at_us >= 0),
    consumed_at_us        INTEGER CHECK (consumed_at_us IS NULL OR consumed_at_us >= created_at_us),
    result_json           TEXT    CHECK (result_json IS NULL OR json_valid(result_json)),
    UNIQUE (binding_id, dismissal_id)
) STRICT;

CREATE INDEX control_outbox_unconsumed ON control_outbox (created_at_us) WHERE consumed_at_us IS NULL;

-- Exactly the deliveries a P1 dismissal resolved, so P2 maps only these.
CREATE TABLE dismissal_affected_deliveries (
    dismissal_id TEXT NOT NULL REFERENCES member_dismissals(dismissal_id) ON DELETE RESTRICT,
    delivery_id  TEXT NOT NULL REFERENCES deliveries(delivery_id) ON DELETE RESTRICT,
    p1_outcome   TEXT NOT NULL CHECK (p1_outcome IN ('cancelled', 'outcome_unknown')),
    PRIMARY KEY (dismissal_id, delivery_id)
) STRICT;

-- Room policy, read inside the transactions it governs.
CREATE TABLE room_settings (
    singleton              INTEGER PRIMARY KEY CHECK (singleton = 1),
    allow_dismissed_rejoin INTEGER NOT NULL DEFAULT 0 CHECK (allow_dismissed_rejoin IN (0, 1)),
    revision               INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    updated_at_us          INTEGER NOT NULL CHECK (updated_at_us >= 0)
) STRICT;

-- The default row is created when the store binds its project (storage.go
-- bindProject), so an unbound database never holds room policy.

-- Legacy managed bindings, from every control-owner row (released ones too).
-- Provenance the old rows lack stays NULL. The epoch is captured before the
-- legacy dismissal step below, so a dismissed member's binding is stale.
-- Duplicate binding IDs are rejected before this runs (Go precondition).
INSERT INTO worker_bindings(binding_id, service_id, origin, member_id, member_epoch)
SELECT o.owner_binding_id, o.owner_service_id, 'legacy', o.member_id, m.authority_epoch
FROM agent_control_owners o JOIN members m ON m.member_id = o.member_id;

-- Legacy dismissals: a record that says only what is known.
INSERT INTO member_dismissals(dismissal_id, member_id, kind, created_at_us,
                              delivery_disposition, notice_disposition)
SELECT 'dsm_0' || lower(hex(randomblob(12))) || '0', m.member_id, 'legacy', m.dismissed_at_us,
       'not_recorded', 'not_recorded'
FROM members m JOIN agent_members a ON a.member_id = m.member_id
WHERE m.status = 'dismissed';

UPDATE members SET authority_epoch = 2
WHERE kind = 'agent' AND status = 'dismissed';

UPDATE logical_sessions
   SET status = 'revoked', closed_at_us = last_renewed_at_us, close_code = 'member_dismissed'
 WHERE status = 'active'
   AND acting_member_id IN (SELECT member_id FROM members WHERE status = 'dismissed');
