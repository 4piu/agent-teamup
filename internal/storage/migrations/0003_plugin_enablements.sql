-- Project-scoped plugin authorization. Disabled rows remain as tombstones so
-- a service keeps one stable identity across disable/re-enable cycles.
CREATE TABLE plugin_enablements (
    plugin_id                     TEXT    PRIMARY KEY
                                          CHECK (length(plugin_id) BETWEEN 1 AND 128),
    component_kind                TEXT    NOT NULL
                                          CHECK (component_kind IN ('service', 'connector', 'client')),
    service_id                    TEXT    UNIQUE
                                          CHECK (
                                              service_id IS NULL
                                              OR (length(service_id) = 30
                                                  AND substr(service_id, 1, 4) = 'svc_'
                                                  AND substr(service_id, 5) NOT GLOB
                                                      '*[^0123456789abcdefghjkmnpqrstvwxyz]*')
                                          ),
    enabled                       INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    startup_mode                  TEXT    NOT NULL
                                          CHECK (startup_mode IN ('manual', 'with_project')),
    config_path                   TEXT,
    approved_registration_path    TEXT    NOT NULL,
    approved_registration_revision INTEGER NOT NULL
                                          CHECK (approved_registration_revision >= 1),
    revision                      INTEGER NOT NULL CHECK (revision >= 1),
    created_at_us                 INTEGER NOT NULL CHECK (created_at_us >= 0),
    updated_at_us                 INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
    disabled_at_us                INTEGER CHECK (disabled_at_us IS NULL OR disabled_at_us >= created_at_us),
    CHECK ((component_kind = 'service' AND service_id IS NOT NULL)
           OR (component_kind != 'service' AND service_id IS NULL)),
    CHECK ((enabled = 1 AND disabled_at_us IS NULL)
           OR (enabled = 0 AND disabled_at_us IS NOT NULL))
) STRICT;

CREATE TABLE plugin_enablement_permissions (
    plugin_id  TEXT NOT NULL
                    REFERENCES plugin_enablements(plugin_id) ON DELETE CASCADE,
    permission TEXT NOT NULL
                    CHECK (permission IN (
                        'service.publish',
                        'service.commands',
                        'room.read',
                        'events.read'
                    )),
    PRIMARY KEY (plugin_id, permission)
) STRICT;

CREATE INDEX plugin_enablements_enabled
    ON plugin_enablements (enabled, plugin_id);
