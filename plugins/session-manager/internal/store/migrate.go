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

const managerSchemaVersion = 13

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
	return map[int][]schemaObject{9: v9, 10: v10, 11: v11, 12: v12, 13: v13}, err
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
	_, err = validateManagerStore(ctx, db, projectID)
	return err
}

func validateManagerStore(ctx context.Context, q migrationQuery, projectID string) (int, error) {
	var version int
	if err := q.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return 0, err
	}
	if version != 0 && version != 9 && version != 10 && version != 11 && version != 12 && version != managerSchemaVersion {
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
