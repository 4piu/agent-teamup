-- P6 R-2: remove the predecessor worker authority and cleanup stores.
-- member_control_requests remains the dismiss/leave replay store.
DROP TABLE service_control_report_conflicts;
DROP TABLE service_control_report_ledger;
DROP TABLE service_control_results;
DROP TABLE service_command_report_ledger;
DROP TABLE service_command_cancel_records;
DROP TABLE service_control_handovers;
DROP TABLE service_command_abandon_admissions;
DROP TABLE service_command_abandon_controls;
DROP TABLE recovery_authority_report_ledger;
DROP TABLE managed_recovery_authorities;
DROP TABLE control_outbox;
DROP TABLE worker_bindings;
DROP TABLE worker_binding_tombstones;
DROP TABLE agent_control_owners;
DROP TABLE managed_delivery_fences;
DROP TABLE wake_correlations;
DROP TABLE wake_health;
DROP TABLE wake_report_replays;

DROP TABLE service_work_holds;

-- P6 room.md §§2–4: session fences replace service generations.
DROP TABLE plugin_service_generations;
ALTER TABLE plugin_service_sessions DROP COLUMN generation;
ALTER TABLE durable_events DROP COLUMN service_generation;
ALTER TABLE service_resources DROP COLUMN generation;

CREATE TABLE plugin_service_commands_p6 (
  creation_sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  command_id TEXT NOT NULL UNIQUE CHECK (length(command_id)=30 AND substr(command_id,1,4)='cmd_' AND substr(command_id,5) NOT GLOB '*[^0123456789abcdefghjkmnpqrstvwxyz]*'),
  service_id TEXT NOT NULL REFERENCES plugin_enablements(service_id) ON DELETE RESTRICT,
  operation_id TEXT NOT NULL CHECK (length(operation_id) BETWEEN 1 AND 128 AND operation_id = lower(operation_id) AND operation_id NOT GLOB '*[^a-z0-9._-]*'),
  operation_version INTEGER NOT NULL CHECK (operation_version >= 1),
  operation_destructive INTEGER NOT NULL CHECK (operation_destructive IN (0,1)),
  arguments_json TEXT NOT NULL CHECK (json_valid(arguments_json) AND json_type(arguments_json)='object'),
  result_schema_json TEXT NOT NULL CHECK (json_valid(result_schema_json) AND json_type(result_schema_json)='object'),
  requester_role TEXT NOT NULL CHECK (requester_role IN ('operator','agent','coordinator')),
  requester_member_id TEXT REFERENCES members(member_id) ON DELETE RESTRICT,
  requester_scope TEXT NOT NULL CHECK (length(requester_scope) BETWEEN 1 AND 256),
  idempotency_key TEXT NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 128 AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
  request_digest_sha256 BLOB NOT NULL CHECK (length(request_digest_sha256) = 32),
  correlation_id TEXT CHECK (correlation_id IS NULL OR length(correlation_id) BETWEEN 1 AND 256),
  state TEXT NOT NULL CHECK (state IN ('accepted','dispatched','succeeded','failed','outcome_unknown')),
  revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at_us INTEGER NOT NULL CHECK (created_at_us >= 0),
  updated_at_us INTEGER NOT NULL CHECK (updated_at_us >= created_at_us),
  dispatched_session_id TEXT,
  dispatched_at_us INTEGER,
  terminal_at_us INTEGER,
  terminal_code TEXT CHECK (terminal_code IS NULL OR (length(terminal_code) BETWEEN 1 AND 64 AND terminal_code = lower(terminal_code) AND terminal_code NOT GLOB '*[^a-z0-9._-]*')),
  terminal_summary TEXT CHECK (terminal_summary IS NULL OR length(terminal_summary) BETWEEN 1 AND 1024),
  result_json TEXT CHECK (result_json IS NULL OR (json_valid(result_json) AND json_type(result_json)='object')),
  accepted_event_sequence INTEGER REFERENCES durable_events(sequence) ON DELETE RESTRICT,
  UNIQUE (requester_scope, idempotency_key),
  CHECK ((requester_role IN ('agent','coordinator') AND requester_member_id IS NOT NULL AND requester_scope = 'member:' || requester_member_id)
      OR (requester_role='operator' AND requester_scope='operator')),
  CHECK (
    (state='accepted' AND dispatched_at_us IS NULL AND terminal_at_us IS NULL AND result_json IS NULL)
 OR (state='dispatched' AND dispatched_at_us IS NOT NULL AND dispatched_session_id IS NOT NULL AND terminal_at_us IS NULL AND result_json IS NULL)
 OR (state IN ('failed','outcome_unknown') AND terminal_at_us IS NOT NULL AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL AND result_json IS NULL)
 OR (state='succeeded' AND terminal_at_us IS NOT NULL AND terminal_code IS NOT NULL AND terminal_summary IS NOT NULL AND result_json IS NOT NULL))
) STRICT;
INSERT INTO plugin_service_commands_p6 (creation_sequence, command_id, service_id, operation_id, operation_version, operation_destructive, arguments_json, result_schema_json, requester_role, requester_member_id, requester_scope, idempotency_key, request_digest_sha256, correlation_id, state, revision, created_at_us, updated_at_us, dispatched_at_us, terminal_at_us, terminal_code, terminal_summary, result_json, accepted_event_sequence, dispatched_session_id)
SELECT creation_sequence, command_id, service_id, operation_id, operation_version, operation_destructive, arguments_json, result_schema_json, requester_role, requester_member_id, requester_scope, idempotency_key, request_digest_sha256, correlation_id, state, revision, created_at_us, updated_at_us, dispatched_at_us, terminal_at_us, terminal_code, terminal_summary, result_json, accepted_event_sequence, CASE WHEN dispatched_at_us IS NOT NULL THEN service_session_id END FROM plugin_service_commands;
-- Preserve the monotonic creation high-water mark, including deleted rows.
UPDATE sqlite_sequence SET seq=max(seq, coalesce((SELECT seq FROM sqlite_sequence WHERE name='plugin_service_commands'),0)) WHERE name='plugin_service_commands_p6';
INSERT INTO sqlite_sequence(name,seq) SELECT 'plugin_service_commands_p6',seq FROM sqlite_sequence WHERE name='plugin_service_commands' AND NOT EXISTS(SELECT 1 FROM sqlite_sequence WHERE name='plugin_service_commands_p6');
DROP TABLE plugin_service_commands;
ALTER TABLE plugin_service_commands_p6 RENAME TO plugin_service_commands;
CREATE INDEX plugin_service_commands_service_state ON plugin_service_commands (service_id, state, creation_sequence);
CREATE INDEX plugin_service_commands_requester ON plugin_service_commands (requester_scope, creation_sequence);
CREATE TRIGGER service_command_final_outcome_immutable BEFORE UPDATE ON plugin_service_commands
WHEN OLD.state IN ('succeeded','failed') AND (NEW.state IS NOT OLD.state OR NEW.result_json IS NOT OLD.result_json OR NEW.terminal_summary IS NOT OLD.terminal_summary)
BEGIN SELECT RAISE(ABORT, 'service command final outcome is immutable'); END;
