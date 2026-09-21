-- Generic remote-bridge core seam. Bridge provider credentials and cursors
-- remain plugin-owned; only immutable Teamup attribution is stored here.

CREATE TABLE plugin_enablement_permissions_new (
    plugin_id  TEXT NOT NULL
                    REFERENCES plugin_enablements(plugin_id) ON DELETE CASCADE,
    permission TEXT NOT NULL
                    CHECK (permission IN (
                        'service.publish',
                        'service.commands',
                        'room.read',
                        'events.read',
                        'bridge.messages'
                    )),
    PRIMARY KEY (plugin_id, permission)
) STRICT;

INSERT INTO plugin_enablement_permissions_new(plugin_id, permission)
SELECT plugin_id, permission FROM plugin_enablement_permissions;
DROP TABLE plugin_enablement_permissions;
ALTER TABLE plugin_enablement_permissions_new RENAME TO plugin_enablement_permissions;

CREATE TABLE plugin_service_session_permissions_new (
    session_id  TEXT NOT NULL
                     REFERENCES plugin_service_sessions(session_id)
                     ON DELETE CASCADE,
    permission  TEXT NOT NULL
                     CHECK (permission IN (
                         'service.publish',
                         'service.commands',
                         'room.read',
                         'events.read',
                         'bridge.messages'
                     )),
    PRIMARY KEY (session_id, permission)
) STRICT, WITHOUT ROWID;

INSERT INTO plugin_service_session_permissions_new(session_id, permission)
SELECT session_id, permission FROM plugin_service_session_permissions;
DROP TABLE plugin_service_session_permissions;
ALTER TABLE plugin_service_session_permissions_new RENAME TO plugin_service_session_permissions;

CREATE TABLE message_bridge_sources (
    message_id          TEXT PRIMARY KEY
                             REFERENCES messages(message_id) ON DELETE RESTRICT,
    service_id          TEXT NOT NULL
                             REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
    plugin_id           TEXT NOT NULL CHECK (length(plugin_id) BETWEEN 1 AND 128),
    external_system     TEXT NOT NULL CHECK (
                             length(external_system) BETWEEN 1 AND 64
                             AND external_system = lower(external_system)
                             AND substr(external_system, 1, 1) GLOB '[a-z0-9]'
                             AND external_system NOT GLOB '*[^a-z0-9._-]*'
                         ),
    external_actor_ref  TEXT NOT NULL CHECK (
                             length(CAST(external_actor_ref AS BLOB)) BETWEEN 1 AND 256
                             AND instr(external_actor_ref, char(0)) = 0
                         ),
    created_at_us       INTEGER NOT NULL CHECK (created_at_us >= 0)
) STRICT;

CREATE INDEX message_bridge_sources_by_service
    ON message_bridge_sources(service_id, created_at_us, message_id);

CREATE TABLE bridge_message_idempotency (
    project_id             TEXT NOT NULL
                                REFERENCES project_metadata(project_id) ON DELETE RESTRICT,
    service_id             TEXT NOT NULL
                                REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
    idempotency_key        TEXT NOT NULL CHECK (
                                length(idempotency_key) BETWEEN 1 AND 128
                                AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'
                            ),
    request_digest_sha256  BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
    result_message_id      TEXT NOT NULL
                                REFERENCES messages(message_id) ON DELETE RESTRICT,
    created_at_us          INTEGER NOT NULL CHECK (created_at_us >= 0),
    PRIMARY KEY(project_id, service_id, idempotency_key)
) STRICT, WITHOUT ROWID;

CREATE INDEX bridge_message_idempotency_by_message
    ON bridge_message_idempotency(result_message_id);

-- The base durable row retains the pre-R7D actor CHECK. This one-to-one
-- sidecar is authoritative when public projection reports actor_role=service.
CREATE TABLE bridge_event_attribution (
    event_sequence         INTEGER PRIMARY KEY
                                   REFERENCES durable_events(sequence) ON DELETE RESTRICT,
    service_id             TEXT NOT NULL
                                   REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
    represented_member_id  TEXT NOT NULL
                                   REFERENCES members(member_id) ON DELETE RESTRICT
) STRICT;

CREATE TABLE bridge_activity_records (
    activity_id            TEXT PRIMARY KEY CHECK (
                                   length(activity_id) = 30
                                   AND substr(activity_id, 1, 4) = 'act_'
                                   AND substr(activity_id, 5) NOT GLOB
                                       '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                               ),
    occurred_at_us         INTEGER NOT NULL CHECK (occurred_at_us >= 0),
    service_id             TEXT NOT NULL
                                   REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
    represented_member_id  TEXT NOT NULL
                                   REFERENCES members(member_id) ON DELETE RESTRICT,
    external_system        TEXT NOT NULL CHECK (
                                   length(external_system) BETWEEN 1 AND 64
                                   AND external_system = lower(external_system)
                                   AND substr(external_system, 1, 1) GLOB '[a-z0-9]'
                                   AND external_system NOT GLOB '*[^a-z0-9._-]*'
                               ),
    external_actor_ref     TEXT NOT NULL CHECK (
                                   length(CAST(external_actor_ref AS BLOB)) BETWEEN 1 AND 256
                                   AND instr(external_actor_ref, char(0)) = 0
                               ),
    action                 TEXT NOT NULL CHECK (length(action) > 0),
    target_type            TEXT NOT NULL CHECK (length(target_type) > 0),
    target_id              TEXT NOT NULL CHECK (length(target_id) > 0),
    outcome                TEXT NOT NULL CHECK (length(outcome) > 0),
    correlation_id         TEXT
) STRICT;

CREATE INDEX bridge_activity_records_recent
    ON bridge_activity_records(occurred_at_us DESC, activity_id);
CREATE INDEX bridge_activity_records_by_service
    ON bridge_activity_records(service_id, occurred_at_us DESC);
