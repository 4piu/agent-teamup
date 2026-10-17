ALTER TABLE service_command_abandon_controls ADD COLUMN consumed_at_us INTEGER CHECK(consumed_at_us IS NULL OR consumed_at_us>=created_at_us);

CREATE TABLE service_control_handovers (
 control_id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL,
 obligation_id TEXT NOT NULL,
 obligation_revision INTEGER NOT NULL CHECK(obligation_revision>0),
 hold_id TEXT NOT NULL,
 consumed_at_us INTEGER NOT NULL CHECK(consumed_at_us>=0)
) STRICT;

CREATE TABLE service_command_cancel_records (
 cancel_command_id TEXT PRIMARY KEY REFERENCES plugin_service_commands(command_id) ON DELETE RESTRICT,
 target_command_id TEXT NOT NULL REFERENCES plugin_service_commands(command_id) ON DELETE RESTRICT,
 service_id TEXT NOT NULL,
 request_digest_sha256 BLOB NOT NULL CHECK(length(request_digest_sha256)=32),
 decision TEXT NOT NULL CHECK(decision IN ('admitted','not_applicable')),
 target_effect_epoch INTEGER NOT NULL CHECK(target_effect_epoch>0),
 obligation_id TEXT,
 obligation_revision INTEGER,
 hold_id TEXT,
 target_final TEXT NOT NULL,
 result_json TEXT NOT NULL CHECK(json_valid(result_json)),
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0),
 CHECK((decision='admitted')=(obligation_id IS NOT NULL AND obligation_revision IS NOT NULL AND hold_id IS NOT NULL))
) STRICT;

CREATE TABLE service_command_report_ledger (
 command_id TEXT NOT NULL REFERENCES plugin_service_commands(command_id) ON DELETE RESTRICT,
 report_key TEXT NOT NULL,
 service_id TEXT NOT NULL,
 service_session_id TEXT NOT NULL,
 request_digest_sha256 BLOB NOT NULL CHECK(length(request_digest_sha256)=32),
 effect_epoch INTEGER,
 kind TEXT NOT NULL CHECK(kind IN ('ordinary','reconciliation','cancellation')),
 body_json TEXT NOT NULL CHECK(json_valid(body_json)),
 application TEXT NOT NULL CHECK(application IN ('applied','duplicate','late_evidence','conflict_recorded')),
 received_at_us INTEGER NOT NULL CHECK(received_at_us>=0),
 PRIMARY KEY(command_id,report_key)
) STRICT;

CREATE TABLE recovery_authority_report_ledger (
 service_id TEXT NOT NULL,
 command_id TEXT NOT NULL,
 report_key TEXT NOT NULL,
 service_session_id TEXT NOT NULL,
 request_digest_sha256 BLOB NOT NULL CHECK(length(request_digest_sha256)=32),
 body_json TEXT NOT NULL CHECK(json_valid(body_json)),
 application TEXT NOT NULL CHECK(application IN ('applied','duplicate','late_evidence','conflict_recorded')),
 received_at_us INTEGER NOT NULL CHECK(received_at_us>=0),
 PRIMARY KEY(service_id,command_id,report_key),
 FOREIGN KEY(service_id,command_id) REFERENCES managed_recovery_authorities(service_id,command_id) ON DELETE RESTRICT
) STRICT;
