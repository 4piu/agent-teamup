package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sync"
)

const managerSchemaVersion = 20

// Older stores require the owner's manual migration, as for every manager
// schema. Keeping cleared identities separately survives turn-log retention.
const upgradeV20 = `CREATE TABLE cleared_conversations (
 seq INTEGER PRIMARY KEY AUTOINCREMENT,
 binding_id TEXT NOT NULL REFERENCES bindings(id),
 native_locator TEXT NOT NULL,
 UNIQUE(binding_id,native_locator));`

// schemaV9 is the last pre-migrator schema, retained for exact validation and
// fresh creation. No IF NOT EXISTS statements can silently repair a bad store.
const schemaV9 = `
CREATE TABLE manager_meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), project_id TEXT NOT NULL);
CREATE TABLE bindings (
 id TEXT PRIMARY KEY, origin_command_id TEXT NOT NULL UNIQUE, profile_id TEXT NOT NULL, adapter_id TEXT NOT NULL,
 adapter_version TEXT NOT NULL, subject_namespace TEXT NOT NULL, native_locator TEXT, member_id TEXT,
 profile_snapshot BLOB NOT NULL, revision INTEGER NOT NULL CHECK(revision>0),
	 control_owner BLOB, pending_control_claim BLOB, pending_owner_release BLOB,
	 desired_running INTEGER NOT NULL DEFAULT 0 CHECK(desired_running IN (0,1)),
	 desired_source_acquisition_id TEXT, recovery_attempt_consumed INTEGER NOT NULL DEFAULT 0 CHECK(recovery_attempt_consumed IN (0,1)),
	 service_id TEXT, enablement_revision INTEGER NOT NULL DEFAULT 0, intentional_stop_count INTEGER NOT NULL DEFAULT 0,
 pause_state TEXT NOT NULL DEFAULT 'none', pause_command_id TEXT, pause_token TEXT,
 pause_fence_expected_revision INTEGER NOT NULL DEFAULT -1, pause_fence_revision INTEGER NOT NULL DEFAULT 0,
 binding_state TEXT NOT NULL, conversation_state TEXT NOT NULL, controller_state TEXT NOT NULL,
 turn_state TEXT NOT NULL, attachment_state TEXT NOT NULL, availability_code TEXT NOT NULL,
 availability_observed_at TEXT, availability_retry_at TEXT, availability_summary TEXT,
 effective_model TEXT, effective_reasoning_effort TEXT, effective_sandbox TEXT,
 effective_account_context TEXT, effective_settings_observed_at TEXT,
	 requested_model TEXT, requested_reasoning_effort TEXT, requested_sandbox TEXT,
	 requested_account_context TEXT,
 active_command_id TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 last_acquired_at TEXT,last_released_at TEXT,last_online_at TEXT,last_failure_at TEXT,
 last_failure_code TEXT,last_failure_summary TEXT);
CREATE UNIQUE INDEX bindings_native_identity ON bindings(adapter_id,subject_namespace,native_locator) WHERE native_locator IS NOT NULL;
CREATE TABLE journals (
 command_id TEXT PRIMARY KEY, input_digest TEXT NOT NULL, operation TEXT NOT NULL, binding_id TEXT NOT NULL REFERENCES bindings(id),
 target_revision INTEGER NOT NULL, phase TEXT NOT NULL, correlation_key TEXT, terminal TEXT NOT NULL DEFAULT '', result BLOB,
 failure_code TEXT NOT NULL DEFAULT '', failure_summary TEXT NOT NULL DEFAULT '', resulting_revision INTEGER NOT NULL DEFAULT 0,
	 report_pending INTEGER NOT NULL DEFAULT 0 CHECK(report_pending IN (0,1)),
	 origin TEXT NOT NULL DEFAULT 'core_command' CHECK(origin IN ('core_command','manager_recovery')),
	 source_acquisition_id TEXT, service_id TEXT, enablement_revision INTEGER NOT NULL DEFAULT 0,
	 intentional_stop_count INTEGER NOT NULL DEFAULT 0, has_service_context INTEGER NOT NULL DEFAULT 0 CHECK(has_service_context IN (0,1)),
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE native_processes (
 binding_id TEXT PRIMARY KEY REFERENCES bindings(id), command_id TEXT NOT NULL REFERENCES journals(command_id),
 acquisition_id TEXT NOT NULL, identity BLOB NOT NULL, exited INTEGER NOT NULL DEFAULT 0 CHECK(exited IN (0,1)));
CREATE INDEX bindings_created ON bindings(created_at,id);`

const upgradeV10 = `ALTER TABLE bindings ADD COLUMN local_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE journals ADD COLUMN captured_epochs BLOB;
ALTER TABLE journals ADD COLUMN op_epoch INTEGER NOT NULL DEFAULT 0;`

