package storage

import "testing"

func assertNoReportGrantObjects(t *testing.T, store *Store) {
	t.Helper()
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM sqlite_schema WHERE name LIKE 'report_grants%' OR tbl_name = 'report_grants'", 0)
}

func TestReportGrantsMigrationDropsGrantObjects(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 12)})
	if err != nil {
		t.Fatal(err)
	}
	assertSingleInt(t, old.DB(), "SELECT count(*) FROM sqlite_schema WHERE name IN ('report_grants', 'report_grants_by_admission')", 2)
	insertAgentMember(t, old.DB(), testMemberA, "grant-era-member")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	store := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM schema_migrations",  26)
	assertNoReportGrantObjects(t, store)
	// The epoch columns 0009 added alongside the grants are not grant-only.
	assertSingleInt(t, store.DB(), "SELECT authority_epoch FROM members WHERE member_id = '"+testMemberA+"'", 1)
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM pragma_table_info('logical_sessions') WHERE name = 'member_epoch'", 1)
	assertSingleText(t, store.DB(), "PRAGMA integrity_check", "ok")
}

func TestFreshStoreHasNoReportGrantObjects(t *testing.T) {
	store := openMigrationTestStore(t, testProjectA, privateDBPath(t))
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM schema_migrations",  26)
	assertNoReportGrantObjects(t, store)
}
