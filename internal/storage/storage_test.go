package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

const (
	testProjectA  = "prj_00000000000000000000000000"
	testProjectB  = "prj_00000000000000000000000004"
	testMemberA   = "mem_00000000000000000000000000"
	testMemberB   = "mem_00000000000000000000000004"
	testMemberC   = "mem_00000000000000000000000008"
	testSessionA  = "ses_00000000000000000000000000"
	testChannelA  = "chn_00000000000000000000000000"
	testMessageA  = "msg_00000000000000000000000000"
	testDeliveryA = "del_00000000000000000000000000"
)

func TestOpenFreshReopenAndSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "room.sqlite3")
	store := openTestStore(t, testProjectA, path)

	if got := store.ProjectID(); got != testProjectA {
		t.Fatalf("ProjectID() = %q", got)
	}
	if got := store.Path(); got != path {
		t.Fatalf("Path() = %q, want %q", got, path)
	}
	assertPragma(t, store.DB(), "foreign_keys", 1)
	assertPragma(t, store.DB(), "journal_mode", "wal")
	assertPragma(t, store.DB(), "synchronous", 2) // FULL
	assertPragma(t, store.DB(), "busy_timeout", busyTimeoutMillis)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("database mode = %o, want 600", got)
	}
	directoryInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if got := directoryInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("database directory mode = %o, want 700", got)
	}
	if _, err := os.Stat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh database created pre-migration backup: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	reopened := openTestStore(t, testProjectA, path)
	var count int
	if err := reopened.DB().QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 40 {
		t.Fatalf("migration count = %d, want 40", count)
	}
}

func TestBridgeMigrationAddsSidecarsWithoutPluginGrantTables(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	defer store.Close()

	for _, table := range []string{
		"message_bridge_sources", "bridge_message_idempotency",
		"bridge_event_attribution", "bridge_activity_records",
	} {
		var exists int
		if err := store.DB().QueryRow(`SELECT count(*) FROM sqlite_schema
WHERE type = 'table' AND name = ?`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("migration did not create %s", table)
		}
	}

	for _, table := range []string{"plugin_enablement_permissions", "plugin_service_session_permissions"} {
		var count int
		if err := store.DB().QueryRow(
			"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?", table,
		).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("obsolete grant table %s is still present", table)
		}
	}
	var violations int
	if err := store.DB().QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil {
		t.Fatal(err)
	}
	if violations != 0 {
		t.Fatalf("foreign_key_check found %d violations", violations)
	}
}

func TestProductionOpenRejectsLegacyRoomWithoutMutation(t *testing.T) {
	path := privateDBPath(t)
	legacy, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 6)})
	if err != nil {
		t.Fatal(err)
	}
	insertAgentMember(t, legacy.DB(), testMemberA, "preserve this worker")
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(testProjectA, path); !errors.Is(err, ErrLegacyFormat) {
		t.Fatalf("production Open error = %v, want ErrLegacyFormat", err)
	}
	if _, err := os.Lstat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy refusal unexpectedly created backup: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations", 6)
	assertSingleText(t, db, "SELECT display_name FROM members WHERE member_id = '"+testMemberA+"'", "preserve this worker")
	assertSingleInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'plugin_enablement_managed_adapters'", 0)
}

func TestOpenRejectsWrongProjectWithoutChangingBinding(t *testing.T) {
	path := privateDBPath(t)
	store := openTestStore(t, testProjectA, path)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	_, err := Open(testProjectB, path)
	if !errors.Is(err, ErrWrongProject) {
		t.Fatalf("Open wrong project error = %v, want ErrWrongProject", err)
	}

	reopened := openTestStore(t, testProjectA, path)
	var got string
	if err := reopened.DB().QueryRow("SELECT project_id FROM project_metadata").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != testProjectA {
		t.Fatalf("project metadata changed to %q", got)
	}
}

func TestOpenRejectsPopulatedDatabaseWithMissingBindingBeforeMigration(t *testing.T) {
	path := privateDBPath(t)
	base := migrationMapFS(t)
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	insertAgentMember(t, store.DB(), testMemberA, "foreign worker")
	var migrationCount int
	if err := store.DB().QueryRow("SELECT count(*) FROM schema_migrations").Scan(&migrationCount); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store.DB(), "DELETE FROM project_metadata WHERE singleton = 1")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	withNext := cloneMapFS(base)
	withNext["migrations/0002_wrong_room_probe.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE wrong_room_probe(value TEXT) STRICT;\n")}
	if _, err := OpenWithOptions(testProjectB, path, Options{Migrations: withNext}); !errors.Is(err, ErrUnboundPopulated) {
		t.Fatalf("Open populated unbound database error = %v, want ErrUnboundPopulated", err)
	}
	if _, err := os.Lstat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused database unexpectedly created backup: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertSingleInt(t, db, "SELECT count(*) FROM project_metadata", 0)
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations", migrationCount)
	assertSingleInt(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'wrong_room_probe'", 0)
	assertSingleText(t, db, "SELECT display_name FROM members WHERE member_id = '"+testMemberA+"'", "foreign worker")
}

