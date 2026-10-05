-- Deliberate BYOC enrollment (P3 Part 1). Enrollment is a durable opt-in kept
-- separately from control ownership: ordinary BYOC bootstrap only reattaches
-- an enrolled, non-managed member, and only an explicit join enrolls.
ALTER TABLE agent_members ADD COLUMN byoc_enrolled_at_us INTEGER;
ALTER TABLE agent_members ADD COLUMN byoc_enrollment_revision INTEGER NOT NULL DEFAULT 0
    CHECK (byoc_enrollment_revision >= 0);

-- Join intents are retained for the room's lifetime so that a replayed key is
-- only ever a replay, and an unseen key is a genuinely new explicit join.
CREATE TABLE agent_join_intents (
    connector_namespace     TEXT    NOT NULL CHECK (length(connector_namespace) > 0),
    connector_subject_value TEXT    NOT NULL CHECK (length(connector_subject_value) > 0),
    idempotency_key         TEXT    NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128
                                        AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
    payload_fingerprint     BLOB    NOT NULL CHECK (length(payload_fingerprint) = 32),
    outcome                 TEXT    NOT NULL CHECK (outcome IN ('applied', 'refused_managed')),
    member_id               TEXT    REFERENCES agent_members(member_id) ON DELETE RESTRICT,
    enrollment_revision     INTEGER NOT NULL CHECK (enrollment_revision >= 0),
    created_at_us           INTEGER NOT NULL,
    PRIMARY KEY (connector_namespace, connector_subject_value, idempotency_key)
) STRICT;

-- Backfill (owner-chosen M1): active agent rows with no managed-control
-- history are treated as already enrolled. A released managed member keeps
-- its agent_control_owners row, so a row's existence marks managed history.
-- byoc_enrolled_at_us here is a BACKFILL SURROGATE (the member's creation
-- time), not evidence of when anyone opted in. Unwanted startup members must
-- be dismissed by the operator before upgrading; dismissed rows are skipped.
UPDATE agent_members
   SET byoc_enrolled_at_us = (SELECT m.created_at_us FROM members m WHERE m.member_id = agent_members.member_id),
       byoc_enrollment_revision = 1
 WHERE member_id IN (SELECT member_id FROM members WHERE kind = 'agent' AND status = 'active')
   AND member_id NOT IN (SELECT member_id FROM agent_control_owners);
