package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

const finalityService = "svc_00000000000000000000000000"
const finalitySession = "ses_00000000000000000000000004"

func insertFinalityService(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `INSERT INTO plugin_enablements(plugin_id,component_kind,service_id,enabled,
approved_registration_path,approved_registration_revision,revision,created_at_us,updated_at_us)
VALUES('fixture.finality','service',?,1,'/fixture/manifest.json',1,1,1,1)`, finalityService)
	mustExec(t, db, `INSERT INTO plugin_service_sessions(session_id,service_id,enablement_revision,
server_instance_id,status,issued_at_us,last_renewed_at_us,expires_at_us)
VALUES(?,?,1,'instance','active',1,1,100)`, finalitySession, finalityService)
}

func insertFinalityCommand(t *testing.T, db *sql.DB, index int, state string) string {
	t.Helper()
	id := fmt.Sprintf("cmd_%026d", index)
	var dispatched, terminal, code, summary, result, reporter, cutoff any
	epoch := 1
	if state != "accepted" && state != "cancelled" {
		dispatched = 2
	}
	if state != "accepted" && state != "dispatched" && state != "cancelling" {
		terminal, code, summary = 3, "observed", "recorded outcome"
	}
	if state == "succeeded" || state == "failed" {
		reporter = finalitySession
	}
	if state == "succeeded" {
		result = `{"value":"original"}`
	}
	if state == "cancelling" || state == "forced" {
		epoch, cutoff = 2, "cancel"
	}
	mustExec(t, db, `INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,
operation_id,operation_version,operation_destructive,arguments_json,result_schema_json,
requester_role,requester_scope,idempotency_key,request_digest_sha256,state,
created_at_us,updated_at_us,dispatched_at_us,terminal_at_us,terminal_code,terminal_summary,
result_json,reporting_session_id,effect_epoch,effect_cutoff_reason)
VALUES(?,?,?,'echo',1,1,'{}','{}','operator','operator',?,zeroblob(32),?,1,3,?,?,?,?,?,?,?,?)`,
		id, finalityService, finalitySession, fmt.Sprintf("key-%d", index), state,
		dispatched, terminal, code, summary, result, reporter, epoch, cutoff)
	return id
}

func finalityDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37)).DB()
	insertFinalityService(t, db)
	return db
}

func TestServiceCommandOutcomeSeparatesFinalityFromObservation(t *testing.T) {
	db := finalityDB(t)
	for i, state := range []string{"accepted", "dispatched", "cancelling", "outcome_unknown", "succeeded", "failed", "cancelled", "forced"} {
		id := insertFinalityCommand(t, db, i+1, state)
		var outcome sql.NullString
		if err := db.QueryRow(`SELECT request_outcome FROM plugin_service_commands WHERE command_id=?`, id).Scan(&outcome); err != nil {
			t.Fatal(err)
		}
		wantFinal := i >= 4
		if outcome.Valid != wantFinal || wantFinal && outcome.String != state {
			t.Fatalf("state=%s outcome=%+v", state, outcome)
		}
		expectConstraint(t, db, `UPDATE plugin_service_commands SET request_outcome='forced' WHERE command_id=?`, id)
	}
}

func TestServiceCommandFinalityAllowsRefinementAndForcing(t *testing.T) {
	for _, target := range []string{"succeeded", "failed"} {
		t.Run("unknown_to_"+target, func(t *testing.T) {
			db := finalityDB(t)
			id := insertFinalityCommand(t, db, 1, "outcome_unknown")
			var result any
			if target == "succeeded" {
				result = `{"proof":"late"}`
			}
			mustExec(t, db, `UPDATE plugin_service_commands SET state=?,reporting_session_id=?,result_json=? WHERE command_id=?`,
				target, finalitySession, result, id)
			assertSingleText(t, db, `SELECT request_outcome FROM plugin_service_commands`, target)
		})
	}
	for _, from := range []string{"accepted", "dispatched", "cancelling", "outcome_unknown"} {
		t.Run(from+"_to_forced", func(t *testing.T) {
			db := finalityDB(t)
			id := insertFinalityCommand(t, db, 1, from)
			mustExec(t, db, `UPDATE plugin_service_commands SET state='forced',effect_epoch=effect_epoch+1,
effect_cutoff_reason='abandon',terminal_at_us=3,terminal_code='forced',terminal_summary='request abandoned'
WHERE command_id=?`, id)
			assertSingleText(t, db, `SELECT request_outcome FROM plugin_service_commands`, "forced")
		})
	}
}

