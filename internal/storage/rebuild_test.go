package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const rebuildFixtureSQL = `
CREATE TABLE rb_parent(id INTEGER PRIMARY KEY, name TEXT NOT NULL) STRICT;
CREATE TABLE rb_child(id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES rb_parent(id)) STRICT;
CREATE TABLE rb_audit(name TEXT NOT NULL) STRICT;
CREATE TABLE rb_runs(run INTEGER PRIMARY KEY) STRICT;
CREATE INDEX rb_parent_name ON rb_parent(name);
CREATE TRIGGER rb_parent_audit AFTER INSERT ON rb_parent BEGIN INSERT INTO rb_audit(name) VALUES (NEW.name); END;
CREATE VIEW rb_parent_view AS SELECT id, name FROM rb_parent;
INSERT INTO rb_parent(id, name) VALUES (1, 'a'), (2, 'b');
INSERT INTO rb_child(id, parent_id) VALUES (10, 1), (11, 2);
`

// rebuildSQL rebuilds rb_parent (adding a column) while rb_child references
// it. copyWhere limits the copied rows so a test can break a reference.
func rebuildSQL(copyWhere string) string {
	return rebuildHeader + `
INSERT INTO rb_runs DEFAULT VALUES;
DROP VIEW rb_parent_view;
CREATE TABLE rb_parent_new(id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT) STRICT;
INSERT INTO rb_parent_new(id, name) SELECT id, name FROM rb_parent WHERE ` + copyWhere + `;
DROP TABLE rb_parent;
ALTER TABLE rb_parent_new RENAME TO rb_parent;
CREATE INDEX rb_parent_name ON rb_parent(name);
CREATE TRIGGER rb_parent_audit AFTER INSERT ON rb_parent BEGIN INSERT INTO rb_audit(name) VALUES (NEW.name); END;
CREATE VIEW rb_parent_view AS SELECT id, name FROM rb_parent;
`
}

func rebuildFS(t *testing.T, rebuild string) (base, withRebuild fstest.MapFS) {
	t.Helper()
	base = migrationMapFS(t)
	base["migrations/0002_rebuild_fixture.sql"] = &fstest.MapFile{Data: []byte(rebuildFixtureSQL)}
	withRebuild = cloneMapFS(base)
	withRebuild["migrations/0003_rebuild_parent.sql"] = &fstest.MapFile{Data: []byte(rebuild)}
	return base, withRebuild
}

// openRebuildFixture creates a store at migration 0002 and returns it open.
func openRebuildFixture(t *testing.T, base fstest.MapFS) (*Store, string) {
	t.Helper()
	path := privateDBPath(t)
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

func schemaSQL(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SELECT name, sql FROM sqlite_schema WHERE name IN ('rb_parent_name', 'rb_parent_audit', 'rb_parent_view')")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var name, text string
		if err := rows.Scan(&name, &text); err != nil {
			t.Fatal(err)
		}
		result[name] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(result) != 3 {
		t.Fatalf("schema objects = %v, want index, trigger and view", result)
	}
	return result
}

func hasNoteColumn(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM pragma_table_info('rb_parent') WHERE name = 'note'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

// assertPoolClean proves every pooled connection has foreign keys on and no
// open transaction.
func assertPoolClean(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	conns := make([]*sql.Conn, 0, maxOpenConns)
	defer func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}()
	for i := 0; i < maxOpenConns; i++ {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
		assertConnPragma(t, ctx, conn, i, "foreign_keys", 1)
		if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
			t.Fatalf("connection %d has an open transaction: %v", i, err)
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRebuildMigrationPreservesReferencesAndSchemaObjects(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("1"))
	store, path := openRebuildFixture(t, base)
	before := schemaSQL(t, store.DB())
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild})
	if err != nil {
		t.Fatalf("rebuild migration: %v", err)
	}
	defer store.Close()
	db := store.DB()
	if !hasNoteColumn(t, db) {
		t.Fatal("rebuilt table lacks the new column")
	}
	assertSingleInt(t, db, "SELECT count(*) FROM rb_parent", 2)
	assertSingleInt(t, db, "SELECT count(*) FROM rb_child JOIN rb_parent ON rb_parent.id = rb_child.parent_id", 2)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations WHERE migration_number = 3", 1)
	after := schemaSQL(t, db)
	for name, text := range before {
		if after[name] != text {
			t.Fatalf("%s changed:\nbefore %s\nafter  %s", name, text, after[name])
		}
	}
	if _, err := db.Exec("INSERT INTO rb_parent(id, name) VALUES (3, 'c')"); err != nil {
		t.Fatal(err)
	}
	assertSingleInt(t, db, "SELECT count(*) FROM rb_audit WHERE name = 'c'", 1)
	if _, err := db.Exec("INSERT INTO rb_child(id, parent_id) VALUES (12, 99)"); err == nil {
		t.Fatal("foreign keys are not enforced after the rebuild")
	}
	assertPoolClean(t, db)
}