const upgradeV11 = `CREATE TABLE binding_reservations (
 binding_id TEXT PRIMARY KEY, command_id TEXT NOT NULL UNIQUE, input_digest TEXT NOT NULL,
 operation TEXT NOT NULL CHECK(operation IN ('worker.spawn','worker.enroll')),
 profile_id TEXT NOT NULL, adapter_id TEXT NOT NULL, subject_namespace TEXT NOT NULL,
 native_locator TEXT,
 state TEXT NOT NULL CHECK(state IN ('reserved','registered','launch_attempted','consumed','failed','launch_unresolved')),
 registered_member_id TEXT, registered_member_epoch INTEGER,
 attempt_started_at TEXT, attempt_hash TEXT, process_evidence BLOB,
 no_process_started INTEGER NOT NULL DEFAULT 0 CHECK(no_process_started IN (0,1)),
 terminal_code TEXT NOT NULL DEFAULT '', terminal_summary TEXT NOT NULL DEFAULT '',
 report_pending INTEGER NOT NULL DEFAULT 0 CHECK(report_pending IN (0,1)),
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK((registered_member_id IS NULL) = (registered_member_epoch IS NULL)),
 CHECK(registered_member_epoch IS NULL OR registered_member_epoch >= 1),
 CHECK(operation != 'worker.spawn' OR registered_member_id IS NULL),
 CHECK(state != 'consumed' OR process_evidence IS NOT NULL),
 CHECK(no_process_started = 0 OR (state='failed' AND process_evidence IS NULL)),
 CHECK(report_pending = 0 OR state IN ('failed','launch_unresolved')),
 CHECK((operation = 'worker.enroll') = (native_locator IS NOT NULL)),
 CHECK((attempt_started_at IS NULL) = (attempt_hash IS NULL)),
 CHECK(attempt_hash IS NULL OR length(attempt_hash) = 64),
 CHECK(state NOT IN ('launch_attempted','consumed','launch_unresolved') OR attempt_started_at IS NOT NULL));
CREATE UNIQUE INDEX binding_reservations_native_identity
 ON binding_reservations(adapter_id,subject_namespace,native_locator)
 WHERE native_locator IS NOT NULL AND state IN ('reserved','registered','launch_attempted','launch_unresolved');
CREATE TABLE probe_attempts (
 probe_id TEXT PRIMARY KEY, adapter_id TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('attempted','closed','unresolved')),
 process_evidence BLOB, started_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 no_process_started INTEGER NOT NULL DEFAULT 0 CHECK(no_process_started IN (0,1)),
 CHECK(no_process_started = 0 OR (state='closed' AND process_evidence IS NULL)),
CHECK(state != 'closed' OR process_evidence IS NOT NULL OR no_process_started=1));
CREATE TABLE worker_launch_attempts (
 attempt_id TEXT PRIMARY KEY, binding_id TEXT NOT NULL REFERENCES bindings(id),
 command_id TEXT NOT NULL REFERENCES journals(command_id),
 purpose TEXT NOT NULL CHECK(purpose IN ('worker','inspection')),
 owner_hash TEXT NOT NULL CHECK(length(owner_hash)=64),
 state TEXT NOT NULL CHECK(state IN ('attempted','transferred','closed','unresolved')),
 process_evidence BLOB, started_at TEXT NOT NULL,
 no_process_started INTEGER NOT NULL DEFAULT 0 CHECK(no_process_started IN (0,1)),
 CHECK(no_process_started = 0 OR (state='closed' AND process_evidence IS NULL)),
 CHECK(state != 'transferred' OR process_evidence IS NOT NULL),
 CHECK(state != 'closed' OR process_evidence IS NOT NULL OR no_process_started=1));
CREATE UNIQUE INDEX worker_launch_attempts_inflight ON worker_launch_attempts(binding_id)
 WHERE state IN ('attempted','unresolved');
CREATE TABLE binding_registrations (
 binding_id TEXT PRIMARY KEY REFERENCES bindings(id),
 origin TEXT NOT NULL CHECK(origin IN ('spawn','enroll','legacy')),
 registered INTEGER NOT NULL CHECK(registered IN (0,1)),
 member_id TEXT, member_epoch INTEGER,
 CHECK(member_epoch IS NULL OR member_epoch >= 1),
 CHECK(member_epoch IS NULL OR member_id IS NOT NULL),
 CHECK(origin = 'legacy' OR (member_id IS NULL) = (member_epoch IS NULL)));
INSERT INTO binding_registrations(binding_id,origin,registered,member_id)
 SELECT id,'legacy',0,member_id FROM bindings;`

// upgradeV12 renames the attempt-owner columns: they hold the attempt nonce
// itself, not a hash of it. Rows written before v12 keep their old value,
// which no current attempt can match; startup recovery rotates every open
// attempt to a fresh nonce before command admission.
const upgradeV12 = `ALTER TABLE binding_reservations RENAME COLUMN attempt_hash TO attempt_nonce;
ALTER TABLE worker_launch_attempts RENAME COLUMN owner_hash TO owner_nonce;`

// upgradeV13 adds worker removal. A binding control is one remove obligation,
// from a member dismissal (consumed from the core's control outbox) or an
// operator. core_retired records the second, core-side fence. A tombstone
// refuses any later reserve, launch or registration of a removed binding;
// it has no foreign key, because a control can name a binding this store
// never finished creating. pending_reason says why an open control cannot
// advance yet, so no hold is kept without a recorded reason. reported means
// the result is final and only the exact hold release remains; released
// closes the control.
const upgradeV13 = `CREATE TABLE binding_controls (
 control_id TEXT PRIMARY KEY, binding_id TEXT NOT NULL,
 source TEXT NOT NULL CHECK(source IN ('dismissal','operator')),
 options_json TEXT NOT NULL, received_at TEXT NOT NULL,
 core_retired INTEGER NOT NULL DEFAULT 0 CHECK(core_retired IN (0,1)),
 state TEXT NOT NULL CHECK(state IN ('pending','proved','reported','released')),
 result_json TEXT, pending_reason TEXT, updated_at TEXT NOT NULL,
 CHECK(state = 'pending' OR (core_retired = 1 AND result_json IS NOT NULL)));
CREATE INDEX binding_controls_open ON binding_controls(binding_id) WHERE state != 'released';
CREATE TABLE binding_tombstones (binding_id TEXT PRIMARY KEY, removed_at TEXT NOT NULL);`

