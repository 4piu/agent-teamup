package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Frozen from 79c4902, independently of the current creator/migration schema.
// Editing production schemaV9 must not silently change the upgrade fixture.
const releasedSchemaV9 = `
CREATE TABLE IF NOT EXISTS manager_meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), project_id TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS bindings (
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
CREATE UNIQUE INDEX IF NOT EXISTS bindings_native_identity ON bindings(adapter_id,subject_namespace,native_locator) WHERE native_locator IS NOT NULL;
CREATE TABLE IF NOT EXISTS journals (
 command_id TEXT PRIMARY KEY, input_digest TEXT NOT NULL, operation TEXT NOT NULL, binding_id TEXT NOT NULL REFERENCES bindings(id),
 target_revision INTEGER NOT NULL, phase TEXT NOT NULL, correlation_key TEXT, terminal TEXT NOT NULL DEFAULT '', result BLOB,
 failure_code TEXT NOT NULL DEFAULT '', failure_summary TEXT NOT NULL DEFAULT '', resulting_revision INTEGER NOT NULL DEFAULT 0,
	 report_pending INTEGER NOT NULL DEFAULT 0 CHECK(report_pending IN (0,1)),
	 origin TEXT NOT NULL DEFAULT 'core_command' CHECK(origin IN ('core_command','manager_recovery')),
	 source_acquisition_id TEXT, service_id TEXT, enablement_revision INTEGER NOT NULL DEFAULT 0,
	 intentional_stop_count INTEGER NOT NULL DEFAULT 0, has_service_context INTEGER NOT NULL DEFAULT 0 CHECK(has_service_context IN (0,1)),
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS native_processes (
 binding_id TEXT PRIMARY KEY REFERENCES bindings(id), command_id TEXT NOT NULL REFERENCES journals(command_id),
 acquisition_id TEXT NOT NULL, identity BLOB NOT NULL, exited INTEGER NOT NULL DEFAULT 0 CHECK(exited IN (0,1)));
CREATE INDEX IF NOT EXISTS bindings_created ON bindings(created_at,id);`

// Frozen from the integrated P0 tree (a8add26), not upgradeV10.
const releasedUpgradeV10 = `ALTER TABLE bindings ADD COLUMN local_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE journals ADD COLUMN captured_epochs BLOB;
ALTER TABLE journals ADD COLUMN op_epoch INTEGER NOT NULL DEFAULT 0;`

