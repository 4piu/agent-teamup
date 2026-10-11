package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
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

func TestManagerMigrationV10ToV11ConvergesWithFresh(t *testing.T) {
	ctx := context.Background()
	path, old := legacyManager(t)
	binding, journal := legacyEnroll(t, old, "cmd_v10", "v10-native-thread")
	if _, err := old.db.Exec(releasedUpgradeV10 + ` PRAGMA user_version=10;`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	got, err := upgraded.Get(ctx, binding.ID)
	if err != nil || !reflect.DeepEqual(binding, got) {
		t.Fatalf("v10 binding changed: %+v err=%v", got, err)
	}
	gotJournal, found, err := upgraded.Journal(ctx, journal.CommandID)
	if err != nil || !found || !reflect.DeepEqual(journal, gotJournal) {
		t.Fatalf("v10 journal changed: %+v err=%v", gotJournal, err)
	}
	actual, err := managerSchemaObjects(ctx, upgraded.db)
	if err != nil {
		t.Fatal(err)
	}
	want, err := managerSchemaObjects(ctx, testStore(t, testProjectID).db)
	if err != nil || !reflect.DeepEqual(want, actual) {
		t.Fatalf("v10 upgrade/fresh schema differs: %v", err)
	}
}

// upgradeV11 is part of the released migration chain and validates v11
// stores, so it is used as is for the v11 fixture.
func TestManagerMigrationV11ToV12RenamesAttemptOwnerColumns(t *testing.T) {
	ctx := context.Background()
	path, old := legacyManager(t)
	binding, journal := legacyEnroll(t, old, "cmd_v11", "v11-native-thread")
	if _, err := old.db.Exec(releasedUpgradeV10 + upgradeV11 + ` PRAGMA user_version=11;`); err != nil {
		t.Fatal(err)
	}
	stored := strings.Repeat("c", 64)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := old.db.Exec(`INSERT INTO binding_reservations(binding_id,command_id,input_digest,operation,profile_id,adapter_id,subject_namespace,state,attempt_started_at,attempt_hash,terminal_code,terminal_summary,created_at,updated_at)
VALUES('bnd_v11_reservation','cmd_v11_reservation',?,'worker.spawn','profile','adapter','namespace','launch_unresolved',?,?,'code','summary',?,?)`,
		strings.Repeat("d", 64), stamp, stored, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`INSERT INTO worker_launch_attempts(attempt_id,binding_id,command_id,purpose,owner_hash,state,started_at)
VALUES('wla_v11',?,?,'worker',?,'unresolved',?)`, binding.ID, journal.CommandID, stored, stamp); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var attempt, owner string
	if err := upgraded.db.QueryRow(`SELECT attempt_nonce FROM binding_reservations WHERE command_id='cmd_v11_reservation'`).Scan(&attempt); err != nil || attempt != stored {
		t.Fatalf("attempt_nonce=%q err=%v", attempt, err)
	}
	if err := upgraded.db.QueryRow(`SELECT owner_nonce FROM worker_launch_attempts WHERE attempt_id='wla_v11'`).Scan(&owner); err != nil || owner != stored {
		t.Fatalf("owner_nonce=%q err=%v", owner, err)
	}
	actual, err := managerSchemaObjects(ctx, upgraded.db)
	if err != nil {
		t.Fatal(err)
	}
	want, err := managerSchemaObjects(ctx, testStore(t, testProjectID).db)
	if err != nil || !reflect.DeepEqual(want, actual) {
		t.Fatalf("v11 upgrade/fresh schema differs: %v", err)
	}
	for _, object := range actual {
		if strings.Contains(object.SQL, "attempt_hash") || strings.Contains(object.SQL, "owner_hash") {
			t.Fatalf("%s still names a hash column: %s", object.Name, object.SQL)
		}
	}
}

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

func TestManagerMigrationPreservesV9AndConvergesWithFresh(t *testing.T) {
	ctx := context.Background()
	path, old := legacyManager(t)
	binding, journal := legacyEnroll(t, old, "cmd_legacy", "legacy-native-thread")
	identity := nativeIdentity(12345)
	if err := old.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	before, err := managerSchemaObjects(ctx, old.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	got, err := upgraded.Get(ctx, binding.ID)
	if err != nil || !reflect.DeepEqual(binding, got) {
		t.Fatalf("binding changed: got=%+v want=%+v err=%v", got, binding, err)
	}
	gotJournal, found, err := upgraded.Journal(ctx, journal.CommandID)
	if err != nil || !found || !reflect.DeepEqual(journal, gotJournal) {
		t.Fatalf("journal changed: got=%+v want=%+v err=%v", gotJournal, journal, err)
	}
	assertNativeProcess(t, upgraded, NativeProcessRecord{BindingID: binding.ID, CommandID: journal.CommandID, AcquisitionID: AcquisitionID(journal), Identity: identity})
	var version, local, operation int
	var captured []byte
	if err := upgraded.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != managerSchemaVersion {
		t.Fatalf("version=%d err=%v", version, err)
	}
	if err := upgraded.db.QueryRow(`SELECT local_epoch FROM bindings WHERE id=?`, binding.ID).Scan(&local); err != nil || local != 0 {
		t.Fatalf("local epoch=%d err=%v", local, err)
	}
	if err := upgraded.db.QueryRow(`SELECT op_epoch,captured_epochs FROM journals WHERE command_id=?`, journal.CommandID).Scan(&operation, &captured); err != nil || operation != 0 || captured != nil {
		t.Fatalf("op epoch=%d captured=%q err=%v", operation, captured, err)
	}
	after, err := managerSchemaObjects(ctx, upgraded.db)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(before, after) {
		t.Fatal("migration did not change the schema")
	}
	fresh := testStore(t, testProjectID)
	freshSchema, err := managerSchemaObjects(ctx, fresh.db)
	if err != nil || !reflect.DeepEqual(after, freshSchema) {
		t.Fatalf("fresh/upgraded schemas differ: err=%v", err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopenedSchema, err := managerSchemaObjects(ctx, reopened.db)
	if err != nil || !reflect.DeepEqual(after, reopenedSchema) {
		t.Fatalf("v10 reopen changed schema: %v", err)
	}
}

func TestManagerPreflightRejectsWithoutChangingDatabase(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		truncate  bool
	}{
		{"older", `PRAGMA user_version=8`, false},
		{"newer", `PRAGMA user_version=13`, false},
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

func TestManagerMigrationFailureRollsBackAndRevalidates(t *testing.T) {
	ctx := context.Background()
	_, old := legacyManager(t)
	binding, _ := legacyEnroll(t, old, "cmd_rollback", "rollback-native-thread")
	before, err := managerSchemaObjects(ctx, old.db)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected migration failure")
	err = old.migrateWith(ctx, []managerMigration{{9, 10, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, upgradeV10); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET profile_id='must-roll-back' WHERE id=?`, binding.ID); err != nil {
			return err
		}
		return injected
	}}})
	if !errors.Is(err, injected) {
		t.Fatalf("error=%v", err)
	}
	assertLegacy := func() {
		t.Helper()
		var version int
		if err := old.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 9 {
			t.Fatalf("version=%d err=%v", version, err)
		}
		after, err := managerSchemaObjects(ctx, old.db)
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("partial schema survived: %v", err)
		}
		got, err := old.Get(ctx, binding.ID)
		if err != nil || !reflect.DeepEqual(got, binding) {
			t.Fatalf("data changed on rollback: got=%+v err=%v", got, err)
		}
	}
	assertLegacy()
	// A step claiming success without constructing the canonical schema must
	// fail the final validation and roll back the version bump too.
	err = old.migrateWith(ctx, []managerMigration{{9, 10, func(context.Context, *sql.Tx) error { return nil }}})
	if err == nil {
		t.Fatal("incomplete successful step accepted")
	}
	assertLegacy()
	// Revalidation under write ownership catches mutations after preflight.
	if _, err := old.db.Exec(`CREATE TABLE unexpected(x)`); err != nil {
		t.Fatal(err)
	}
	called := false
	err = old.migrateWith(ctx, []managerMigration{{9, 10, func(context.Context, *sql.Tx) error { called = true; return nil }}})
	if err == nil || called {
		t.Fatalf("invalid schema reached migration: called=%v err=%v", called, err)
	}
}