// upgradeV14 adds P3b cleanup (plan 2026-10-11-p3b, B0 manager wire). A
// control is an obligation with a scope: binding (dismissal, operator remove,
// cancel) or operation (abandon). Each revision has an immutable decision and
// result. Cleanup resources are keyed by identity, shared by the obligations
// linked to them; each link carries its own required action and disposition,
// so closing one link never closes another obligation. Proofs come from exact
// attempts; an effect attempt in flight or uncertain reserves its resource
// and action. cleanup_sequence orders links, attempts and proofs without
// wall-clock comparison. A v13 store is never upgraded by this binary: the
// owner migrates it by hand (D8), and fresh stores are created directly.
const upgradeV14 = `CREATE TABLE binding_controls_v14 (
 control_id TEXT PRIMARY KEY,
 source TEXT NOT NULL CHECK(source IN ('dismissal','operator','cancel','abandon')),
 scope TEXT NOT NULL CHECK(scope IN ('binding','operation')),
 binding_id TEXT, target_command_id TEXT,
 operation_version INTEGER NOT NULL CHECK(operation_version >= 1),
 request_digest TEXT NOT NULL, options_json TEXT NOT NULL, hold_id TEXT NOT NULL,
 current_revision INTEGER NOT NULL DEFAULT 1 CHECK(current_revision >= 1),
 core_retired INTEGER NOT NULL DEFAULT 0 CHECK(core_retired IN (0,1)),
 state TEXT NOT NULL CHECK(state IN ('pending','final','reported','released')),
 pending_reason TEXT, received_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 decision_reported INTEGER NOT NULL DEFAULT 0 CHECK(decision_reported IN (0,1)),
 CHECK(scope = 'operation' OR binding_id IS NOT NULL),
 CHECK(source NOT IN ('cancel','abandon') OR target_command_id IS NOT NULL),
 CHECK((source = 'abandon') = (scope = 'operation')));
INSERT INTO binding_controls_v14(control_id,source,scope,binding_id,target_command_id,operation_version,request_digest,options_json,hold_id,
 current_revision,core_retired,state,pending_reason,received_at,updated_at,decision_reported)
 SELECT control_id,source,'binding',binding_id,NULL,1,'',options_json,'ctl:'||control_id,1,core_retired,
 CASE state WHEN 'proved' THEN 'final' ELSE state END,pending_reason,received_at,updated_at,1 FROM binding_controls;
CREATE TABLE obligation_results (
 control_id TEXT NOT NULL REFERENCES binding_controls_v14(control_id), revision INTEGER NOT NULL CHECK(revision >= 1),
 decision TEXT NOT NULL CHECK(decision IN ('admitted','not_applicable','no_op')),
 outcome TEXT CHECK(outcome IN ('cleaned','partial')),
 result_json TEXT, decided_at TEXT NOT NULL, finalized_at TEXT,
 upgrade_request TEXT,
 PRIMARY KEY(control_id, revision),
 CHECK(decision = 'admitted' OR outcome IS NULL),
 CHECK((outcome IS NULL) = (finalized_at IS NULL)));
INSERT INTO obligation_results(control_id,revision,decision,outcome,result_json,decided_at,finalized_at)
 SELECT control_id,1,'admitted',
 CASE WHEN state='pending' THEN NULL WHEN json_extract(result_json,'$.deletion')='unsupported' THEN 'partial' ELSE 'cleaned' END,
 result_json,received_at,CASE WHEN state='pending' THEN NULL ELSE updated_at END FROM binding_controls;
DROP INDEX binding_controls_open;
DROP TABLE binding_controls;
ALTER TABLE binding_controls_v14 RENAME TO binding_controls;
CREATE INDEX binding_controls_open ON binding_controls(binding_id) WHERE state != 'released';
CREATE INDEX binding_controls_target ON binding_controls(target_command_id) WHERE target_command_id IS NOT NULL;
CREATE TABLE cleanup_sequence (singleton INTEGER PRIMARY KEY CHECK(singleton=1), next INTEGER NOT NULL CHECK(next >= 1));
INSERT INTO cleanup_sequence(singleton,next) VALUES(1,1);
CREATE TABLE cleanup_resources (
 resource_id TEXT PRIMARY KEY,
 kind TEXT NOT NULL CHECK(kind IN ('controller','process','launch_attempt','reservation','native_session','captured_creator','inspection','native_disposition_request')),
 identity TEXT NOT NULL,
 transferred INTEGER NOT NULL DEFAULT 0 CHECK(transferred IN (0,1)),
 fence INTEGER NOT NULL DEFAULT 1 CHECK(fence IN (0,1)),
 pending_reason TEXT, updated_at TEXT NOT NULL,
 UNIQUE(kind, identity));
CREATE TABLE cleanup_attempts (
 attempt_id TEXT PRIMARY KEY, resource_id TEXT NOT NULL REFERENCES cleanup_resources(resource_id),
 action TEXT NOT NULL CHECK(action IN ('stop','settle','retain','archive','delete')),
 mode TEXT NOT NULL CHECK(mode IN ('effect','observation')),
 state TEXT NOT NULL CHECK(state IN ('in_flight','succeeded','failed','uncertain')),
 started_seq INTEGER NOT NULL, started_at TEXT NOT NULL, ended_at TEXT, evidence_json TEXT);
CREATE UNIQUE INDEX cleanup_attempts_effect_reserved ON cleanup_attempts(resource_id, action)
 WHERE mode = 'effect' AND state IN ('in_flight','uncertain');
CREATE TABLE resource_proofs (
 proof_id TEXT PRIMARY KEY, resource_id TEXT NOT NULL REFERENCES cleanup_resources(resource_id),
 action TEXT NOT NULL CHECK(action IN ('stop','settle','retain','archive','delete')),
 attempt_id TEXT REFERENCES cleanup_attempts(attempt_id),
 observed_seq INTEGER NOT NULL, evidence_json TEXT NOT NULL, observed_at TEXT NOT NULL);
CREATE INDEX resource_proofs_lookup ON resource_proofs(resource_id, action, observed_seq);
CREATE TABLE obligation_links (
 control_id TEXT NOT NULL, revision INTEGER NOT NULL,
 resource_id TEXT NOT NULL REFERENCES cleanup_resources(resource_id),
 required_action TEXT NOT NULL CHECK(required_action IN ('stop','settle','retain','archive','delete')),
 disposition TEXT NOT NULL DEFAULT 'pending' CHECK(disposition IN ('pending','satisfied','transferred','unresolved_by_operator','not_performed')),
 created_seq INTEGER NOT NULL,
 satisfied_by_proof_id TEXT REFERENCES resource_proofs(proof_id),
 closed_at TEXT, close_confirmation TEXT, updated_at TEXT NOT NULL,
 PRIMARY KEY(control_id, revision, resource_id),
 FOREIGN KEY(control_id, revision) REFERENCES obligation_results(control_id, revision),
 CHECK((disposition = 'satisfied') = (satisfied_by_proof_id IS NOT NULL)),
 CHECK((disposition = 'unresolved_by_operator') = (closed_at IS NOT NULL)));
CREATE INDEX obligation_links_resource ON obligation_links(resource_id) WHERE disposition = 'pending';
CREATE TABLE late_evidence (
 evidence_id TEXT PRIMARY KEY, resource_id TEXT, control_id TEXT,
 kind TEXT NOT NULL, evidence_json TEXT NOT NULL, action TEXT NOT NULL, received_at TEXT NOT NULL);
ALTER TABLE journals ADD COLUMN captured_local_epoch INTEGER;
ALTER TABLE journals ADD COLUMN core_authority_epoch INTEGER;
ALTER TABLE journals ADD COLUMN request_outcome TEXT
 CHECK(request_outcome IS NULL OR request_outcome IN ('succeeded','failed','cancelled','forced'));
UPDATE journals SET captured_local_epoch=(SELECT local_epoch FROM bindings WHERE id=journals.binding_id);
INSERT OR IGNORE INTO cleanup_resources(resource_id,kind,identity,updated_at)
 SELECT 'res_'||lower(hex(randomblob(16))),'captured_creator',j.command_id,c.updated_at FROM binding_controls c
 JOIN journals j ON j.binding_id=c.binding_id AND j.terminal NOT IN ('succeeded','failed') WHERE c.state='pending'
 UNION ALL SELECT 'res_'||lower(hex(randomblob(16))),'launch_attempt',a.attempt_id,c.updated_at FROM binding_controls c
 JOIN worker_launch_attempts a ON a.binding_id=c.binding_id AND a.state IN ('attempted','unresolved') WHERE c.state='pending'
 UNION ALL SELECT 'res_'||lower(hex(randomblob(16))),'reservation',r.command_id,c.updated_at FROM binding_controls c
 JOIN binding_reservations r ON r.binding_id=c.binding_id AND r.state IN ('reserved','registered','launch_attempted','launch_unresolved') WHERE c.state='pending';
INSERT INTO obligation_links(control_id,revision,resource_id,required_action,created_seq,updated_at)
 SELECT c.control_id,1,x.resource_id,'settle',0,c.updated_at FROM binding_controls c JOIN cleanup_resources x ON
 (x.kind='captured_creator' AND x.identity IN (SELECT command_id FROM journals WHERE binding_id=c.binding_id AND terminal NOT IN ('succeeded','failed')))
 OR (x.kind='launch_attempt' AND x.identity IN (SELECT attempt_id FROM worker_launch_attempts WHERE binding_id=c.binding_id AND state IN ('attempted','unresolved')))
 OR (x.kind='reservation' AND x.identity IN (SELECT command_id FROM binding_reservations WHERE binding_id=c.binding_id
   AND state IN ('reserved','registered','launch_attempted','launch_unresolved')))
 WHERE c.state='pending';
CREATE TRIGGER journals_capture_local_epoch AFTER INSERT ON journals WHEN NEW.captured_local_epoch IS NULL
BEGIN UPDATE journals SET captured_local_epoch=(SELECT local_epoch FROM bindings WHERE id=NEW.binding_id) WHERE command_id=NEW.command_id; END;
CREATE TABLE operation_reconciliations (
 command_id TEXT PRIMARY KEY REFERENCES journals(command_id),
 route TEXT NOT NULL, target_json TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('pending','blocked','resolved','superseded')),
 reason TEXT, attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at TEXT,
 classification TEXT CHECK(classification IN ('proved_success','proved_failure','definite_no_effect','unresolved')),
 evidence_json TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK((state = 'resolved') = (classification IS NOT NULL)));
CREATE INDEX operation_reconciliations_due ON operation_reconciliations(next_attempt_at) WHERE state = 'pending';
CREATE TABLE inspection_attempts (
 attempt_id TEXT PRIMARY KEY, command_id TEXT REFERENCES journals(command_id),
 purpose TEXT NOT NULL DEFAULT 'observation' CHECK(purpose IN ('observation','disposition')),
 control_id TEXT, control_revision INTEGER,
 binding_id TEXT, target_json TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('attempted','closed','unresolved')),
 launched INTEGER NOT NULL DEFAULT 0 CHECK(launched IN (0,1)),
 process_evidence TEXT, attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at TEXT,
 started_at TEXT NOT NULL, ended_at TEXT,
 CHECK((purpose = 'observation') = (command_id IS NOT NULL)),
 CHECK((purpose = 'disposition') = (control_id IS NOT NULL)));
CREATE TABLE operation_reports (
 report_key TEXT PRIMARY KEY,
 command_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('ordinary','reconciliation','recovery','cancellation')),
 effect_epoch INTEGER, body_json TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','acknowledged')),
 application TEXT CHECK(application IN ('applied','duplicate','late_evidence','conflict_recorded')),
 attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at TEXT,
 created_at TEXT NOT NULL, acknowledged_at TEXT,
 CHECK((state = 'acknowledged') = (application IS NOT NULL)));
CREATE UNIQUE INDEX operation_reports_ordinary ON operation_reports(command_id) WHERE kind = 'ordinary';
CREATE UNIQUE INDEX operation_reports_recovery ON operation_reports(command_id) WHERE kind = 'recovery';
ALTER TABLE binding_reservations ADD COLUMN core_authority_epoch INTEGER;
CREATE TABLE native_ownerships (
 adapter_id TEXT NOT NULL, store_scope TEXT NOT NULL, locator TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('owned','released','archiving','archived','deleting','deleted')),
 binding_id TEXT NOT NULL, revision INTEGER NOT NULL CHECK(revision > 0),
 claim_control_id TEXT, claim_revision INTEGER,
 prior_state TEXT, prior_binding_id TEXT, prior_fence INTEGER, prior_revision INTEGER,
 updated_at TEXT NOT NULL,
 PRIMARY KEY(adapter_id, store_scope, locator),
 CHECK(state NOT IN ('archiving','deleting') OR claim_control_id IS NOT NULL));
CREATE TABLE native_ownership_history (
 history_id INTEGER PRIMARY KEY AUTOINCREMENT,
 adapter_id TEXT NOT NULL, store_scope TEXT NOT NULL, locator TEXT NOT NULL,
 from_state TEXT, to_state TEXT NOT NULL, binding_id TEXT NOT NULL,
 control_id TEXT, control_revision INTEGER, revision INTEGER NOT NULL, recorded_at TEXT NOT NULL);
DROP INDEX bindings_native_identity;
CREATE UNIQUE INDEX bindings_native_identity ON bindings(adapter_id,subject_namespace,native_locator)
 WHERE native_locator IS NOT NULL AND binding_state != 'removed';
CREATE INDEX operation_reports_due ON operation_reports(next_attempt_at) WHERE state = 'pending';
INSERT INTO operation_reports(report_key,command_id,kind,effect_epoch,body_json,created_at)
 SELECT 'rpt_ord_'||command_id,command_id,'ordinary',core_authority_epoch,
 json_object('terminal',terminal,'code',failure_code,'summary',failure_summary,
   'result',CASE WHEN result IS NULL OR result='' THEN NULL ELSE json(CAST(result AS TEXT)) END),updated_at
 FROM journals WHERE origin='core_command' AND report_pending=1 AND terminal IN ('succeeded','failed');
UPDATE journals SET report_pending=0 WHERE report_pending=1;
INSERT INTO operation_reconciliations(command_id,route,target_json,state,reason,created_at,updated_at)
 SELECT j.command_id,b.adapter_id,'{}','blocked','target_not_recorded_before_p3b',j.updated_at,j.updated_at
 FROM journals j JOIN bindings b ON b.id=j.binding_id WHERE j.origin='core_command' AND j.terminal='outcome_unknown';`