func TestServiceCommandFinalOutcomeIsImmutableButMetadataCanAdvance(t *testing.T) {
	for _, state := range []string{"succeeded", "failed", "cancelled", "forced"} {
		t.Run(state, func(t *testing.T) {
			db := finalityDB(t)
			id := insertFinalityCommand(t, db, 1, state)
			for _, change := range []string{
				`state='accepted',dispatched_at_us=NULL,terminal_at_us=NULL,terminal_code=NULL,terminal_summary=NULL,result_json=NULL,reporting_session_id=NULL`,
				`terminal_code='changed'`, `terminal_summary='different'`, `terminal_at_us=2`,
				`dispatched_at_us=1`,
			} {
				expectConstraint(t, db, `UPDATE plugin_service_commands SET `+change+` WHERE command_id=?`, id)
			}
			if state == "succeeded" {
				expectConstraint(t, db, `UPDATE plugin_service_commands SET result_json='{"value":"different"}' WHERE command_id=?`, id)
			}
			// Finality does not lock the entire row: an independent retirement
			// cutoff and observation metadata may advance without rewriting it.
			mustExec(t, db, `UPDATE plugin_service_commands SET effect_epoch=effect_epoch+1,
effect_cutoff_reason='binding_retired',revision=revision+1,updated_at_us=4 WHERE command_id=?`, id)
			assertSingleText(t, db, `SELECT request_outcome FROM plugin_service_commands`, state)
		})
	}
}

func TestAcceptedCommandCannotRetainEffectCutoff(t *testing.T) {
	db := finalityDB(t)
	id := insertFinalityCommand(t, db, 1, "accepted")
	// A cutoff must resolve never-dispatched work in the same transaction,
	// not leave an accepted row eligible for the ordinary claim predicate.
	expectConstraint(t, db, `UPDATE plugin_service_commands SET effect_epoch=2,
effect_cutoff_reason='binding_retired' WHERE command_id=?`, id)
	assertSingleInt(t, db, `SELECT effect_epoch FROM plugin_service_commands`, 1)
	mustExec(t, db, `UPDATE plugin_service_commands SET state='forced',effect_epoch=2,
effect_cutoff_reason='abandon',terminal_at_us=3,terminal_code='forced',
terminal_summary='request abandoned' WHERE command_id=?`, id)
	assertSingleText(t, db, `SELECT request_outcome FROM plugin_service_commands`, "forced")
	assertSingleInt(t, db, `SELECT count(*) FROM plugin_service_commands WHERE state='accepted'`, 0)
}

func TestForcedCommandPreservesDispatchHistory(t *testing.T) {
	for _, from := range []string{"accepted", "dispatched"} {
		t.Run(from, func(t *testing.T) {
			db := finalityDB(t)
			id := insertFinalityCommand(t, db, 1, from)
			mustExec(t, db, `UPDATE plugin_service_commands SET state='forced',effect_epoch=2,
effect_cutoff_reason='abandon',terminal_at_us=3,terminal_code='forced',
terminal_summary='request abandoned' WHERE command_id=?`, id)
			if from == "accepted" {
				expectConstraint(t, db, `UPDATE plugin_service_commands SET dispatched_at_us=2 WHERE command_id=?`, id)
				assertSingleInt(t, db, `SELECT count(*) FROM plugin_service_commands WHERE dispatched_at_us IS NULL`, 1)
			} else {
				expectConstraint(t, db, `UPDATE plugin_service_commands SET dispatched_at_us=NULL WHERE command_id=?`, id)
				expectConstraint(t, db, `UPDATE plugin_service_commands SET dispatched_at_us=1 WHERE command_id=?`, id)
				assertSingleInt(t, db, `SELECT dispatched_at_us FROM plugin_service_commands`, 2)
			}
		})
	}
}

func TestServiceCommandEffectEpochRequiresMonotoneCutoffs(t *testing.T) {
	db := finalityDB(t)
	id := insertFinalityCommand(t, db, 1, "dispatched")
	for _, change := range []string{`effect_epoch=0`, `effect_epoch=9007199254740992`, `effect_epoch=2`, `effect_cutoff_reason='cancel'`} {
		expectConstraint(t, db, `UPDATE plugin_service_commands SET `+change+` WHERE command_id=?`, id)
	}
	mustExec(t, db, `UPDATE plugin_service_commands SET state='cancelling',effect_epoch=2,effect_cutoff_reason='cancel' WHERE command_id=?`, id)
	mustExec(t, db, `UPDATE plugin_service_commands SET effect_epoch=2,effect_cutoff_reason='cancel' WHERE command_id=?`, id)
	assertSingleInt(t, db, `SELECT effect_epoch FROM plugin_service_commands`, 2)
	for _, change := range []string{
		`effect_epoch=1,effect_cutoff_reason=NULL`,
		`effect_cutoff_reason='abandon'`, `effect_epoch=4,effect_cutoff_reason='abandon'`,
	} {
		expectConstraint(t, db, `UPDATE plugin_service_commands SET `+change+` WHERE command_id=?`, id)
	}
	// Another admitted decision can have the same category. Only the future
	// admission ledger knows whether its identity is new or an exact replay.
	mustExec(t, db, `UPDATE plugin_service_commands SET effect_epoch=3,effect_cutoff_reason='cancel' WHERE command_id=?`, id)
	assertSingleInt(t, db, `SELECT effect_epoch FROM plugin_service_commands`, 3)
	mustExec(t, db, `UPDATE plugin_service_commands SET effect_epoch=4,effect_cutoff_reason='abandon' WHERE command_id=?`, id)
	assertSingleInt(t, db, `SELECT effect_epoch FROM plugin_service_commands`, 4)
}

