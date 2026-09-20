-- Process-bound service authentication. These rows are separate from room
-- operator/agent sessions because services are not members and never create
-- presence demand.
CREATE TABLE plugin_service_sessions (
    session_id          TEXT    PRIMARY KEY
                                CHECK (
                                    length(session_id) = 30
                                    AND substr(session_id, 1, 4) = 'ses_'
                                    AND substr(session_id, 5) NOT GLOB
                                        '*[^0123456789abcdefghjkmnpqrstvwxyz]*'
                                ),
    service_id          TEXT    NOT NULL
                                REFERENCES plugin_enablements(service_id)
                                ON DELETE RESTRICT,
    enablement_revision INTEGER NOT NULL CHECK (enablement_revision >= 1),
    server_instance_id  TEXT    NOT NULL CHECK (length(server_instance_id) > 0),
    status              TEXT    NOT NULL
                                CHECK (status IN ('active', 'closed', 'expired', 'revoked')),
    issued_at_us        INTEGER NOT NULL CHECK (issued_at_us >= 0),
    last_renewed_at_us  INTEGER NOT NULL CHECK (last_renewed_at_us >= issued_at_us),
    expires_at_us       INTEGER NOT NULL CHECK (expires_at_us >= last_renewed_at_us),
    closed_at_us        INTEGER,
    close_code          TEXT,
    CHECK (
        (status = 'active' AND closed_at_us IS NULL AND close_code IS NULL)
        OR
        (status <> 'active' AND closed_at_us IS NOT NULL
                            AND closed_at_us >= issued_at_us
                            AND close_code IS NOT NULL
                            AND length(close_code) > 0)
    ),
    UNIQUE (session_id, service_id)
) STRICT;

CREATE INDEX plugin_service_sessions_active_expiry
    ON plugin_service_sessions (expires_at_us)
    WHERE status = 'active';

CREATE TABLE plugin_service_current_sessions (
    service_id  TEXT PRIMARY KEY
                     REFERENCES plugin_enablements(service_id)
                     ON DELETE RESTRICT,
    session_id  TEXT NOT NULL UNIQUE,
    FOREIGN KEY (session_id, service_id)
        REFERENCES plugin_service_sessions(session_id, service_id)
        ON DELETE RESTRICT
) STRICT, WITHOUT ROWID;

CREATE TABLE plugin_service_session_permissions (
    session_id  TEXT NOT NULL
                     REFERENCES plugin_service_sessions(session_id)
                     ON DELETE CASCADE,
    permission  TEXT NOT NULL
                     CHECK (permission IN (
                         'service.publish',
                         'service.commands',
                         'room.read',
                         'events.read'
                     )),
    PRIMARY KEY (session_id, permission)
) STRICT, WITHOUT ROWID;