func TestOpenRejectsUnknownPopulatedApplicationTableWithMissingBinding(t *testing.T) {
	path := privateDBPath(t)
	store := openTestStore(t, testProjectA, path)
	mustExec(t, store.DB(), `CREATE TABLE "future""table" (value TEXT NOT NULL) STRICT`)
	mustExec(t, store.DB(), `INSERT INTO "future""table"(value) VALUES('preserve')`)
	mustExec(t, store.DB(), "DELETE FROM project_metadata WHERE singleton = 1")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(testProjectB, path); !errors.Is(err, ErrUnboundPopulated) {
		t.Fatalf("Open unknown populated table error = %v, want ErrUnboundPopulated", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertSingleInt(t, db, "SELECT count(*) FROM project_metadata", 0)
	assertSingleText(t, db, `SELECT value FROM "future""table"`, "preserve")
}

func TestOpenRecoversEmptyMigratedDatabaseWithMissingBinding(t *testing.T) {
	path := privateDBPath(t)
	store := openTestStore(t, testProjectA, path)
	mustExec(t, store.DB(), "DELETE FROM project_metadata WHERE singleton = 1")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	recovered := openTestStore(t, testProjectB, path)
	defer recovered.Close()
	assertSingleText(t, recovered.DB(), "SELECT project_id FROM project_metadata WHERE singleton = 1", testProjectB)
}

func TestOpenValidatesProjectBeforeCreatingDatabase(t *testing.T) {
	path := privateDBPath(t)
	if _, err := Open("not-a-project-id", path); err == nil {
		t.Fatal("Open accepted invalid project ID")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database exists after invalid project ID: %v", err)
	}
}

func TestOpenUsesInjectedClockForMigrationAndProject(t *testing.T) {
	path := privateDBPath(t)
	want := time.Unix(123, 456_000).UTC()
	store, err := OpenWithOptions(testProjectA, path, Options{Now: func() time.Time { return want }})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	assertSingleInt(t, store.DB(), "SELECT applied_at_us FROM schema_migrations WHERE migration_number = 1", int(want.UnixMicro()))
	assertSingleInt(t, store.DB(), "SELECT created_at_us FROM project_metadata WHERE singleton = 1", int(want.UnixMicro()))
}

func TestOpenRejectsUnsafeExistingPaths(t *testing.T) {
	t.Run("database symlink", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, "target.sqlite3")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "room.sqlite3")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(testProjectA, link); err == nil {
			t.Fatal("Open accepted database symlink")
		}
	})
	t.Run("non-regular database", func(t *testing.T) {
		path := privateDBPath(t)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(testProjectA, path); err == nil {
			t.Fatal("Open accepted directory as database")
		}
	})
	t.Run("accessible database", func(t *testing.T) {
		path := privateDBPath(t)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(testProjectA, path); err == nil {
			t.Fatal("Open accepted group-readable database")
		}
	})
	t.Run("accessible private directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(testProjectA, filepath.Join(dir, "room.sqlite3")); err == nil {
			t.Fatal("Open accepted group/world-accessible private directory")
		}
	})
	t.Run("directory symlink", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "state")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(testProjectA, filepath.Join(link, "room.sqlite3")); err == nil {
			t.Fatal("Open accepted symlink private directory")
		}
	})
}

func TestMigrationChecksumAndNewerVersionRejectionWithInjectedFS(t *testing.T) {
	base := migrationMapFS(t)
	path := privateDBPath(t)
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, store.DB(), "CREATE TABLE preserved_data(value TEXT NOT NULL) STRICT")
	mustExec(t, store.DB(), "INSERT INTO preserved_data(value) VALUES('keep this room')")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	changed := cloneMapFS(base)
	original := changed["migrations/0001_core.sql"]
	changed["migrations/0001_core.sql"] = &fstest.MapFile{Data: append(append([]byte(nil), original.Data...), []byte("\n-- changed\n")...)}
	_, err = OpenWithOptions(testProjectA, path, Options{Migrations: changed})
	if !errors.Is(err, ErrMigrationChecksum) {
		t.Fatalf("changed migration error = %v, want ErrMigrationChecksum", err)
	}
	// A breaking schema mismatch must leave the old room intact, not reset it,
	// backfill it, or publish a migration backup as if an upgrade succeeded.
	if _, err := os.Stat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checksum rejection published a migration backup: %v", err)
	}
	preserved, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatalf("checksum rejection made the original room unusable: %v", err)
	}
	assertSingleText(t, preserved.DB(), "SELECT value FROM preserved_data", "keep this room")
	assertSingleInt(t, preserved.DB(), "SELECT count(*) FROM schema_migrations", 1)
	if err := preserved.Close(); err != nil {
		t.Fatal(err)
	}

	path = privateDBPath(t)
	withSecond := cloneMapFS(base)
	withSecond["migrations/0002_probe.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE migration_two_probe(value TEXT) STRICT;\n")}
	store, err = OpenWithOptions(testProjectA, path, Options{Migrations: withSecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("older executable error = %v, want ErrDatabaseNewer", err)
	}
}

func TestMigrationFailureRollsBackWholeFile(t *testing.T) {
	migrations := migrationMapFS(t)
	migrations["migrations/0002_broken.sql"] = &fstest.MapFile{Data: []byte(`
CREATE TABLE must_rollback(value TEXT) STRICT;
THIS IS NOT SQL;
`)}
	path := privateDBPath(t)
	if _, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrations}); err == nil {
		t.Fatal("Open succeeded with broken migration")
	}

	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'must_rollback'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("table from failed migration was committed")
	}
	if err := db.QueryRow("SELECT count(*) FROM schema_migrations WHERE migration_number = 2").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed migration was recorded")
	}
	working := migrationMapFS(t)
	working["migrations/0002_recovered.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE recovered_after_failure(value TEXT) STRICT;\n")}
	recovered, err := OpenWithOptions(testProjectA, path, Options{Migrations: working})
	if err != nil {
		t.Fatalf("retry after failed fresh migration: %v", err)
	}
	defer recovered.Close()
	assertSingleText(t, recovered.DB(), "SELECT project_id FROM project_metadata WHERE singleton = 1", testProjectA)
	assertSingleInt(t, recovered.DB(), "SELECT count(*) FROM schema_migrations", 2)
}

