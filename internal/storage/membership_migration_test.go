package storage

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	legacyActive           = "mem_00000000000000000000000001"
	legacyDismissed        = "mem_00000000000000000000000002"
	legacyManaged          = "mem_00000000000000000000000003"
	legacyReleased         = "mem_00000000000000000000000004"
	legacyDismissedManaged = "mem_00000000000000000000000005"
	legacyDismissedSession = "ses_00000000000000000000000002"
)

// openLegacyMembershipFixture builds a 0009 store with every legacy shape the
// 0010 migration handles, and returns its path.
func openLegacyMembershipFixture(t *testing.T, owners map[string]string) string {
	t.Helper()
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 9)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	for id, subject := range map[string]string{
		legacyActive: "active", legacyDismissed: "dismissed", legacyManaged: "managed",
		legacyReleased: "released", legacyDismissedManaged: "dismissed-managed",
	} {
		insertAgentMember(t, db, id, subject)
	}
	mustExec(t, db, `INSERT INTO logical_sessions(session_id, server_instance_id, role, acting_member_id, adapter_id, adapter_version,
status, issued_at_us, last_renewed_at_us, expires_at_us) VALUES(?, 'instance', 'agent', ?, 'adapter', '1', 'active', 3, 4, 9)`,
		legacyDismissedSession, legacyDismissed)
	for _, id := range []string{legacyDismissed, legacyDismissedManaged} {
		mustExec(t, db, "UPDATE members SET status = 'dismissed', dismissed_at_us = 5, updated_at_us = 5 WHERE member_id = ?", id)
	}
	for member, binding := range owners {
		mode := "managed"
		if member == legacyReleased {
			mode = "byoc"
		}
		mustExec(t, db, `INSERT INTO agent_control_owners(member_id, control_mode, owner_service_id, owner_enablement_revision,
owner_binding_id, owner_acquisition_id, ownership_revision) VALUES(?, ?, 'svc_00000000000000000000000000', 1, ?, 'acquisition', 1)`,
			member, mode, binding)
	}
	mustExec(t, db, `INSERT INTO agent_join_intents(connector_namespace, connector_subject_value, idempotency_key,
payload_fingerprint, outcome, member_id, enrollment_revision, created_at_us)
VALUES('fixture', 'active', 'join-1', zeroblob(32), 'applied', ?, 1, 1),
      ('fixture', 'managed', 'join-2', zeroblob(32), 'refused_managed', ?, 0, 1)`, legacyActive, legacyManaged)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func legacyOwners() map[string]string {
	return map[string]string{
		legacyManaged: "binding-managed", legacyReleased: "binding-released",
		legacyDismissedManaged: "binding-dismissed",
	}
}