// upgradeV15 adds the turn log: one metadata record per native prompt
// submission (never the prompt or reply text), and the payload of a direct
// message while its delivery is pending or uncertain. The payload row is the
// only place text is kept, and it is deleted at the boundaries the manager
// defines. A v14 store is migrated by hand like the earlier ones; fresh
// stores are created directly.
const upgradeV15 = `CREATE TABLE manager_turns (
 seq INTEGER PRIMARY KEY AUTOINCREMENT,
 turn_id TEXT NOT NULL UNIQUE CHECK(length(turn_id)=30 AND substr(turn_id,1,4)='trn_'),
 binding_id TEXT NOT NULL REFERENCES bindings(id),
 member_id TEXT,
 native_session_id TEXT NOT NULL CHECK(native_session_id<>''),
 trigger TEXT NOT NULL CHECK(trigger IN ('wake','direct','onboarding')),
 direct_message_id TEXT, native_input_id TEXT, onboarding_correlation TEXT, author_member_id TEXT,
 text_sha256 TEXT NOT NULL CHECK(length(text_sha256)=64), text_bytes INTEGER NOT NULL CHECK(text_bytes>=0),
 native_key TEXT, native_turn_id TEXT,
 control_events TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(control_events) AND json_type(control_events)='array'),
 state TEXT NOT NULL CHECK(state IN ('pending','submitted','ended','rejected','cancelled_before_submit')),
 disposition TEXT CHECK(disposition IS NULL OR disposition IN ('completed','failed','cancelled','timed_out','connection_lost','unmapped')),
 native_terminal TEXT, error TEXT, reject_reason TEXT,
 created_at TEXT NOT NULL, submitted_at TEXT, started_at TEXT, ended_at TEXT,
 CHECK((state='ended') = (disposition IS NOT NULL)),
 CHECK((state IN ('rejected','cancelled_before_submit')) = (reject_reason IS NOT NULL)),
 CHECK(state IN ('pending','cancelled_before_submit') OR submitted_at IS NOT NULL),
 CHECK((state='ended') = (ended_at IS NOT NULL)),
 CHECK((trigger='direct') = (direct_message_id IS NOT NULL)),
 CHECK((trigger='direct') = (author_member_id IS NOT NULL)),
 CHECK((trigger='onboarding') = (onboarding_correlation IS NOT NULL)),
 CHECK(trigger<>'onboarding' OR native_input_id IS NULL),
 CHECK(trigger='direct' OR state NOT IN ('pending','cancelled_before_submit')));
CREATE UNIQUE INDEX manager_turns_input ON manager_turns(binding_id,native_input_id) WHERE native_input_id IS NOT NULL AND state<>'rejected';
CREATE UNIQUE INDEX manager_turns_key ON manager_turns(binding_id,native_key) WHERE native_key IS NOT NULL AND state<>'rejected';
CREATE UNIQUE INDEX manager_turns_onboarding ON manager_turns(binding_id,onboarding_correlation) WHERE onboarding_correlation IS NOT NULL;
CREATE INDEX manager_turns_binding ON manager_turns(binding_id,seq);
CREATE INDEX manager_turns_open ON manager_turns(binding_id) WHERE state IN ('pending','submitted');
CREATE TABLE manager_direct_messages (
 direct_message_id TEXT PRIMARY KEY CHECK(length(direct_message_id)=31 AND substr(direct_message_id,1,5)='chat_'),
 turn_id TEXT NOT NULL UNIQUE REFERENCES manager_turns(turn_id),
 binding_id TEXT NOT NULL REFERENCES bindings(id),
 author_member_id TEXT NOT NULL,
 native_input_id TEXT NOT NULL,
 text_sha256 TEXT NOT NULL CHECK(length(text_sha256)=64),
 text TEXT NOT NULL CHECK(text<>''),
 attempt_state TEXT NOT NULL CHECK(attempt_state IN ('queued','attempting','uncertain')),
 attempted_at TEXT, created_at TEXT NOT NULL,
 CHECK((attempt_state='queued') = (attempted_at IS NULL)));
CREATE INDEX manager_direct_messages_queue ON manager_direct_messages(binding_id,created_at) WHERE attempt_state='queued';`