func TestPreMigrationBackupCapturesWALAndSupportsExplicitRecovery(t *testing.T) {
	base := migrationMapFS(t)
	withSecond := cloneMapFS(base)
	withSecond["migrations/0002_backup_probe.sql"] = &fstest.MapFile{Data: []byte(`
CREATE TABLE migration_two_probe(value TEXT PRIMARY KEY) STRICT;
INSERT INTO migration_two_probe(value) VALUES('migrated');
`)}
	path := privateDBPath(t)
	oldStore, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldStore.DB().Exec("PRAGMA wal_autocheckpoint = 0"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, oldStore.DB(), "CREATE TABLE backup_probe(value TEXT PRIMARY KEY) STRICT")
	mustExec(t, oldStore.DB(), "INSERT INTO backup_probe(value) VALUES(?)", "committed-in-wal")
	walInfo, err := os.Stat(path + "-wal")
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected committed WAL before migration: info=%v err=%v", walInfo, err)
	}

	newStore, err := OpenWithOptions(testProjectA, path, Options{Migrations: withSecond})
	if err != nil {
		t.Fatal(err)
	}
	backupPath := PreMigrationBackupPath(path)
	backupInfo, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if backupInfo.Mode().Perm() != 0o600 || !backupInfo.Mode().IsRegular() {
		t.Fatalf("backup mode = %v, want private regular file", backupInfo.Mode())
	}
	backupBeforeReopen, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	backupDB, err := sql.Open("sqlite", "file:"+backupPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var value string
	if err := backupDB.QueryRow("SELECT value FROM backup_probe").Scan(&value); err != nil || value != "committed-in-wal" {
		t.Fatalf("backup WAL value=%q err=%v", value, err)
	}
	assertSingleInt(t, backupDB, "SELECT count(*) FROM schema_migrations", 1)
	assertSingleText(t, backupDB, "PRAGMA integrity_check", "ok")
	assertSingleInt(t, backupDB, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	if err := backupDB.Close(); err != nil {
		t.Fatal(err)
	}
	assertSingleInt(t, newStore.DB(), "SELECT count(*) FROM schema_migrations", 2)
	assertSingleText(t, newStore.DB(), "SELECT value FROM migration_two_probe", "migrated")

	if err := newStore.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithOptions(testProjectA, path, Options{Migrations: withSecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	backupAfterReopen, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backupBeforeReopen, backupAfterReopen) {
		t.Fatal("open without pending migrations replaced the recovery backup")
	}
	if err := oldStore.Close(); err != nil {
		t.Fatal(err)
	}

	failedPath := path + ".failed"
	if err := os.Rename(path, failedPath); err != nil {
		t.Fatal(err)
	}
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, backupBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err := restored.DB().QueryRow("SELECT value FROM backup_probe").Scan(&value); err != nil || value != "committed-in-wal" {
		t.Fatalf("restored value=%q err=%v", value, err)
	}
	assertSingleInt(t, restored.DB(), "SELECT count(*) FROM schema_migrations", 1)
	var tableCount int
	if err := restored.DB().QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'migration_two_probe'").Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatal("explicit recovery retained the newer schema")
	}
	if _, err := os.Stat(failedPath); err != nil {
		t.Fatalf("explicit recovery did not preserve failed/current database: %v", err)
	}
}

func TestPreMigrationBackupFailureAndWrongProjectBlockBeforeMutation(t *testing.T) {
	base := migrationMapFS(t)
	withSecond := cloneMapFS(base)
	withSecond["migrations/0002_probe.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE migration_two_probe(value TEXT) STRICT;\n")}

	t.Run("backup publication failure", func(t *testing.T) {
		path := privateDBPath(t)
		store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(PreMigrationBackupPath(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenWithOptions(testProjectA, path, Options{Migrations: withSecond}); err == nil || !strings.Contains(err.Error(), "publish SQLite snapshot") {
			t.Fatalf("migration with blocked backup error=%v", err)
		}
		assertDatabaseStayedAtMigrationOne(t, path)
	})

	t.Run("wrong project", func(t *testing.T) {
		path := privateDBPath(t)
		store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenWithOptions(testProjectB, path, Options{Migrations: withSecond}); !errors.Is(err, ErrWrongProject) {
			t.Fatalf("wrong-project pending migration error=%v", err)
		}
		if _, err := os.Stat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("wrong-project open created backup: %v", err)
		}
		assertDatabaseStayedAtMigrationOne(t, path)
	})
}

func TestBrokenMigrationRetainsUsablePreMigrationBackup(t *testing.T) {
	base := migrationMapFS(t)
	path := privateDBPath(t)
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, store.DB(), "CREATE TABLE recovery_probe(value TEXT PRIMARY KEY) STRICT")
	mustExec(t, store.DB(), "INSERT INTO recovery_probe(value) VALUES('safe')")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	broken := cloneMapFS(base)
	broken["migrations/0002_broken.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE must_rollback(value TEXT) STRICT;\nTHIS IS NOT SQL;\n")}
	if _, err := OpenWithOptions(testProjectA, path, Options{Migrations: broken}); err == nil {
		t.Fatal("broken migration unexpectedly succeeded")
	}
	assertDatabaseStayedAtMigrationOne(t, path)
	backupDB, err := sql.Open("sqlite", "file:"+PreMigrationBackupPath(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer backupDB.Close()
	assertSingleText(t, backupDB, "PRAGMA integrity_check", "ok")
	assertSingleText(t, backupDB, "SELECT value FROM recovery_probe", "safe")
}

func TestInjectedMigrationEngineUpgradesPriorSchemaPrefixes(t *testing.T) {
	for prefix := 1; prefix < 10; prefix++ {
		t.Run(fmt.Sprintf("v%d_to_v10", prefix), func(t *testing.T) {
			path := privateDBPath(t)
			oldStore, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, prefix)})
			if err != nil {
				t.Fatal(err)
			}
			insertAgentMember(t, oldStore.DB(), testMemberA, "compatibility-worker")
			mustExec(t, oldStore.DB(), `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'compatibility', 0, 'active', 10, 10)`, testChannelA)
			if err := oldStore.Close(); err != nil {
				t.Fatal(err)
			}

			current, err := OpenWithOptions(testProjectA, path, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer current.Close()
			assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations", 40)
			assertSingleText(t, current.DB(), "PRAGMA integrity_check", "ok")
			assertSingleInt(t, current.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
			assertSingleText(t, current.DB(), "SELECT display_name FROM members WHERE member_id = '"+testMemberA+"'", "compatibility-worker")
			assertSingleText(t, current.DB(), "SELECT name FROM channels WHERE channel_id = '"+testChannelA+"'", "compatibility")

			backupDB, err := sql.Open("sqlite", "file:"+PreMigrationBackupPath(path)+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer backupDB.Close()
			assertSingleInt(t, backupDB, "SELECT count(*) FROM schema_migrations", prefix)
			assertSingleText(t, backupDB, "SELECT display_name FROM members WHERE member_id = '"+testMemberA+"'", "compatibility-worker")
			assertSingleText(t, backupDB, "SELECT name FROM channels WHERE channel_id = '"+testChannelA+"'", "compatibility")
			assertSingleText(t, backupDB, "PRAGMA integrity_check", "ok")
		})
	}
}

func assertDatabaseStayedAtMigrationOne(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations", 1)
	var tableCount int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'migration_two_probe' OR name = 'must_rollback'").Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatal("migration mutated database before backup/project preflight completed")
	}
}