func legacyManager(t *testing.T) (string, *Store) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.sqlite3")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", managerDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(releasedSchemaV9 + ` PRAGMA user_version=9;`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO manager_meta VALUES(1,?)`, testProjectID); err != nil {
		t.Fatal(err)
	}
	s := &Store{db: db, projectID: testProjectID}
	t.Cleanup(func() { _ = s.Close() })
	return path, s
}

// Seed through the released columns, not today's creation path (which owns
// reservation tables absent from this deliberately old database).
func legacyEnroll(t *testing.T, state *Store, command, locator string) (Binding, Journal) {
	t.Helper()
	r := enroll(command, locator)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	id := "bnd_legacy_fixture"
	_, err := state.db.Exec(`INSERT INTO bindings(id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,native_locator,profile_snapshot,requested_model,requested_reasoning_effort,requested_sandbox,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,availability_observed_at,active_command_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,1,'creating','unknown','starting','unknown','pending','unverified',?,?,?,?)`, id, r.CommandID, r.ProfileID, r.AdapterID, r.AdapterVersion, r.SubjectNamespace, r.NativeLocator, []byte(r.ProfileSnapshot), *r.RequestedSettings.Model, *r.RequestedSettings.ReasoningEffort, *r.RequestedSettings.Sandbox, stamp, r.CommandID, stamp, stamp)
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.db.Exec(`INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,created_at,updated_at) VALUES(?,?,'worker.enroll',?,0,'reserved',?,?)`, r.CommandID, r.InputDigest, id, stamp, stamp)
	if err != nil {
		t.Fatal(err)
	}
	b, err := state.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	j, found, err := state.Journal(context.Background(), r.CommandID)
	if err != nil || !found {
		t.Fatalf("legacy journal found=%v err=%v", found, err)
	}
	return b, j
}

func TestManagerPreflightRejectsWithoutChangingDatabase(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		truncate  bool
	}{
		{"older", `PRAGMA user_version=8`, false},
		{"newer", `PRAGMA user_version=21`, false},
		{"nonempty_zero", `PRAGMA user_version=0`, false},
		{"nonempty_zero_near_reserved", `DROP TABLE native_processes; DROP TABLE journals; DROP TABLE bindings; DROP TABLE manager_meta; CREATE TABLE sqliteXhidden(x); PRAGMA user_version=0`, false},
		{"wrong_project", `UPDATE manager_meta SET project_id='prj_another'`, false},
		{"spoofed_v9", `DROP TABLE native_processes`, false},
		{"spoofed_v10", `PRAGMA user_version=10`, false},
		{"spoofed_v11", `PRAGMA user_version=11`, false},
		{"spoofed_v12", `PRAGMA user_version=12`, false},
		{"extra_object", `CREATE TABLE surprise(x)`, false},
		{"near_reserved_object", `CREATE TABLE sqliteXhidden(x)`, false},
		{"foreign_key", `INSERT INTO native_processes VALUES('missing','missing','missing',X'7B7D',0)`, false},
		{"corrupt", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, old := legacyManager(t)
			if tc.sql != "" {
				if _, err := old.db.Exec(tc.sql); err != nil {
					t.Fatal(err)
				}
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.truncate {
				if err := os.Truncate(path, 150); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			opened, err := Open(context.Background(), path, testProjectID)
			if opened != nil {
				opened.Close()
				t.Fatal("invalid store opened")
			}
			if err == nil {
				t.Fatal("invalid store accepted")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("rejected database modified: %v", err)
			}
		})
	}
}

// legacyAt returns a store fixture at schema version (9..15), built from the
// released v9 schema and the released upgrade steps.
func legacyAt(t *testing.T, version int) (string, *Store) {
	t.Helper()
	path, old := legacyManager(t)
	steps := []string{releasedUpgradeV10, upgradeV11, upgradeV12, upgradeV13, upgradeV14, upgradeV15}
	for v := 10; v <= version; v++ {
		if _, err := old.db.Exec(steps[v-10] + fmt.Sprintf(" PRAGMA user_version=%d;", v)); err != nil {
			t.Fatal(err)
		}
	}
	return path, old
}

// D8: a store from before P3b is refused, read-only, and left byte for byte
// unchanged; the owner migrates it by hand.
func TestManagerRefusesPreV15StoresUnchanged(t *testing.T) {
	for version := 9; version <= 15; version++ {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			path, old := legacyAt(t, version)
			legacyEnroll(t, old, "cmd_refused", "refused-native-thread")
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			opened, err := Open(context.Background(), path, testProjectID)
			if opened != nil {
				opened.Close()
				t.Fatal("a pre-v15 store opened")
			}
			var manual ErrManualMigration
			if !errors.As(err, &manual) || manual.From != version || manual.To != managerSchemaVersion {
				t.Fatalf("error = %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("refused store modified: %v", err)
			}
		})
	}
}

// The manual procedure applies upgradeV14 to a v13 store (after a backup, on
// a copy first). This rehearsal pins that the result validates as the
// canonical v14 schema and preserves every control's history.
func TestManualV14MigrationPreservesV13History(t *testing.T) {
	ctx := context.Background()
	path, old := legacyAt(t, 13)
	binding, journal := legacyEnroll(t, old, "cmd_manual", "manual-native-thread")
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	partial := `{"controller_process":"proved","deletion":"unsupported"}`
	cleaned := `{"controller_process":"proved","deletion":"not_requested"}`
	if _, err := old.db.Exec(`INSERT INTO binding_controls(control_id,binding_id,source,options_json,received_at,core_retired,state,result_json,updated_at) VALUES
 ('ctl_partial',?,'dismissal','{"delete_native_session":true}',?,1,'proved',?,?),
 ('ctl_released',?,'operator','{"delete_native_session":false}',?,1,'released',?,?)`,
		binding.ID, stamp, partial, stamp, binding.ID, stamp, cleaned, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`PRAGMA foreign_keys=ON; BEGIN; ` + upgradeV14 + upgradeV15 + upgradeV16 + upgradeV17 + upgradeV18 + upgradeV19 + upgradeV20 + ` PRAGMA user_version=20; COMMIT;`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatalf("a manually migrated store did not validate: %v", err)
	}
	defer migrated.Close()
	got, err := migrated.Get(ctx, binding.ID)
	if err != nil || got.ID != binding.ID || got.Revision != binding.Revision {
		t.Fatalf("binding changed: %+v %v", got, err)
	}
	if gotJournal, found, err := migrated.Journal(ctx, journal.CommandID); err != nil || !found || gotJournal.CommandID != journal.CommandID {
		t.Fatalf("journal lost: %v %v", found, err)
	}
	for id, want := range map[string]struct{ state, outcome, result string }{
		"ctl_partial":  {"final", "partial", partial},
		"ctl_released": {"released", "cleaned", cleaned},
	} {
		control, found, err := migrated.BindingControl(ctx, id)
		if err != nil || !found || control.State != want.state || control.Outcome != want.outcome || !jsonEquivalent(control.Result, json.RawMessage(want.result)) ||
			control.Scope != "binding" || control.HoldID != "ctl:"+id || control.Revision != 1 || !control.DecisionReported {
			t.Fatalf("%s = %+v %v %v", id, control, found, err)
		}
	}
	fresh := testStore(t, testProjectID)
	freshSchema, err := managerSchemaObjects(ctx, fresh.db)
	if err != nil {
		t.Fatal(err)
	}
	migratedSchema, err := managerSchemaObjects(ctx, migrated.db)
	if err != nil || !reflect.DeepEqual(freshSchema, migratedSchema) {
		t.Fatalf("manual migration and fresh creation differ: %v", err)
	}
}

// Fresh creation runs the whole chain in one transaction: a failing step
// leaves an empty, unversioned store.
func TestFreshCreationRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.sqlite3")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", managerDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	s := &Store{db: db, projectID: testProjectID}
	steps := managerMigrations()
	injected := errors.New("injected migration failure")
	steps[len(steps)-1].apply = func(context.Context, *sql.Tx) error { return injected }
	if err := s.migrateWith(ctx, steps); !errors.Is(err, injected) {
		t.Fatalf("error = %v", err)
	}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 0 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	objects, err := managerSchemaObjects(ctx, db)
	if err != nil || len(objects) != 0 {
		t.Fatalf("partial schema survived: %d objects, %v", len(objects), err)
	}
}

// The manual migration turns v13 pending reports into ordinary tuples with
// their exact body, and blocks v13 uncertain commands whose target was
// never recorded.
func TestManualV14MigrationConvertsPendingReports(t *testing.T) {
	ctx := context.Background()
	_, s := legacyAt(t, 13)
	b, done := legacyEnroll(t, s, "cmd_migrated_report", "migrated-thread")
	lost := Journal{CommandID: "cmd_migrated_unknown"}
	if _, err := s.db.Exec(`INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,created_at,updated_at)
 VALUES(?,?,'worker.configure',?,1,'settings_update_requested','2026-10-01T00:00:00Z','2026-10-01T00:00:00Z')`, lost.CommandID, strings.Repeat("a", 64), b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE journals SET terminal='failed',phase='terminal',failure_code='busy',failure_summary='native busy',report_pending=1 WHERE command_id=?`, done.CommandID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE journals SET terminal='outcome_unknown',phase='terminal',failure_code='state_unknown',failure_summary='lost' WHERE command_id=?`, lost.CommandID); err != nil {
		t.Fatal(err)
	}
	// The tuple is read through the current store, so the later steps (which add columns to the report table) follow v14.
	if _, err := s.db.Exec(upgradeV14 + upgradeV15 + upgradeV16 + upgradeV17 + upgradeV18 + upgradeV19); err != nil {
		t.Fatal(err)
	}
	tuple, found, err := s.OrdinaryReport(ctx, done.CommandID)
	if err != nil || !found || tuple.Key != OrdinaryReportKey(done.CommandID) || tuple.State != "pending" ||
		tuple.Body.Terminal != "failed" || tuple.Body.Code != "busy" || tuple.Body.Summary != "native busy" {
		t.Fatalf("migrated tuple = %+v %v %v", tuple, found, err)
	}
	record, found, err := s.OperationReconciliation(ctx, lost.CommandID)
	if err != nil || !found || record.State != ReconcileBlocked || record.Reason != "target_not_recorded_before_p3b" {
		t.Fatalf("migrated record = %+v %v %v", record, found, err)
	}
}

// The manual v14 to v15 procedure adds the turn log tables to a v14 store
// (after a backup, on a copy first). The result validates as the canonical
// v15 schema, keeps every binding and journal, and starts an empty turn log.
func TestManualV15MigrationKeepsV14HistoryAndStartsAnEmptyTurnLog(t *testing.T) {
	ctx := context.Background()
	path, old := legacyAt(t, 14)
	binding, journal := legacyEnroll(t, old, "cmd_v15", "v15-native-thread")
	if _, err := old.db.Exec(`PRAGMA foreign_keys=ON; BEGIN; ` + upgradeV15 + upgradeV16 + upgradeV17 + upgradeV18 + upgradeV19 + upgradeV20 + ` PRAGMA user_version=20; COMMIT;`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatalf("a manually migrated store did not validate: %v", err)
	}
	defer migrated.Close()
	if got, err := migrated.Get(ctx, binding.ID); err != nil || got.ID != binding.ID || got.Revision != binding.Revision {
		t.Fatalf("binding changed: %+v %v", got, err)
	}
	if _, found, err := migrated.Journal(ctx, journal.CommandID); err != nil || !found {
		t.Fatalf("journal lost: %v %v", found, err)
	}
	var turns, payloads int
	if err := migrated.db.QueryRow(`SELECT (SELECT count(*) FROM manager_turns),(SELECT count(*) FROM manager_direct_messages)`).Scan(&turns, &payloads); err != nil || turns != 0 || payloads != 0 {
		t.Fatalf("turn log not empty: %d %d %v", turns, payloads, err)
	}
	// A migrated store accepts the first record.
	id, err := migrated.Submit(ctx, turnlog.Submission{BindingID: binding.ID, NativeSessionID: binding.NativeLocator, Trigger: turnlog.TriggerWake,
		NativeInputID: "inp_00000000000000000000000000", NativeKey: "inp_00000000000000000000000000", TextSHA256: digest("x"), TextBytes: 1})
	if err != nil || id == "" {
		t.Fatalf("first record: %q %v", id, err)
	}
}

// The manual v15 to v16 procedure adds the direct-message submission text and
// the key records to a v15 store: it validates as the canonical v16 schema,
// keeps every binding and turn record, and starts with no key.
func TestManualV16MigrationKeepsV15HistoryAndAddsTheKeyRecords(t *testing.T) {
	ctx := context.Background()
	path, old := legacyAt(t, 15)
	binding, _ := legacyEnroll(t, old, "cmd_v16", "v16-native-thread")
	if _, err := old.db.Exec(`INSERT INTO manager_turns(turn_id,binding_id,native_session_id,trigger,native_input_id,native_key,text_sha256,text_bytes,state,created_at,submitted_at)
VALUES('trn_00000000000000000000000004',?,?, 'wake','inp_00000000000000000000000004','inp_00000000000000000000000004',?,1,'submitted','2026-10-18T00:00:00Z','2026-10-18T00:00:00Z')`,
		binding.ID, binding.NativeLocator, digest("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`PRAGMA foreign_keys=ON; BEGIN; ` + upgradeV16 + upgradeV17 + upgradeV18 + upgradeV19 + upgradeV20 + ` PRAGMA user_version=20; COMMIT;`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatalf("a manually migrated store did not validate: %v", err)
	}
	defer migrated.Close()
	if _, err := migrated.GetTurn(ctx, "trn_00000000000000000000000004"); err != nil {
		t.Fatalf("turn record lost: %v", err)
	}
	if n := countRows(t, migrated, `SELECT count(*) FROM manager_direct_requests`); n != 0 {
		t.Fatalf("keys = %d", n)
	}
	if _, _, err := migrated.SendDirect(ctx, DirectRequest{BindingID: binding.ID, AuthorMemberID: "mem_author", Text: "after"}, "first"); err != nil {
		t.Fatal(err)
	}
}