func TestRebuildMigrationRollsBackOnBrokenReference(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("id = 1"))
	store, path := openRebuildFixture(t, base)
	_ = store.Close()

	_, err := OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild})
	if err == nil || !strings.Contains(err.Error(), "foreign key violation") || !strings.Contains(err.Error(), "not committed") {
		t.Fatalf("Open error = %v, want an uncommitted foreign key violation", err)
	}
	store, err = OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	assertRebuildAbsent(t, store.DB())
	assertPoolClean(t, store.DB())
}

func TestRebuildMigrationRollsBackOnSQLError(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("1")+"THIS IS NOT SQL;\n")
	store, path := openRebuildFixture(t, base)
	_ = store.Close()

	if _, err := OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild}); err == nil {
		t.Fatal("Open succeeded with a broken rebuild")
	}
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	assertRebuildAbsent(t, store.DB())
	assertPoolClean(t, store.DB())
}

// 1a: cancelling the migration's context before COMMIT.
func TestRebuildMigrationCancelledBeforeCommitRollsBack(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("1"))
	store, _ := openRebuildFixture(t, base)
	defer store.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := applyRebuildTestMigrations(t, ctx, store.DB(), withRebuild, &rebuildFaults{afterSQL: cancel})
	if err == nil || !strings.Contains(err.Error(), "not committed") {
		t.Fatalf("applyMigrations error = %v, want not committed", err)
	}
	assertRebuildAbsent(t, store.DB())
	assertPoolClean(t, store.DB())
}

// 1b: a pre-commit failure whose foreign-key restore also fails.
func TestRebuildMigrationPreCommitFailureWithRestoreFailureDiscardsConnection(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("id = 1"))
	store, path := openRebuildFixture(t, base)
	db := store.DB()
	assertSingleInt(t, db, "SELECT 1", 1) // leave one idle connection in the pool
	openBefore := db.Stats().OpenConnections

	restoreErr := errors.New("injected restore failure")
	err := applyRebuildTestMigrations(t, context.Background(), db, withRebuild, &rebuildFaults{
		restoreFK: func() error { return restoreErr },
	})
	if !errors.Is(err, restoreErr) || !strings.Contains(err.Error(), "foreign key violation") || !strings.Contains(err.Error(), "not committed") {
		t.Fatalf("applyMigrations error = %v, want both the violation and the restore failure", err)
	}
	if got := db.Stats().OpenConnections; got != openBefore-1 {
		t.Fatalf("open connections = %d, want %d: the unsafe connection was not discarded", got, openBefore-1)
	}
	assertRebuildAbsent(t, db)
	assertPoolClean(t, db)
	_ = store.Close()

	_, err = OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild, rebuildFaults: &rebuildFaults{
		restoreFK: func() error { return restoreErr },
	}})
	if !errors.Is(err, restoreErr) {
		t.Fatalf("Open error = %v, want the restore failure", err)
	}
}

// 1c: a foreign-key restore failure after a successful COMMIT.
func TestRebuildMigrationPostCommitRestoreFailureKeepsCommittedMigration(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("1"))
	store, path := openRebuildFixture(t, base)
	_ = store.Close()

	restoreErr := errors.New("injected restore failure")
	_, err := OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild, rebuildFaults: &rebuildFaults{
		restoreFK: func() error { return restoreErr },
	}})
	if !errors.Is(err, restoreErr) || !strings.Contains(err.Error(), "committed; cleanup failed") {
		t.Fatalf("Open error = %v, want a committed migration with failed cleanup", err)
	}

	store, err = OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild})
	if err != nil {
		t.Fatalf("reopen after committed rebuild: %v", err)
	}
	defer store.Close()
	assertRebuildCommittedOnce(t, store.DB())
	assertPoolClean(t, store.DB())
}

