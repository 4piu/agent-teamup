CREATE TABLE service_command_abandon_controls (
 control_id TEXT PRIMARY KEY CHECK(length(control_id)=30 AND substr(control_id,1,4)='ctl_'),
 command_id TEXT NOT NULL UNIQUE REFERENCES plugin_service_commands(command_id) ON DELETE RESTRICT,
 service_id TEXT NOT NULL,
 target_kind TEXT NOT NULL DEFAULT 'operation' CHECK(target_kind='operation'),
 kind TEXT NOT NULL DEFAULT 'abandon' CHECK(kind='abandon'),
 binding_id TEXT,
 member_id TEXT,
 member_epoch INTEGER,
 owner_acquisition_id TEXT,
 target_effect_epoch INTEGER NOT NULL CHECK(target_effect_epoch > 0),
 hold_id TEXT NOT NULL UNIQUE,
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0)
) STRICT;

CREATE INDEX worker_bindings_command ON worker_bindings(command_id) WHERE command_id IS NOT NULL;
CREATE INDEX agent_control_owners_authority_command ON agent_control_owners(authority_command_id) WHERE authority_command_id IS NOT NULL;

CREATE TABLE service_command_abandon_admissions (
 actor_scope TEXT NOT NULL,
 command_id TEXT NOT NULL REFERENCES plugin_service_commands(command_id) ON DELETE RESTRICT,
 idempotency_key TEXT NOT NULL,
 request_digest_sha256 BLOB NOT NULL CHECK(length(request_digest_sha256)=32),
 result_json TEXT NOT NULL CHECK(json_valid(result_json) AND json_type(result_json)='object'),
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0),
 PRIMARY KEY(actor_scope,command_id,idempotency_key)
) STRICT;