func TestDispatchedCancellationNeedsItsCutoffAndReportingService(t *testing.T) {
	db := finalityDB(t)
	id := insertFinalityCommand(t, db, 1, "dispatched")
	expectConstraint(t, db, `UPDATE plugin_service_commands SET state='cancelled',terminal_at_us=3,
terminal_code='cancelled',terminal_summary='native cancellation proved',reporting_session_id=? WHERE command_id=?`, finalitySession, id)
	mustExec(t, db, `UPDATE plugin_service_commands SET state='cancelling',effect_epoch=2,effect_cutoff_reason='cancel' WHERE command_id=?`, id)
	expectConstraint(t, db, `UPDATE plugin_service_commands SET state='cancelled',terminal_at_us=3,
terminal_code='cancelled',terminal_summary='native cancellation proved' WHERE command_id=?`, id)
	mustExec(t, db, `UPDATE plugin_service_commands SET state='cancelled',terminal_at_us=3,
terminal_code='cancelled',terminal_summary='native cancellation proved',reporting_session_id=? WHERE command_id=?`, finalitySession, id)
	assertSingleText(t, db, `SELECT request_outcome FROM plugin_service_commands`, "cancelled")
}

const commandHistorySQL = `SELECT json_group_array(json_object(
'sequence',creation_sequence,'id',command_id,'service',service_id,'session',service_session_id,
'operation',operation_id,'version',operation_version,'destructive',operation_destructive,
'arguments',arguments_json,'schema',result_schema_json,'role',requester_role,'member',requester_member_id,
'scope',requester_scope,'key',idempotency_key,'digest',hex(request_digest_sha256),'correlation',correlation_id,
'state',state,'revision',revision,'created',created_at_us,'updated',updated_at_us,'dispatched',dispatched_at_us,
'terminal',terminal_at_us,'code',terminal_code,'summary',terminal_summary,'result',result_json,'reporter',reporting_session_id
)) FROM (SELECT * FROM plugin_service_commands ORDER BY creation_sequence)`

func TestServiceCommandFinalityMigrationPreservesHistoryAndSequence(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 18)})
	if err != nil {
		t.Fatal(err)
	}
	insertFinalityService(t, old.DB())
	states := []string{"accepted", "dispatched", "outcome_unknown", "succeeded", "failed", "cancelled"}
	for i, state := range states {
		// Pre-cutover commands have no effect-authority columns.
		id := fmt.Sprintf("cmd_%026d", i+1)
		var dispatched, terminal, code, summary, result, reporter any
		if state != "accepted" && state != "cancelled" {
			dispatched = 2
		}
		if state != "accepted" && state != "dispatched" {
			terminal, code, summary = 3, "observed", "original history"
		}
		if state == "succeeded" || state == "failed" {
			reporter = finalitySession
		}
		if state == "succeeded" {
			result = `{"value":"original"}`
		}
		mustExec(t, old.DB(), `INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,
operation_id,operation_version,operation_destructive,arguments_json,result_schema_json,requester_role,requester_scope,
idempotency_key,request_digest_sha256,state,created_at_us,updated_at_us,dispatched_at_us,terminal_at_us,
terminal_code,terminal_summary,result_json,reporting_session_id)
VALUES(?,?,?,'echo',1,1,'{}','{}','operator','operator',?,zeroblob(32),?,1,3,?,?,?,?,?,?)`,
			id, finalityService, finalitySession, fmt.Sprintf("key-%d", i+1), state, dispatched, terminal, code, summary, result, reporter)
	}
	mustExec(t, old.DB(), `UPDATE sqlite_sequence SET seq=99 WHERE name='plugin_service_commands'`)
	var historyBefore string
	if err := old.DB().QueryRow(commandHistorySQL).Scan(&historyBefore); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if refused, err := Open(testProjectA, path); !errors.Is(err, ErrLegacyFormat) {
		if refused != nil {
			_ = refused.Close()
		}
		t.Fatalf("production old-format open=%v", err)
	}
	upgraded := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 37))
	db := upgraded.DB()
	assertSingleText(t, db, commandHistorySQL, historyBefore)
	assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
	assertSingleInt(t, db, `SELECT count(*) FROM plugin_service_commands`, len(states))
	assertSingleInt(t, db, `SELECT count(*) FROM plugin_service_commands WHERE effect_epoch=1 AND effect_cutoff_reason IS NULL`, len(states))
	assertSingleText(t, db, `SELECT result_json FROM plugin_service_commands WHERE state='succeeded'`, `{"value":"original"}`)
	assertSingleInt(t, db, `SELECT count(*) FROM plugin_service_commands WHERE request_outcome IS NULL`, 3)
	assertSingleInt(t, db, `SELECT count(*) FROM plugin_service_commands WHERE request_outcome=state`, 3)
	insertFinalityCommand(t, db, 7, "accepted")
	assertSingleInt(t, db, `SELECT max(creation_sequence) FROM plugin_service_commands`, 100)
	fresh := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37))
	if got, want := schemaText(t, db), schemaText(t, fresh.DB()); got != want {
		t.Fatal("fresh and manually rehearsed finality schemas differ")
	}
}