// 1d: a COMMIT that reports an error; the outcome is read back, not assumed.
func TestRebuildMigrationCommitErrorOutcomeIsReadBack(t *testing.T) {
	commitErr := errors.New("injected commit error")
	for _, tc := range []struct {
		name      string
		commit    bool
		wantError string
	}{
		{name: "committed", commit: true, wantError: "committed although COMMIT reported an error"},
		{name: "not committed", commit: false, wantError: "not committed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, withRebuild := rebuildFS(t, rebuildSQL("1"))
			store, path := openRebuildFixture(t, base)
			_ = store.Close()

			_, err := OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild, rebuildFaults: &rebuildFaults{
				commit: func(ctx context.Context, conn *sql.Conn) error {
					if tc.commit {
						if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
							return err
						}
					}
					return commitErr
				},
			}})
			if !errors.Is(err, commitErr) || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Open error = %v, want %q", err, tc.wantError)
			}
			if errors.Is(err, ErrMigrationOutcomeUnknown) {
				t.Fatalf("outcome was readable but reported unknown: %v", err)
			}

			store, err = OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild})
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer store.Close()
			assertRebuildCommittedOnce(t, store.DB())
			assertPoolClean(t, store.DB())
		})
	}
}

func assertRebuildAbsent(t *testing.T, db *sql.DB) {
	t.Helper()
	if hasNoteColumn(t, db) {
		t.Fatal("rolled-back rebuild changed the table")
	}
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations WHERE migration_number = 3", 0)
	assertSingleInt(t, db, "SELECT count(*) FROM rb_runs", 0)
	assertSingleInt(t, db, "SELECT count(*) FROM rb_parent", 2)
}

func assertRebuildCommittedOnce(t *testing.T, db *sql.DB) {
	t.Helper()
	if !hasNoteColumn(t, db) {
		t.Fatal("committed rebuild is missing")
	}
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations WHERE migration_number = 3", 1)
	assertSingleInt(t, db, "SELECT count(*) FROM rb_runs", 1)
	assertSingleInt(t, db, "SELECT count(*) FROM rb_child JOIN rb_parent ON rb_parent.id = rb_child.parent_id", 2)
}

// 1d, unreadable: a COMMIT error whose outcome cannot be read back is
// reported as unknown, the connection is discarded, and reopen converges.
func TestRebuildMigrationUnreadableCommitOutcomeIsUnknown(t *testing.T) {
	base, withRebuild := rebuildFS(t, rebuildSQL("1"))
	store, path := openRebuildFixture(t, base)
	db := store.DB()
	assertSingleInt(t, db, "SELECT 1", 1) // leave one idle connection in the pool
	openBefore := db.Stats().OpenConnections

	commitErr := errors.New("injected commit error")
	readErr := errors.New("injected readback failure")
	err := applyRebuildTestMigrations(t, context.Background(), db, withRebuild, &rebuildFaults{
		commit:   func(context.Context, *sql.Conn) error { return commitErr },
		readBack: func() error { return readErr },
	})
	if !errors.Is(err, ErrMigrationOutcomeUnknown) || !errors.Is(err, commitErr) || !errors.Is(err, readErr) {
		t.Fatalf("applyMigrations error = %v, want an unknown outcome with both causes", err)
	}
	if got := db.Stats().OpenConnections; got != openBefore-1 {
		t.Fatalf("open connections = %d, want %d: the connection was not discarded", got, openBefore-1)
	}
	assertPoolClean(t, db)
	_ = store.Close()

	store, err = OpenWithOptions(testProjectA, path, Options{Migrations: withRebuild})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer store.Close()
	assertRebuildCommittedOnce(t, store.DB())
}

func applyRebuildTestMigrations(t *testing.T, ctx context.Context, db *sql.DB, migrations fstest.MapFS, faults *rebuildFaults) error {
	t.Helper()
	all, err := loadMigrations(migrations)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := pendingMigrations(ctx, db, all)
	if err != nil {
		t.Fatal(err)
	}
	return applyMigrations(ctx, db, pending, time.Now, faults)
}
