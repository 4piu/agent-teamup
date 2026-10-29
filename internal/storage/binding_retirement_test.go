package storage

import "testing"

func TestBindingRetirementMigrationMatchesFreshAndPreservesRegistration(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 13)})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, old.DB(), "INSERT INTO worker_bindings(binding_id, service_id, origin) VALUES('registered', 'service-a', 'legacy')")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 37))
	fresh := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37))
	if want, got := schemaText(t, fresh.DB()), schemaText(t, upgraded.DB()); want != got {
		t.Fatalf("schema differs:\n%s\n%s", want, got)
	}
	assertSingleInt(t, upgraded.DB(), "SELECT count(*) FROM worker_bindings WHERE binding_id='registered' AND retired_at_us IS NULL AND retirement_reason IS NULL", 1)
	assertSingleInt(t, upgraded.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
	assertSingleText(t, upgraded.DB(), "PRAGMA integrity_check", "ok")
}

func TestBindingRetirementFactsCannotBeErasedOrReplaced(t *testing.T) {
	store := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37))
	db := store.DB()
	mustExec(t, db, "INSERT INTO worker_bindings(binding_id, service_id, origin) VALUES('known', 'service-a', 'legacy')")
	expectConstraint(t, db, "UPDATE worker_bindings SET retired_at_us=1 WHERE binding_id='known'")
	expectConstraint(t, db, "UPDATE worker_bindings SET retirement_reason='remove' WHERE binding_id='known'")
	mustExec(t, db, "UPDATE worker_bindings SET retired_at_us=1, retirement_reason='remove' WHERE binding_id='known'")
	for _, statement := range []string{
		"UPDATE worker_bindings SET retired_at_us=NULL, retirement_reason=NULL",
		"UPDATE worker_bindings SET retired_at_us=2",
		"UPDATE worker_bindings SET service_id='service-b'",
		"DELETE FROM worker_bindings",
		"INSERT OR REPLACE INTO worker_bindings(binding_id, service_id, origin) VALUES('known', 'service-b', 'legacy')",
		"INSERT INTO worker_binding_tombstones VALUES('known', 'service-a', 1, 'remove')",
	} {
		expectConstraint(t, db, statement)
	}
	mustExec(t, db, "INSERT INTO worker_binding_tombstones VALUES('unknown', 'service-a', 1, 'remove')")
	for _, statement := range []string{
		"UPDATE worker_binding_tombstones SET service_id='service-b'",
		"DELETE FROM worker_binding_tombstones",
		"INSERT OR REPLACE INTO worker_binding_tombstones VALUES('unknown', 'service-b', 2, 'remove')",
		"INSERT INTO worker_bindings(binding_id, service_id, origin) VALUES('unknown', 'service-a', 'legacy')",
	} {
		expectConstraint(t, db, statement)
	}
	assertSingleText(t, db, "SELECT service_id FROM worker_binding_tombstones", "service-a")
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
}