func assertSingleText(t *testing.T, db *sql.DB, query string, want string) {
	t.Helper()
	var got string
	if err := db.QueryRow(query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("query %q = %q, want %q", query, got, want)
	}
}

func TestDeliveryCreationMigrationBackfillsStableOrder(t *testing.T) {
	path := privateDBPath(t)
	oldStore, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationMapFS(t)})
	if err != nil {
		t.Fatal(err)
	}
	db := oldStore.DB()
	insertAgentMember(t, db, testMemberA, "migration-recipient")
	mustExec(t, db, `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'global', 1, 'active', 1, 1)`, testChannelA)
	mustExec(t, db, `INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, payload_json
) VALUES('evt_00000000000000000000000000', 'message.accepted', 1, 1,
'system', 'message', ?, '{}')`, testMessageA)
	mustExec(t, db, `INSERT INTO messages(
message_id, accepted_sequence, sender_member_id, channel_id, content_format,
content_text, priority, created_at_us
) VALUES(?, 1, ?, ?, 'text/plain', 'hello', 'normal', 1)`,
		testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id, recipient_member_id)
VALUES(?, ?)`, testMessageA, testMemberA)
	const (
		deliveryB = "del_00000000000000000000000004"
		messageB  = "msg_00000000000000000000000004"
	)
	mustExec(t, db, `INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, payload_json
) VALUES('evt_00000000000000000000000004', 'message.accepted', 1, 1,
'system', 'message', ?, '{}')`, messageB)
	mustExec(t, db, `INSERT INTO messages(
message_id, accepted_sequence, sender_member_id, channel_id, content_format,
content_text, priority, created_at_us
) VALUES(?, 2, ?, ?, 'text/plain', 'hello again', 'normal', 1)`,
		messageB, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id, recipient_member_id)
VALUES(?, ?)`, messageB, testMemberA)
	// Insert reverse lexical order at the same timestamp; migration order is
	// explicitly (created_at_us, delivery_id), not row insertion order.
	for _, value := range []struct{ deliveryID, messageID string }{
		{deliveryB, messageB}, {testDeliveryA, testMessageA},
	} {
		mustExec(t, db, `INSERT INTO deliveries(
delivery_id, message_id, recipient_member_id, priority,
state, created_at_us, updated_at_us
) VALUES(?, ?, ?, 'normal', 'pending', 2, 2)`,
			value.deliveryID, value.messageID, testMemberA)
	}
	if err := oldStore.Close(); err != nil {
		t.Fatal(err)
	}

	// Migration 0012 drops the table again, so stop at 0002.
	upgraded := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 2))
	rows, err := upgraded.DB().Query(`SELECT sequence, delivery_id
FROM delivery_creation_sequences ORDER BY sequence`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type creation struct {
		sequence int64
		id       string
	}
	var got []creation
	for rows.Next() {
		var value creation
		if err := rows.Scan(&value.sequence, &value.id); err != nil {
			t.Fatal(err)
		}
		got = append(got, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []creation{{1, testDeliveryA}, {2, deliveryB}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("backfilled delivery creation order = %v, want %v", got, want)
	}
	expectConstraint(t, upgraded.DB(), `INSERT INTO delivery_creation_sequences(delivery_id)
VALUES('del_00000000000000000000000008')`)
}

// Historical command finality schema before the P6 session-only method.
func TestServiceCommandSchemaEnforcesStateShapesAndIdentityBindings(t *testing.T) {
	store := openTestStoreWithMigrations(t, privateDBPath(t), migrationPrefixFS(t, 37))
	db := store.DB()
	const (
		serviceID = "svc_00000000000000000000000000"
		serviceB  = "svc_00000000000000000000000004"
		sessionID = "ses_00000000000000000000000004"
		sessionB  = "ses_00000000000000000000000008"
		commandA  = "cmd_00000000000000000000000000"
		commandB  = "cmd_00000000000000000000000004"
	)
	insertAgentMember(t, db, testMemberA, "command-requester")
	mustExec(t, db, `INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us
) VALUES('fixture.service', 'service', ?, 1, '/fixture/manifest.json', 1, 1, 1, 1)`, serviceID)
	mustExec(t, db, `INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us
) VALUES('fixture.other', 'service', ?, 1, '/fixture/other.json', 1, 1, 1, 1)`, serviceB)
	mustExec(t, db, `INSERT INTO plugin_service_sessions(
session_id, service_id, enablement_revision, server_instance_id, status,
issued_at_us, last_renewed_at_us, expires_at_us
) VALUES(?, ?, 1, 'server-one', 'active', 1, 1, 100)`, sessionID, serviceID)
	mustExec(t, db, `INSERT INTO plugin_service_sessions(
session_id, service_id, enablement_revision, server_instance_id, status,
issued_at_us, last_renewed_at_us, expires_at_us
) VALUES(?, ?, 1, 'server-one', 'active', 1, 1, 100)`, sessionB, serviceB)
	insert := `INSERT INTO plugin_service_commands(
command_id, service_id, service_session_id,
operation_id, operation_version, operation_destructive, arguments_json,
result_schema_json, requester_role, requester_scope, idempotency_key,
request_digest_sha256, state, created_at_us, updated_at_us
) VALUES(?, ?, ?, 'fixture.echo', 1, 0, '{}', '{}',
'operator', 'operator', ?, zeroblob(32), 'accepted', 2, 2)`
	mustExec(t, db, insert, commandA, serviceID, sessionID, "key-a")
	expectConstraint(t, db, insert, commandB, serviceID, sessionID, "key-a")
	expectConstraint(t, db, `INSERT INTO plugin_service_commands(
command_id, service_id, service_session_id,
operation_id, operation_version, operation_destructive, arguments_json,
result_schema_json, requester_role, requester_scope, idempotency_key,
request_digest_sha256, state, created_at_us, updated_at_us, dispatched_at_us
) VALUES(?, ?, ?, 'fixture.echo', 1, 0, '{}', '{}',
'operator', 'operator', 'invalid-accepted', zeroblob(32), 'accepted', 2, 2, 2)`,
		commandB, serviceID, sessionID)
	expectConstraint(t, db, `INSERT INTO plugin_service_commands(
command_id, service_id, service_session_id, operation_id, operation_version,
operation_destructive, arguments_json, result_schema_json, requester_role,
requester_scope, idempotency_key, request_digest_sha256, state, created_at_us, updated_at_us
) VALUES(?, ?, ?, 'fixture.echo', 1, 0, '{}', '{}', 'operator',
'forged-operator', 'forged-operator', zeroblob(32), 'accepted', 2, 2)`, commandB, serviceID, sessionID)
	expectConstraint(t, db, `INSERT INTO plugin_service_commands(
command_id, service_id, service_session_id, operation_id, operation_version,
operation_destructive, arguments_json, result_schema_json, requester_role,
requester_member_id, requester_scope, idempotency_key, request_digest_sha256,
state, created_at_us, updated_at_us
) VALUES(?, ?, ?, 'fixture.echo', 1, 0, '{}', '{}', 'agent', ?,
'member:forged', 'forged-agent', zeroblob(32), 'accepted', 2, 2)`,
		commandB, serviceID, sessionID, testMemberA)
	mustExec(t, db, `UPDATE plugin_service_commands
SET state = 'dispatched', revision = 2, updated_at_us = 3, dispatched_at_us = 3
WHERE command_id = ?`, commandA)
	expectConstraint(t, db, `UPDATE plugin_service_commands
SET state = 'succeeded', revision = 3, updated_at_us = 4, terminal_at_us = 4,
terminal_code = 'done', terminal_summary = 'complete'
WHERE command_id = ?`, commandA)
	mustExec(t, db, `UPDATE plugin_service_commands
SET state = 'outcome_unknown', revision = 3, updated_at_us = 4, terminal_at_us = 4,
terminal_code = 'session_lost', terminal_summary = 'service session ended'
WHERE command_id = ?`, commandA)
	expectConstraint(t, db, `UPDATE plugin_service_commands
SET state = 'succeeded', revision = 4, updated_at_us = 5, terminal_at_us = 5,
terminal_code = 'late_result', terminal_summary = 'wrong service proof',
result_json = '{}', reporting_session_id = ?
WHERE command_id = ?`, sessionB, commandA)
	mustExec(t, db, `UPDATE plugin_service_commands
SET state = 'succeeded', revision = 4, updated_at_us = 5, terminal_at_us = 5,
terminal_code = 'late_result', terminal_summary = 'durable proof supplied',
result_json = '{}', reporting_session_id = ?
WHERE command_id = ?`, sessionID, commandA)
	var state string
	var revision int
	if err := db.QueryRow(`SELECT state, revision FROM plugin_service_commands WHERE command_id = ?`, commandA).
		Scan(&state, &revision); err != nil {
		t.Fatal(err)
	}
	if state != "succeeded" || revision != 4 {
		t.Fatalf("late terminal state=%q revision=%d", state, revision)
	}
}

func TestConnectionSettingsAreAppliedOnEveryPooledConnection(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	ctx := context.Background()
	connections := make([]*sql.Conn, 0, maxOpenConns)
	defer func() {
		for _, conn := range connections {
			_ = conn.Close()
		}
	}()
	for i := 0; i < maxOpenConns; i++ {
		conn, err := store.DB().Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		connections = append(connections, conn)
		assertConnPragma(t, ctx, conn, i, "foreign_keys", 1)
		assertConnPragma(t, ctx, conn, i, "journal_mode", "wal")
		assertConnPragma(t, ctx, conn, i, "synchronous", 2)
		assertConnPragma(t, ctx, conn, i, "busy_timeout", busyTimeoutMillis)
	}
	if _, err := connections[0].ExecContext(ctx, `INSERT INTO agent_members(
member_id, connector_namespace, connector_subject_value
) VALUES(?, 'fixture', 'orphan')`, testMemberA); err == nil {
		t.Fatal("foreign-key violating insert succeeded")
	}
}

func TestSchemaEnforcesSubjectUniquenessAndSessionOwnership(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	db := store.DB()
	insertAgentMember(t, db, testMemberA, "subject-a")
	insertAgentMember(t, db, testMemberB, "subject-b")
	if _, err := db.Exec(`INSERT INTO members(
member_id, kind, display_name, status, created_at_us, updated_at_us
) VALUES(?, 'agent', 'subject-c', 'active', 1, 1)`, testMemberC); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO agent_members(
member_id, connector_namespace, connector_subject_value
) VALUES(?, 'fixture', 'subject-a')`, testMemberC); err == nil {
		t.Fatal("duplicate connector subject was accepted")
	}

	_, err := db.Exec(`INSERT INTO logical_sessions(
session_id, server_instance_id, role, acting_member_id, adapter_id,
adapter_version, status, issued_at_us, last_renewed_at_us, expires_at_us
) VALUES(?, 'instance', 'agent', ?, 'fixture', '1', 'active', 1, 1, 100)`, testSessionA, testMemberA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE agent_members SET current_session_id = ? WHERE member_id = ?", testSessionA, testMemberB); err == nil {
		t.Fatal("session owned by another member was accepted")
	}
	if _, err := db.Exec("UPDATE agent_members SET current_session_id = ? WHERE member_id = ?", testSessionA, testMemberA); err != nil {
		t.Fatalf("owner could not attach session: %v", err)
	}
}

func TestSchemaEnforcesCoreUniquenessConstraints(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	db := store.DB()
	insertAgentMember(t, db, testMemberA, "subject-a")

	const (
		humanA    = "mem_0000000000000000000000000c"
		humanB    = "mem_0000000000000000000000000g"
		channelB  = "chn_00000000000000000000000004"
		channelC  = "chn_00000000000000000000000008"
		eventA    = "evt_00000000000000000000000000"
		deliveryB = "del_00000000000000000000000004"
		deliveryC = "del_00000000000000000000000008"
		deliveryD = "del_0000000000000000000000000c"
	)
	mustExec(t, db, `INSERT INTO members(
member_id, kind, display_name, status, created_at_us, updated_at_us
) VALUES(?, 'human', 'owner', 'active', 1, 1)`, humanA)
	expectConstraint(t, db, `INSERT INTO members(
member_id, kind, display_name, status, created_at_us, updated_at_us
) VALUES(?, 'human', 'second owner', 'active', 1, 1)`, humanB)

	mustExec(t, db, `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'global', 1, 'active', 1, 1)`, testChannelA)
	expectConstraint(t, db, `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'global', 1, 'active', 1, 1)`, channelB)
	mustExec(t, db, `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'same-name', 0, 'active', 1, 1)`, channelB)
	mustExec(t, db, `INSERT INTO channels(
channel_id, name, is_global, status, created_at_us, updated_at_us
) VALUES(?, 'same-name', 0, 'active', 1, 1)`, channelC)

	mustExec(t, db, `INSERT INTO channel_cohort_members(
channel_id, member_id, added_at_us
) VALUES(?, ?, 1)`, testChannelA, testMemberA)
	expectConstraint(t, db, `INSERT INTO channel_cohort_members(
channel_id, member_id, added_at_us
) VALUES(?, ?, 1)`, testChannelA, testMemberA)

	mustExec(t, db, `INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, payload_json
) VALUES(?, 'message.accepted', 1, 1, 'system', 'message', ?, '{}')`, eventA, testMessageA)
	mustExec(t, db, `INSERT INTO messages(
message_id, accepted_sequence, sender_member_id, channel_id, content_format,
content_text, priority, created_at_us
) VALUES(?, 1, ?, ?, 'text/plain', 'hello', 'normal', 1)`, testMessageA, testMemberA, testChannelA)
	mustExec(t, db, `INSERT INTO message_recipients(message_id, recipient_member_id, accepted_sequence)