func TestMembershipMigrationRetiresDismissedAndBackfillsBindings(t *testing.T) {
	path := openLegacyMembershipFixture(t, legacyOwners())
	store := openMigrationTestStore(t, testProjectA, path)
	db := store.DB()

	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations",  26)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)

	// Dismissed members are retired, at epoch 2, with a legacy record that
	// claims nothing beyond what is known.
	assertSingleInt(t, db, "SELECT count(*) FROM agent_members WHERE retired_at_us = 5", 2)
	assertSingleInt(t, db, "SELECT count(*) FROM agent_members WHERE retired_at_us IS NULL", 3)
	assertSingleInt(t, db, "SELECT count(*) FROM members WHERE authority_epoch = 2", 2)
	assertSingleInt(t, db, "SELECT count(*) FROM members WHERE authority_epoch = 1", 3)
	assertSingleInt(t, db, `SELECT count(*) FROM member_dismissals WHERE kind = 'legacy' AND created_at_us = 5
AND delivery_disposition = 'not_recorded' AND notice_disposition = 'not_recorded' AND epoch_before IS NULL`, 2)
	rows, err := db.Query("SELECT dismissal_id FROM member_dismissals")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := identity.Validate(id, "dsm"); err != nil {
			t.Fatalf("legacy dismissal ID %q: %v", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	assertSingleText(t, db, "SELECT status FROM logical_sessions WHERE session_id = '"+legacyDismissedSession+"'", "revoked")

	// Every control-owner row becomes a legacy binding linked at the epoch it
	// had before the dismissal step; nothing is invented.
	assertSingleInt(t, db, `SELECT count(*) FROM worker_bindings WHERE origin = 'legacy' AND command_id IS NULL
AND plugin_id IS NULL AND service_id = 'svc_00000000000000000000000000'`, 3)
	assertSingleInt(t, db, "SELECT member_epoch FROM worker_bindings WHERE binding_id = 'binding-dismissed'", 1)
	assertSingleText(t, db, "SELECT member_id FROM worker_bindings WHERE binding_id = 'binding-released'", legacyReleased)

	// Join intents survive, and the new outcome is admitted only without a member.
	assertSingleInt(t, db, "SELECT count(*) FROM agent_join_intents", 2)
	mustExec(t, db, `INSERT INTO agent_join_intents VALUES('fixture', 'dismissed', 'join-3', zeroblob(32), 'refused_dismissed', NULL, 0, 6)`)
	if _, err := db.Exec(`INSERT INTO agent_join_intents VALUES('fixture', 'dismissed', 'join-4', zeroblob(32), 'applied', NULL, 0, 6)`); err == nil {
		t.Fatal("an applied join intent without a member was accepted")
	}

	// Subject uniqueness covers live rows only.
	insertAgentMember(t, db, "mem_00000000000000000000000006", "dismissed")
	if _, err := db.Exec(`INSERT INTO members(member_id, kind, display_name, status, created_at_us, updated_at_us)
VALUES('mem_00000000000000000000000007', 'agent', 'dup', 'active', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_members(member_id, connector_namespace, connector_subject_value)
VALUES('mem_00000000000000000000000007', 'fixture', 'active')`); err == nil {
		t.Fatal("a second live row for one subject was accepted")
	}

	// The room policy row is created at binding, from the project's creation time.
	assertSingleInt(t, db, "SELECT count(*) FROM room_settings WHERE allow_dismissed_rejoin = 0 AND revision = 1", 1)
	assertSingleInt(t, db, "SELECT count(*) FROM room_settings r JOIN project_metadata p ON r.updated_at_us = p.created_at_us", 1)
}

func TestMembershipMigrationMatchesFreshSchema(t *testing.T) {
	fresh := openTestStore(t, testProjectA, privateDBPath(t))
	upgraded := openMigrationTestStore(t, testProjectA, openLegacyMembershipFixture(t, legacyOwners()))
	want, got := schemaText(t, fresh.DB()), schemaText(t, upgraded.DB())
	if want != got {
		t.Fatalf("upgraded schema differs from fresh schema:\nfresh:\n%s\nupgraded:\n%s", want, got)
	}
}

func TestMembershipMigrationRejectsDuplicateLegacyBindings(t *testing.T) {
	owners := legacyOwners()
	owners[legacyReleased] = "binding-managed"
	path := openLegacyMembershipFixture(t, owners)

	_, err := OpenWithOptions(testProjectA, path, Options{})
	if !errors.Is(err, ErrMigrationPrecondition) {
		t.Fatalf("Open error = %v, want a precondition failure", err)
	}
	for _, want := range []string{`"binding-managed"`, legacyManaged, legacyReleased} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %s", err, want)
		}
	}
	store := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 9))
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM schema_migrations", 9)
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM sqlite_schema WHERE name = 'worker_bindings'", 0)
}

func openTestStoreWithMigrations(t *testing.T, path string, migrations fstest.MapFS) *Store {
	t.Helper()
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func schemaText(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query("SELECT type, name, coalesce(sql, '') FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*' ORDER BY type, name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var builder strings.Builder
	for rows.Next() {
		var kind, name, text string
		if err := rows.Scan(&kind, &name, &text); err != nil {
			t.Fatal(err)
		}
		builder.WriteString(kind + " " + name + ": " + text + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return builder.String()
}
