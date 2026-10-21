package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
)

func TestEventModelMigrationSeedsDeletedTailAndBackfillsCommands(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 29)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertFinalityService(t, db)
	commandID := insertFinalityCommand(t, db, 1, "accepted")
	mustExec(t, db, `INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,
actor_role,affected_entity_type,affected_entity_id,operation,payload_json)
VALUES(7,'evt_00000000000000000000000007','service.command.accepted',1,7,'system',
'service_command',?,'echo',json_object('service_id',?))`, commandID, finalityService)
	// Deleting the tail distinguishes the AUTOINCREMENT high mark from max(row).
	mustExec(t, db, `INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,
actor_role,affected_entity_type,affected_entity_id,payload_json)
VALUES(50,'evt_00000000000000000000000050','private.deleted',1,50,'system','room',?,'{}')`, testProjectA)
	mustExec(t, db, `DELETE FROM durable_events WHERE sequence=50`)
	rollback := filepath.Join(filepath.Dir(path), "rollback.sqlite3")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(path, rollback, 0o600); err != nil {
		t.Fatal(err)
	}

	upgraded := openMigrationTestStore(t, testProjectA, path)
	defer upgraded.Close()
	assertSingleInt(t, upgraded.DB(), `SELECT next FROM project_sequence WHERE singleton=1`, 51)
	assertSingleInt(t, upgraded.DB(), `SELECT floor FROM project_sequence WHERE singleton=1`, 50)
	assertSingleInt(t, upgraded.DB(), `SELECT accepted_event_sequence FROM plugin_service_commands WHERE command_id='`+commandID+`'`, 7)
	assertSingleText(t, upgraded.DB(), `SELECT target_service_id FROM durable_events WHERE sequence=7`, finalityService)
	assertSingleInt(t, upgraded.DB(), `SELECT generation FROM plugin_service_sessions WHERE session_id='`+finalitySession+`'`, 0)
	assertSingleText(t, upgraded.DB(), `PRAGMA integrity_check`, "ok")
	assertSingleInt(t, upgraded.DB(), `SELECT count(*) FROM pragma_foreign_key_check`, 0)

	info, err := os.Stat(PreMigrationBackupPath(path))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("migration backup: info=%v err=%v", info, err)
	}
	backup, err := sql.Open("sqlite", "file:"+PreMigrationBackupPath(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	assertSingleInt(t, backup, `SELECT count(*) FROM schema_migrations`, 29)
	assertSingleInt(t, backup, `SELECT count(*) FROM durable_events`, 1)

	// Rollback is restoring untouched 0029 bytes and opening with the prior
	// migration set. The prior binary refuses the migrated copy.
	prior, err := OpenWithOptions(testProjectA, rollback, Options{Migrations: migrationPrefixFS(t, 29)})
	if err != nil {
		t.Fatalf("open restored 0029 copy: %v", err)
	}
	prior.Close()
	if _, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 29)}); !errors.Is(err, ErrDatabaseNewer) {
		t.Fatalf("prior binary on 0030 = %v, want ErrDatabaseNewer", err)
	}
}

func TestProjectSequenceAllocatorSerializesCommittedWriters(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	const writers = 24
	sequences := make(chan int64, writers)
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := store.BeginWrite(context.Background())
			if err == nil {
				var sequence int64
				sequence, err = AllocateProjectSequence(context.Background(), tx)
				if err == nil {
					err = tx.Commit()
				}
				if err == nil {
					sequences <- sequence
				}
			}
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	close(sequences)
	got := make([]int, 0, writers)
	for sequence := range sequences {
		got = append(got, int(sequence))
	}
	sort.Ints(got)
	for index, sequence := range got {
		if sequence != index+1 {
			t.Fatalf("sequences = %v", got)
		}
	}
	assertSingleInt(t, store.DB(), `SELECT next-1 FROM project_sequence WHERE singleton=1`, writers)
}

func copyFile(source, target string, mode os.FileMode) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, data, mode)
}