// upgradeV16 adds the direct-message submission: the text exactly as it was
// sent (header and author's text, kept with the payload so an idempotent send
// can repeat it), and the caller's idempotency keys. A key record holds no
// content: a digest of the request and the turn it made. A v15 store is
// migrated by hand like the earlier ones; fresh stores are created directly.
const upgradeV16 = `ALTER TABLE manager_direct_messages ADD COLUMN submitted_text TEXT CHECK(submitted_text IS NULL OR submitted_text<>'');
CREATE TABLE manager_direct_requests (
 author_member_id TEXT NOT NULL, idempotency_key TEXT NOT NULL, request_digest TEXT NOT NULL CHECK(length(request_digest)=64),
 binding_id TEXT NOT NULL REFERENCES bindings(id), turn_id TEXT NOT NULL, created_at TEXT NOT NULL,
 PRIMARY KEY(author_member_id,idempotency_key));
CREATE INDEX manager_direct_requests_turn ON manager_direct_requests(turn_id);`

const upgradeV17 = `ALTER TABLE manager_direct_messages RENAME TO manager_direct_messages_v16;
CREATE TABLE manager_direct_messages (
 direct_message_id TEXT PRIMARY KEY CHECK(length(direct_message_id)=31 AND substr(direct_message_id,1,5)='chat_'),
 turn_id TEXT NOT NULL UNIQUE REFERENCES manager_turns(turn_id),
 binding_id TEXT NOT NULL REFERENCES bindings(id),
 author_member_id TEXT NOT NULL,
 native_input_id TEXT NOT NULL,
 text_sha256 TEXT NOT NULL CHECK(length(text_sha256)=64),
 text TEXT NOT NULL CHECK(text<>''),
 attempt_state TEXT NOT NULL CHECK(attempt_state IN ('queued','attempting','admitted','uncertain')),
 attempted_at TEXT, created_at TEXT NOT NULL,
 submitted_text TEXT CHECK(submitted_text IS NULL OR submitted_text<>''),
 CHECK((attempt_state='queued') = (attempted_at IS NULL)));
INSERT INTO manager_direct_messages(direct_message_id,turn_id,binding_id,author_member_id,native_input_id,text_sha256,text,attempt_state,attempted_at,created_at,submitted_text)
 SELECT direct_message_id,turn_id,binding_id,author_member_id,native_input_id,text_sha256,text,attempt_state,attempted_at,created_at,submitted_text FROM manager_direct_messages_v16;
DROP TABLE manager_direct_messages_v16;
CREATE INDEX manager_direct_messages_queue ON manager_direct_messages(binding_id,created_at) WHERE attempt_state='queued';`