VALUES(?, ?, 1)`, testMessageA, testMemberA)
	expectConstraint(t, db, `INSERT INTO message_recipients(message_id, recipient_member_id, accepted_sequence)
VALUES(?, ?, 1)`, testMessageA, testMemberA)

	mustExec(t, db, `INSERT INTO mailbox_entries(
message_id, recipient_member_id, channel_id, sequence, priority, state
) VALUES(?, ?, ?, 1, 'normal', 'unread')`, testMessageA, testMemberA, testChannelA)
	expectConstraint(t, db, `INSERT INTO mailbox_entries(
message_id, recipient_member_id, channel_id, sequence, priority, state
) VALUES(?, ?, ?, 1, 'normal', 'unread')`, testMessageA, testMemberA, testChannelA)
	expectConstraint(t, db, `INSERT OR REPLACE INTO mailbox_entries(
message_id, recipient_member_id, channel_id, sequence, priority, state
) VALUES(?, ?, ?, 1, 'normal', 'unread')`, testMessageA, testMemberA, testChannelA)
	// An entry needs a matching message recipient.
	expectConstraint(t, db, `INSERT INTO mailbox_entries(
message_id, recipient_member_id, channel_id, sequence, priority, state
) VALUES(?, ?, ?, 1, 'normal', 'unread')`, testMessageA, humanA, testChannelA)
	expectConstraint(t, db, `DELETE FROM mailbox_entries WHERE message_id = ?`, testMessageA)
	expectConstraint(t, db, `UPDATE mailbox_entries SET sequence = 2 WHERE message_id = ?`, testMessageA)
	expectConstraint(t, db, `UPDATE mailbox_entries SET state = 'acknowledged' WHERE message_id = ?`, testMessageA)
	mustExec(t, db, `UPDATE mailbox_entries SET state = 'acknowledged', acknowledged_at_us = 2 WHERE message_id = ?`, testMessageA)
	expectConstraint(t, db, `UPDATE mailbox_entries SET state = 'closed', acknowledged_at_us = NULL,
