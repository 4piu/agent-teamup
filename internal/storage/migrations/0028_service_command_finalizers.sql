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
 obligation_id TEXT NOT NULL,
 obligation_revision INTEGER NOT NULL CHECK(obligation_revision>0),
 hold_id TEXT NOT NULL,
 target_final TEXT NOT NULL,
 result_json TEXT NOT NULL CHECK(json_valid(result_json)),
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0),
 CHECK(obligation_id<>'' AND hold_id<>'')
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

-- One immutable cleanup result per obligation revision, for every control
-- kind (dismissal, abandon, cancel, remove), and every report key sent for it.
CREATE TABLE service_control_results (
 control_id TEXT NOT NULL CHECK(length(control_id)=30 AND substr(control_id,1,4)='ctl_'),
 revision INTEGER NOT NULL CHECK(revision>0),
 service_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('cancel','remove','dismissal','abandon')),
 outcome TEXT NOT NULL CHECK(outcome IN ('cleaned','partial','not_applicable')),
 result_json TEXT NOT NULL CHECK(json_valid(result_json) AND json_type(result_json)='object'),
 report_key TEXT NOT NULL,
 service_session_id TEXT NOT NULL,
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0),
 PRIMARY KEY(control_id,revision)
) STRICT;
CREATE TRIGGER service_control_results_no_update BEFORE UPDATE ON service_control_results
BEGIN SELECT RAISE(ABORT,'a control cleanup result is immutable'); END;
CREATE TRIGGER service_control_results_no_delete BEFORE DELETE ON service_control_results
BEGIN SELECT RAISE(ABORT,'a control cleanup result is retained'); END;

CREATE TABLE service_control_report_ledger (
 control_id TEXT NOT NULL,
 revision INTEGER NOT NULL,
 report_key TEXT NOT NULL CHECK(length(report_key) BETWEEN 1 AND 128),
 service_id TEXT NOT NULL,
 service_session_id TEXT NOT NULL,
 request_digest_sha256 BLOB NOT NULL CHECK(length(request_digest_sha256)=32),
 application TEXT NOT NULL CHECK(application IN ('applied','duplicate','conflict_recorded')),
 body_json TEXT NOT NULL CHECK(json_valid(body_json)),
 received_at_us INTEGER NOT NULL CHECK(received_at_us>=0),
 PRIMARY KEY(control_id,revision,report_key),
 FOREIGN KEY(control_id,revision) REFERENCES service_control_results(control_id,revision) ON DELETE RESTRICT
) STRICT;
CREATE TRIGGER service_control_report_ledger_no_update BEFORE UPDATE ON service_control_report_ledger
BEGIN SELECT RAISE(ABORT,'a control report ledger row is immutable'); END;
CREATE TRIGGER service_control_report_ledger_no_delete BEFORE DELETE ON service_control_report_ledger
BEGIN SELECT RAISE(ABORT,'a control report ledger row is retained'); END;

-- A different result under a new key is retained, one row per
-- (control, revision, key), and never changes the stored result.
CREATE TABLE service_control_report_conflicts (
 control_id TEXT NOT NULL,
 revision INTEGER NOT NULL,
 report_key TEXT NOT NULL,
 service_session_id TEXT NOT NULL,
 result_json TEXT NOT NULL CHECK(json_valid(result_json) AND json_type(result_json)='object'),
 created_at_us INTEGER NOT NULL CHECK(created_at_us>=0),
 PRIMARY KEY(control_id,revision,report_key),
 FOREIGN KEY(control_id,revision,report_key) REFERENCES service_control_report_ledger(control_id,revision,report_key) ON DELETE RESTRICT
) STRICT;
CREATE TRIGGER service_control_report_conflicts_no_update BEFORE UPDATE ON service_control_report_conflicts
BEGIN SELECT RAISE(ABORT,'a control report conflict is immutable'); END;
CREATE TRIGGER service_control_report_conflicts_no_delete BEFORE DELETE ON service_control_report_conflicts
BEGIN SELECT RAISE(ABORT,'a control report conflict is retained'); END;
