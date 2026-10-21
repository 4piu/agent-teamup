ALTER TABLE durable_events ADD COLUMN target_service_id TEXT;
ALTER TABLE durable_events ADD COLUMN service_generation INTEGER
    CHECK (service_generation IS NULL OR service_generation >= 0);
ALTER TABLE durable_events ADD COLUMN lifecycle_state TEXT
    CHECK (lifecycle_state IS NULL OR lifecycle_state IN
        ('starting', 'ready', 'exited', 'crashed', 'stale', 'uninstalled'));

ALTER TABLE plugin_service_sessions ADD COLUMN generation INTEGER NOT NULL DEFAULT 0
    CHECK (generation >= 0);
ALTER TABLE plugin_service_commands ADD COLUMN accepted_event_sequence INTEGER
    REFERENCES durable_events(sequence) ON DELETE RESTRICT;

UPDATE durable_events
SET target_service_id = json_extract(payload_json, '$.service_id')
WHERE event_type = 'service.command.accepted'
  AND json_type(payload_json, '$.service_id') = 'text';
UPDATE plugin_service_commands
SET accepted_event_sequence = first.sequence
FROM (
    SELECT affected_entity_id AS command_id, min(sequence) AS sequence
    FROM durable_events
    WHERE event_type = 'service.command.accepted'
      AND affected_entity_type = 'service_command'
    GROUP BY affected_entity_id
) AS first
WHERE first.command_id = plugin_service_commands.command_id;

CREATE TABLE project_sequence (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    next INTEGER NOT NULL CHECK (next >= 1),
    floor INTEGER NOT NULL DEFAULT 0 CHECK (floor >= 0 AND floor < next)
) STRICT;
INSERT INTO project_sequence(singleton, next, floor)
SELECT 1, high_mark + 1, high_mark
FROM (
    SELECT max(
        coalesce((SELECT max(sequence) FROM durable_events), 0),
        coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'durable_events'), 0)
    ) AS high_mark
);

CREATE TABLE plugin_service_generations (
    service_id TEXT PRIMARY KEY REFERENCES plugin_enablements(service_id) ON DELETE CASCADE,
    generation INTEGER NOT NULL CHECK (generation >= 0),
    runtime_state TEXT NOT NULL CHECK (runtime_state IN
        ('starting', 'ready', 'exited', 'crashed', 'stale', 'uninstalled')),
    runtime_state_sequence INTEGER UNIQUE REFERENCES durable_events(sequence) ON DELETE RESTRICT
) STRICT;

CREATE TABLE service_resources (
    service_id TEXT NOT NULL REFERENCES plugin_enablements(service_id) ON DELETE CASCADE,
    resource_type TEXT NOT NULL CHECK (
        length(resource_type) BETWEEN 1 AND 32 AND resource_type = lower(resource_type)
        AND substr(resource_type, 1, 1) GLOB '[a-z]'
        AND resource_type NOT GLOB '*[^a-z0-9_]*'
    ),
    resource_id TEXT NOT NULL CHECK (
        length(CAST(resource_id AS BLOB)) BETWEEN 1 AND 128 AND instr(resource_id, char(0)) = 0
    ),
    generation INTEGER NOT NULL CHECK (generation >= 1),
    revision INTEGER NOT NULL CHECK (revision BETWEEN 1 AND 9007199254740991),
    tombstone INTEGER NOT NULL DEFAULT 0 CHECK (tombstone IN (0, 1)),
    retired INTEGER NOT NULL DEFAULT 0 CHECK (retired IN (0, 1)),
    sequence INTEGER NOT NULL UNIQUE CHECK (sequence >= 1),
    updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= 0),
    PRIMARY KEY(service_id, resource_type, resource_id)
) STRICT;
CREATE INDEX service_resources_sequence ON service_resources(sequence);