closed_reason = 'channel_deleted', closed_at_us = 3 WHERE message_id = ?`, testMessageA)

	digest := make([]byte, 32)
	mustExec(t, db, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_member_id, actor_scope, operation,
idempotency_key, request_digest_sha256, result_message_id, created_at_us
) VALUES(?, 'member', ?, ?, 'message.create', 'same-key', ?, ?, 1)`,
		testProjectA, testMemberA, "member:"+testMemberA, digest, testMessageA)
	expectConstraint(t, db, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_member_id, actor_scope, operation,
idempotency_key, request_digest_sha256, result_message_id, created_at_us
) VALUES(?, 'member', ?, ?, 'message.create', 'same-key', ?, ?, 1)`,
		testProjectA, testMemberA, "member:"+testMemberA, digest, testMessageA)
	expectConstraint(t, db, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_member_id, actor_scope, operation,
idempotency_key, request_digest_sha256, result_message_id, created_at_us
) VALUES(?, 'member', ?, 'member:wrong', 'message.create', 'other-key', ?, ?, 1)`,
		testProjectA, testMemberA, digest, testMessageA)
	mustExec(t, db, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_scope, operation, idempotency_key,
request_digest_sha256, result_channel_id, created_at_us
) VALUES(?, 'operator', 'operator', 'channel.create', 'channel-key', ?, ?, 1)`,
		testProjectA, digest, channelB)
	expectConstraint(t, db, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_scope, operation, idempotency_key,
request_digest_sha256, result_channel_id, created_at_us
) VALUES(?, 'operator', 'operator', 'channel.create', 'channel-key', ?, ?, 1)`,
		testProjectA, digest, channelC)
	expectConstraint(t, db, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_scope, operation, idempotency_key,
request_digest_sha256, result_channel_id, result_message_id, created_at_us
) VALUES(?, 'operator', 'operator', 'channel.create', 'invalid-result', ?, ?, ?, 1)`,
		testProjectA, digest, channelB, testMessageA)
}

func TestImmediateWriteTransactionsSerializeConcurrentWriters(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	if _, err := store.DB().Exec("CREATE TABLE counter(value INTEGER NOT NULL) STRICT; INSERT INTO counter VALUES(0)"); err != nil {
		t.Fatal(err)
	}

	const writers = 24
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := store.BeginWrite(ctx)
			if err != nil {
				errs <- err
				return
			}
			defer tx.Rollback() //nolint:errcheck
			if _, err := tx.ExecContext(ctx, "UPDATE counter SET value = value + 1"); err != nil {
				errs <- err
				return
			}
			if err := tx.Commit(); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("writer: %v", err)
	}
	var got int
	if err := store.DB().QueryRow("SELECT value FROM counter").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != writers {
		t.Fatalf("counter = %d, want %d", got, writers)
	}
}

func TestRollbackLeavesNoPartialWrite(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	if _, err := store.DB().Exec("CREATE TABLE rollback_probe(value INTEGER NOT NULL) STRICT; INSERT INTO rollback_probe VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	tx, err := store.BeginWrite(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE rollback_probe SET value = 2"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var got int
	if err := store.DB().QueryRow("SELECT value FROM rollback_probe").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("value after rollback = %d, want 1", got)
	}
}

func TestSubprocessCrashBeforeVersusAfterCommit(t *testing.T) {
	path := privateDBPath(t)
	store := openTestStore(t, testProjectA, path)
	if _, err := store.DB().Exec("CREATE TABLE crash_probe(value INTEGER NOT NULL) STRICT; INSERT INTO crash_probe VALUES(0)"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	runCrashHelper(t, path, "before")
	store = openTestStore(t, testProjectA, path)
	assertSingleInt(t, store.DB(), "SELECT value FROM crash_probe", 0)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	runCrashHelper(t, path, "after")
	store = openTestStore(t, testProjectA, path)
	assertSingleInt(t, store.DB(), "SELECT value FROM crash_probe", 2)
}

func TestStorageCrashHelper(t *testing.T) {
	mode := os.Getenv("TEAMUP_STORAGE_CRASH_MODE")
	if mode == "" {
		return
	}
	store, err := Open(testProjectA, os.Getenv("TEAMUP_STORAGE_CRASH_PATH"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(10)
	}
	tx, err := store.BeginWrite(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(11)
	}
	if _, err := tx.Exec("UPDATE crash_probe SET value = 2"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(12)
	}
	if mode == "after" {
		if err := tx.Commit(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(13)
		}
	}
	os.Exit(0)
}

func openTestStore(t *testing.T, projectID, path string) *Store {
	t.Helper()
	store, err := Open(projectID, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return store
}

func openMigrationTestStore(t *testing.T, projectID, path string) *Store {
	t.Helper()
	store, err := OpenWithOptions(projectID, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return store
}

func privateDBPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "state", "room.sqlite3")
}

func migrationMapFS(t *testing.T) fstest.MapFS {
	t.Helper()
	data, err := fs.ReadFile(embeddedMigrations, "migrations/0001_core.sql")
	if err != nil {
		t.Fatal(err)
	}
	return fstest.MapFS{"migrations/0001_core.sql": &fstest.MapFile{Data: data}}
}

func migrationPrefixFS(t *testing.T, through int) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	result := make(fstest.MapFS)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		var number int
		if _, err := fmt.Sscanf(entry.Name(), "%04d_", &number); err != nil {
			t.Fatalf("parse migration %q: %v", entry.Name(), err)
		}
		if number > through {
			continue
		}
		name := "migrations/" + entry.Name()
		data, err := fs.ReadFile(embeddedMigrations, name)
		if err != nil {
			t.Fatal(err)
		}
		result[name] = &fstest.MapFile{Data: data}
	}
	return result
}

func cloneMapFS(source fstest.MapFS) fstest.MapFS {
	result := make(fstest.MapFS, len(source))
	for name, file := range source {
		copyFile := *file
		copyFile.Data = append([]byte(nil), file.Data...)
		result[name] = &copyFile
	}
	return result
}

func assertPragma[T comparable](t *testing.T, db *sql.DB, name string, want T) {
	t.Helper()
	var got T
	if err := db.QueryRow("PRAGMA " + name).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("PRAGMA %s = %v, want %v", name, got, want)
	}
}

func assertConnPragma[T comparable](t *testing.T, ctx context.Context, conn *sql.Conn, index int, name string, want T) {
	t.Helper()
	var got T
	if err := conn.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("connection %d PRAGMA %s = %v, want %v", index, name, got, want)
	}
}

func insertAgentMember(t *testing.T, db *sql.DB, memberID, subject string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO members(
member_id, kind, display_name, status, created_at_us, updated_at_us
) VALUES(?, 'agent', ?, 'active', 1, 1)`, memberID, subject); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_members(
member_id, connector_namespace, connector_subject_value
) VALUES(?, 'fixture', ?)`, memberID, subject); err != nil {
		t.Fatal(err)
	}
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func expectConstraint(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err == nil {
		t.Fatal("constraint-violating statement succeeded")
	}
}

func runCrashHelper(t *testing.T, path, mode string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStorageCrashHelper$")
	cmd.Env = append(os.Environ(),
		"TEAMUP_STORAGE_CRASH_MODE="+mode,
		"TEAMUP_STORAGE_CRASH_PATH="+path,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("crash helper %s: %v\n%s", mode, err, output)
	}
}

func assertSingleInt(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("query %q = %d, want %d", query, got, want)
	}
}

func TestByocEnrollmentBackfillSelectsActiveUnmanagedAgentsOnly(t *testing.T) {
	const (
		active   = "mem_00000000000000000000000001"
		dismiss  = "mem_00000000000000000000000002"
		managed  = "mem_00000000000000000000000003"
		released = "mem_00000000000000000000000005"
	)
	path := privateDBPath(t)
	oldStore, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 7)})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, subject string }{{active, "active"}, {dismiss, "dismissed"}, {managed, "managed"}, {released, "released"}} {
		insertAgentMember(t, oldStore.DB(), row.id, row.subject)
	}
	mustExec(t, oldStore.DB(), "UPDATE members SET updated_at_us = 42, created_at_us = 42 WHERE member_id = ?", active)
	mustExec(t, oldStore.DB(), "UPDATE members SET status = 'dismissed', dismissed_at_us = 1 WHERE member_id = ?", dismiss)
	for _, owner := range []struct{ id, mode string }{{managed, "managed"}, {released, "byoc"}} {
		mustExec(t, oldStore.DB(), `INSERT INTO agent_control_owners(member_id, control_mode, owner_binding_id, owner_acquisition_id, ownership_revision)
