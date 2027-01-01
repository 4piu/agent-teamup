package storage

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/fstest"
)

func TestOpenRefusesInvalidLedgerWithoutCheckpointingWAL(t *testing.T) {
	for _, tc := range []struct {
		name, ledgerSQL, detail string
		want                    error
	}{
		{"newer", "INSERT INTO schema_migrations VALUES(3,'newer.sql',zeroblob(32),1)", "", ErrDatabaseNewer},
		{"checksum", "UPDATE schema_migrations SET checksum_sha256=zeroblob(32) WHERE migration_number=2", "", ErrMigrationChecksum},
		{"missing predecessor", "DELETE FROM schema_migrations WHERE migration_number=1", "applied migrations missing predecessor 1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := privateDBPath(t)
			migrations := refusalTestMigrations(t)
			store, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrations})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestLeaveCommittedLedgerInWAL$")
			cmd.Env = append(os.Environ(), "TEAMUP_TEST_WAL_PATH="+path, "TEAMUP_TEST_WAL_SQL="+tc.ledgerSQL)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("leave uncheckpointed ledger: %v\n%s", err, out)
			}

			before := make(map[string][]byte)
			for _, file := range []string{path, path + "-wal"} {
				data, err := os.ReadFile(file)
				if err != nil || len(data) == 0 {
					t.Fatalf("read fixture %s: %d bytes, %v", file, len(data), err)
				}
				before[file] = data
			}
			if store, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrations}); store != nil || err == nil ||
				(tc.want != nil && !errors.Is(err, tc.want)) || (tc.detail != "" && !strings.Contains(err.Error(), tc.detail)) {
				if store != nil {
					store.Close()
				}
				t.Fatalf("open invalid ledger: store %v, error %v", store, err)
			}
			for file, old := range before {
				if data, err := os.ReadFile(file); err != nil || !bytes.Equal(data, old) {
					t.Errorf("refusal altered %s: %v", file, err)
				}
			}
			if _, err := os.Stat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("backup lookup: %v, want no backup", err)
			}
		})
	}
}

func TestLeaveCommittedLedgerInWAL(t *testing.T) {
	path := os.Getenv("TEAMUP_TEST_WAL_PATH")
	if path == "" {
		return
	}
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: refusalTestMigrations(t)})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, store.DB(), "PRAGMA wal_autocheckpoint=0")
	mustExec(t, store.DB(), os.Getenv("TEAMUP_TEST_WAL_SQL"))
	// Simulate process loss after commit, before SQLite checkpoints on close.
	os.Exit(0)
}

func refusalTestMigrations(t *testing.T) fstest.MapFS {
	t.Helper()
	migrations := migrationMapFS(t)
	migrations["migrations/0002_probe.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE probe(value TEXT);")}
	return migrations
}

func TestOpenRecoversHotRollbackJournal(t *testing.T) {
	path := privateDBPath(t)
	migrations := refusalTestMigrations(t)
	store, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, store.DB(), "CREATE TABLE recovery_probe(id INTEGER PRIMARY KEY, payload BLOB)")
	mustExec(t, store.DB(), "INSERT INTO recovery_probe VALUES (1, randomblob(262144)), (2, randomblob(262144)), (3, randomblob(262144))")
	var originals [3][]byte
	for i := range originals {
		if err := store.DB().QueryRow("SELECT payload FROM recovery_probe WHERE id=?", i+1).Scan(&originals[i]); err != nil {
			t.Fatal(err)
		}
	}
	assertSingleText(t, store.DB(), "PRAGMA journal_mode=DELETE", "delete")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestLeaveHotRollbackJournal$")
	cmd.Env = append(os.Environ(), "TEAMUP_TEST_ROLLBACK_PATH="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("leave hot rollback journal: %v\n%s", err, out)
	}
	if journal, err := os.Stat(path + "-journal"); err != nil || journal.Size() == 0 {
		t.Fatalf("hot rollback journal missing or empty: %v", err)
	}
	if spilled, err := os.ReadFile(path); err != nil || bytes.Equal(before, spilled) {
		t.Fatalf("fixture did not spill dirty pages to the main file: %v", err)
	}

	store, err = OpenWithOptions(testProjectA, path, Options{Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i, original := range originals {
		var recovered []byte
		if err := store.DB().QueryRow("SELECT payload FROM recovery_probe WHERE id=?", i+1).Scan(&recovered); err != nil || !bytes.Equal(original, recovered) {
			t.Errorf("row %d did not recover the committed payload: %v", i+1, err)
		}
	}
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM recovery_probe", len(originals))
	if _, err := os.Stat(PreMigrationBackupPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup lookup after recovery with no migrations: %v", err)
	}
}

func TestLeaveHotRollbackJournal(t *testing.T) {
	path := os.Getenv("TEAMUP_TEST_ROLLBACK_PATH")
	if path == "" {
		return
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	assertSingleText(t, db, "PRAGMA journal_mode", "delete")
	db.SetMaxOpenConns(1)
	mustExec(t, db, "PRAGMA cache_size=2")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE recovery_probe SET payload=zeroblob(length(payload))"); err != nil {
		t.Fatal(err)
	}
	// Dirty pages have spilled, but the transaction has never committed.
	os.Exit(0)
}
