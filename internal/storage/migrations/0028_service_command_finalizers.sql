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
 obligation_id TEXT NOT NULL UNIQUE,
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

-- The earlier conflict table is replaced by service_control_report_conflicts.
DROP TABLE control_result_conflicts;

-- A dismissal control that already has a final result carries the earlier
-- summary shape. Convert it to the one cleanup result and record it as its
-- revision's result, so reads and later reports see a single shape.
INSERT INTO service_control_results(control_id,revision,service_id,kind,outcome,result_json,report_key,service_session_id,created_at_us)
SELECT c.control_id,1,b.service_id,'dismissal',
 CASE WHEN json_extract(c.result_json,'$.deletion')='unsupported' THEN 'partial' ELSE 'cleaned' END,
 json_object('revision',1,'kind','dismissal',
  'outcome',CASE WHEN json_extract(c.result_json,'$.deletion')='unsupported' THEN 'partial' ELSE 'cleaned' END,
  'links',(SELECT json_group_array(json(item)) FROM (
    SELECT json_object('resource','native_session','resource_id',c.binding_id,'action','retain','disposition','satisfied','item_state','retained',
     'subject',json_object('namespace',json_extract(c.result_json,'$.native_session.subject_namespace'),'value',json_extract(c.result_json,'$.native_session.subject_value'))) item, 1 position
    WHERE json_extract(c.result_json,'$.native_session.state')='retained'
    UNION ALL
    SELECT json_object('resource','native_session','resource_id',c.binding_id,'action','delete','disposition','not_performed','item_state','unsupported',
     'reason','native session deletion is unsupported'), 2
    WHERE json_extract(c.result_json,'$.deletion')='unsupported'
    ORDER BY position))),
 'migrated-summary','',c.created_at_us
FROM control_outbox c JOIN worker_bindings b ON b.binding_id=c.binding_id
WHERE c.result_json IS NOT NULL AND json_extract(c.result_json,'$.controller_process') IS NOT NULL;

DROP TRIGGER control_outbox_result_immutable;
UPDATE control_outbox SET result_json=(SELECT r.result_json FROM service_control_results r WHERE r.control_id=control_outbox.control_id AND r.revision=1)
WHERE result_json IS NOT NULL AND json_extract(result_json,'$.controller_process') IS NOT NULL;
CREATE TRIGGER control_outbox_result_immutable BEFORE UPDATE OF result_json ON control_outbox
WHEN OLD.result_json IS NOT NULL AND NEW.result_json IS NOT OLD.result_json
BEGIN SELECT RAISE(ABORT, 'control result is immutable'); END;