VALUES(?, ?, ?, 'acquisition', 1)`, owner.id, owner.mode, "binding-"+owner.id)
	}
	if err := oldStore.Close(); err != nil {
		t.Fatal(err)
	}

	current, err := OpenWithOptions(testProjectA, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations", 40)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM agent_members WHERE byoc_enrolled_at_us IS NOT NULL", 1)
	// The backfilled value is a surrogate (the member's creation time).
	assertSingleInt(t, current.DB(), "SELECT byoc_enrolled_at_us FROM agent_members WHERE member_id = '"+active+"'", 42)
	assertSingleInt(t, current.DB(), "SELECT byoc_enrollment_revision FROM agent_members WHERE member_id = '"+active+"'", 1)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM agent_members WHERE byoc_enrollment_revision = 0", 3)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM agent_join_intents", 0)

	backup, err := sql.Open("sqlite", "file:"+PreMigrationBackupPath(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	assertSingleInt(t, backup, "SELECT count(*) FROM schema_migrations", 7)
	assertSingleText(t, backup, "PRAGMA integrity_check", "ok")
}

func TestEpochMigrationDefaultsExistingRows(t *testing.T) {
	path := privateDBPath(t)
	oldStore, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 8)})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, oldStore.DB(), `INSERT INTO members(member_id, kind, display_name, status, created_at_us, updated_at_us, revision)
VALUES(?, 'agent', 'Epoch fixture', 'active', 1, 1, 1)`, testMemberA)
	mustExec(t, oldStore.DB(), `INSERT INTO logical_sessions(session_id, server_instance_id, role, acting_member_id, adapter_id, adapter_version,
status, issued_at_us, last_renewed_at_us, expires_at_us) VALUES('ses_00000000000000000000000000', 'instance', 'agent', ?, 'adapter', '1',
'active', 1, 1, 1)`, testMemberA)
	if err := oldStore.Close(); err != nil {
		t.Fatal(err)
	}

	current, err := OpenWithOptions(testProjectA, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM members WHERE authority_epoch <> 1", 0)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM members WHERE authority_epoch = 1 AND kind <> 'system'", 1)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM logical_sessions WHERE member_epoch IS NOT NULL", 0)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM sqlite_schema WHERE name = 'report_grants'", 0)
}