const upgradeV18 = `ALTER TABLE manager_turns ADD COLUMN steered_into TEXT;
CREATE TABLE manager_direct_steers (
 author_member_id TEXT NOT NULL, idempotency_key TEXT NOT NULL, turn_id TEXT NOT NULL,
 mode TEXT NOT NULL DEFAULT '' CHECK(mode IN ('','steer','start')),
 outcome TEXT NOT NULL CHECK(outcome IN ('claimed','accepted','missed','uncertain')),
 reason TEXT NOT NULL DEFAULT '', steered_into TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
 PRIMARY KEY(author_member_id,idempotency_key));
CREATE INDEX manager_direct_steers_turn ON manager_direct_steers(turn_id);`

// upgradeV19 lets a report be refused for good. rejection_count is how many times the core answered 400 to the report; the
// first 400 on a success report replaces its body with a small failed one (it stays pending), and a second 400 ends in the
// new terminal state rejected_terminal, which due selection never picks. The CHECK is rebuilt, so the table is recreated.
const upgradeV19 = `CREATE TABLE operation_reports_v19 (
 report_key TEXT PRIMARY KEY,
 command_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('ordinary','reconciliation','recovery','cancellation')),
 effect_epoch INTEGER, body_json TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','acknowledged','rejected_terminal')),
 application TEXT CHECK(application IN ('applied','duplicate','late_evidence','conflict_recorded')),
 attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at TEXT,
 created_at TEXT NOT NULL, acknowledged_at TEXT,
 rejection_count INTEGER NOT NULL DEFAULT 0 CHECK(rejection_count >= 0),
 CHECK((state = 'acknowledged') = (application IS NOT NULL)));
INSERT INTO operation_reports_v19(report_key,command_id,kind,effect_epoch,body_json,state,application,attempts,next_attempt_at,created_at,acknowledged_at)
 SELECT report_key,command_id,kind,effect_epoch,body_json,state,application,attempts,next_attempt_at,created_at,acknowledged_at FROM operation_reports;
DROP TABLE operation_reports;
ALTER TABLE operation_reports_v19 RENAME TO operation_reports;
CREATE UNIQUE INDEX operation_reports_ordinary ON operation_reports(command_id) WHERE kind = 'ordinary';
CREATE UNIQUE INDEX operation_reports_recovery ON operation_reports(command_id) WHERE kind = 'recovery';
CREATE INDEX operation_reports_due ON operation_reports(next_attempt_at) WHERE state = 'pending';
`

type migrationQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type schemaObject struct {
	Kind, Name, Table, SQL string
	Columns                []schemaColumn
}

type schemaColumn struct {
	ID         int
	Name, Type string
	NotNull    int
	Default    sql.NullString
	PrimaryKey int
}

var canonicalManagerSchemas = sync.OnceValues(func() (map[int][]schemaObject, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	if _, err = db.ExecContext(ctx, schemaV9); err != nil {
		return nil, err
	}
	v9, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV10); err != nil {
		return nil, err
	}
	v10, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV11); err != nil {
		return nil, err
	}
	v11, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV12); err != nil {
		return nil, err
	}
	v12, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV13); err != nil {
		return nil, err
	}
	v13, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV14); err != nil {
		return nil, err
	}
	v14, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV15); err != nil {
		return nil, err
	}
	v15, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV16); err != nil {
		return nil, err
	}
	v16, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV17); err != nil {
		return nil, err
	}
	v17, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV18); err != nil {
		return nil, err
	}
	v18, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV19); err != nil {
		return nil, err
	}
	v19, err := managerSchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, upgradeV20); err != nil {
		return nil, err
	}
	v20, err := managerSchemaObjects(ctx, db)
	return map[int][]schemaObject{9: v9, 10: v10, 11: v11, 12: v12, 13: v13, 14: v14, 15: v15, 16: v16, 17: v17, 18: v18, 19: v19, 20: v20}, err
})

