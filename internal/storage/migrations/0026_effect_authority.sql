ALTER TABLE worker_bindings ADD COLUMN authority_kind TEXT CHECK(authority_kind IS NULL OR authority_kind IN ('core_command','manager_recovery'));
ALTER TABLE worker_bindings ADD COLUMN authority_command_id TEXT;
ALTER TABLE worker_bindings ADD COLUMN authority_epoch INTEGER CHECK(authority_epoch IS NULL OR authority_epoch > 0);

ALTER TABLE agent_control_owners ADD COLUMN authority_kind TEXT CHECK(authority_kind IS NULL OR authority_kind IN ('core_command','manager_recovery'));
ALTER TABLE agent_control_owners ADD COLUMN authority_command_id TEXT;
ALTER TABLE agent_control_owners ADD COLUMN authority_epoch INTEGER CHECK(authority_epoch IS NULL OR authority_epoch > 0);

CREATE TABLE managed_recovery_authorities (
 command_id TEXT NOT NULL CHECK(length(command_id) BETWEEN 1 AND 256),
 service_id TEXT NOT NULL, issuing_session_id TEXT NOT NULL,
 enablement_revision INTEGER NOT NULL CHECK(enablement_revision > 0),
 intentional_stop_count INTEGER NOT NULL CHECK(intentional_stop_count >= 0),
 binding_id TEXT NOT NULL REFERENCES worker_bindings(binding_id) ON DELETE RESTRICT,
 binding_revision INTEGER NOT NULL CHECK(binding_revision > 0),
 member_id TEXT NOT NULL REFERENCES members(member_id) ON DELETE RESTRICT,
 member_epoch INTEGER NOT NULL CHECK(member_epoch > 0),
 source_service_id TEXT NOT NULL, source_enablement_revision INTEGER NOT NULL,
 source_binding_id TEXT NOT NULL, source_acquisition_id TEXT NOT NULL,
 source_revision INTEGER NOT NULL CHECK(source_revision > 0),
 hold_id TEXT NOT NULL, request_fingerprint BLOB NOT NULL CHECK(length(request_fingerprint)=32),
 epoch INTEGER NOT NULL DEFAULT 1 CHECK(epoch > 0),
 state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','succeeded','failed','outcome_unknown','cut_off')),
 created_at_us INTEGER NOT NULL CHECK(created_at_us >= 0),
 PRIMARY KEY(service_id, command_id)
) STRICT;
CREATE INDEX managed_recovery_authorities_binding ON managed_recovery_authorities(binding_id,state);
CREATE INDEX managed_recovery_authorities_session ON managed_recovery_authorities(issuing_session_id,state);