func managerSchemaObjects(ctx context.Context, q migrationQuery) ([]schemaObject, error) {
	rows, err := q.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_schema
WHERE name NOT GLOB 'sqlite_*' ORDER BY type,name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var objects []schemaObject
	for rows.Next() {
		var object schemaObject
		if err := rows.Scan(&object.Kind, &object.Name, &object.Table, &object.SQL); err != nil {
			return nil, err
		}
		objects = append(objects, object)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// Close sqlite_schema's cursor before querying columns: the manager's pool
	// deliberately has one connection, so nested queries would deadlock.
	for index := range objects {
		if objects[index].Kind != "table" {
			continue
		}
		columns, err := q.QueryContext(ctx, `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info(?) ORDER BY cid`, objects[index].Name)
		if err != nil {
			return nil, err
		}
		for columns.Next() {
			var column schemaColumn
			if err := columns.Scan(&column.ID, &column.Name, &column.Type, &column.NotNull, &column.Default, &column.PrimaryKey); err != nil {
				columns.Close()
				return nil, err
			}
			objects[index].Columns = append(objects[index].Columns, column)
		}
		if err := errors.Join(columns.Err(), columns.Close()); err != nil {
			return nil, err
		}
	}
	return objects, nil
}

func managerDSN(path string, readOnly bool) string {
	u := &url.URL{Scheme: "file", Path: path}
	params := u.Query()
	if readOnly {
		params.Set("mode", "ro")
	} else {
		params.Set("mode", "rw")
		params.Set("_txlock", "immediate")
	}
	u.RawQuery = params.Encode()
	return u.String()
}

// preflightManager never changes journal mode, repairs schema or binds a
// project. Rejection leaves the existing database untouched.
func preflightManager(ctx context.Context, path, projectID string) error {
	db, err := sql.Open("sqlite", managerDSN(path, true))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	version, err := validateManagerStore(ctx, db, projectID)
	if err == nil && version != 0 && version < managerSchemaVersion {
		// Refused here, read-only, before Open changes the journal mode.
		return ErrManualMigration{From: version, To: managerSchemaVersion}
	}
	return err
}

func validateManagerStore(ctx context.Context, q migrationQuery, projectID string) (int, error) {
	var version int
	if err := q.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return 0, err
	}
	if version != 0 && (version < 9 || version > managerSchemaVersion) {
		return 0, errors.New("state database schema is incompatible with this manager")
	}
	rows, err := q.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return 0, err
	}
	count := 0
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			rows.Close()
			return 0, err
		}
		if result != "ok" {
			rows.Close()
			return 0, errors.New("state database integrity check failed")
		}
		count++
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return 0, err
	}
	if count != 1 {
		return 0, errors.New("state database integrity check returned no definitive result")
	}
	objects, err := managerSchemaObjects(ctx, q)
	if err != nil {
		return 0, err
	}
	if version == 0 {
		if len(objects) != 0 {
			return 0, errors.New("unversioned state database is not empty")
		}
		return 0, nil
	}
	var existing string
	if err := q.QueryRowContext(ctx, `SELECT project_id FROM manager_meta WHERE singleton=1`).Scan(&existing); err != nil {
		return 0, fmt.Errorf("read state project: %w", err)
	}
	if existing != projectID {
		return 0, errors.New("state database belongs to another project")
	}
	canonical, err := canonicalManagerSchemas()
	if err != nil {
		return 0, err
	}
	if !reflect.DeepEqual(objects, canonical[version]) {
		return 0, errors.New("state database schema is incompatible with this manager")
	}
	rows, err = q.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return 0, err
	}
	if rows.Next() {
		rows.Close()
		return 0, errors.New("state database foreign key check failed")
	}
	err = errors.Join(rows.Err(), rows.Close())
	return version, err
}

type managerMigration struct {
	from, to int
	apply    func(context.Context, *sql.Tx) error
}

func managerMigrations() []managerMigration {
	return []managerMigration{{9, 10, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV10)
		return err
	}}, {10, 11, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV11)
		return err
	}}, {11, 12, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV12)
		return err
	}}, {12, 13, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV13)
		return err
	}}, {13, 14, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV14)
		return err
	}}, {14, 15, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV15)
		return err
	}}, {15, 16, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV16)
		return err
	}}, {16, 17, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV17)
		return err
	}}, {17, 18, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV18)
		return err
	}}, {18, 19, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV19)
		return err
	}}, {19, 20, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upgradeV20)
		return err
	}}}
}

func (s *Store) migrate(ctx context.Context) error { return s.migrateWith(ctx, managerMigrations()) }

func (s *Store) migrateWith(ctx context.Context, steps []managerMigration) error {
	// The write reservation is acquired before revalidation (_txlock=immediate).
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	version, err := validateManagerStore(ctx, tx, s.projectID)
	if err != nil {
		return err
	}
	if version != 0 && version < managerSchemaVersion {
		// D8: an existing store is never upgraded by this binary.
		return ErrManualMigration{From: version, To: managerSchemaVersion}
	}
	if version == 0 {
		if _, err := tx.ExecContext(ctx, schemaV9); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO manager_meta(singleton,project_id) VALUES(1,?)`, s.projectID); err != nil {
			return err
		}
		// Create latest directly in one transaction: no committed v9 or interim
		// project binding is exposed for a fresh store.
		version = 9
	}
	for version < managerSchemaVersion {
		found := false
		for _, step := range steps {
			if step.from != version {
				continue
			}
			if step.to != version+1 {
				return errors.New("state migration sequence is invalid")
			}
			if err := step.apply(ctx, tx); err != nil {
				return fmt.Errorf("migrate manager %d to %d: %w", step.from, step.to, err)
			}
			version = step.to
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
				return err
			}
			found = true
			break
		}
		if !found {
			return errors.New("state migration step is missing")
		}
	}
	if _, err := validateManagerStore(ctx, tx, s.projectID); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrManualMigration refuses a store whose schema predates this manager. The
// owner migrates it by hand (backup, rehearsal on a copy, then the live
// store), following the P3b manager migration procedure; nothing is changed.
type ErrManualMigration struct{ From, To int }

func (e ErrManualMigration) Error() string {
	return fmt.Sprintf("state database schema %d predates this manager (schema %d); migrate it by hand following the P3b manager store procedure, after a backup", e.From, e.To)
}
