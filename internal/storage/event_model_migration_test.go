package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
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
	// The current session-owned schema removes the historical generation field.
	assertSingleInt(t, upgraded.DB(), `SELECT count(*) FROM pragma_table_info('plugin_service_sessions') WHERE name='generation'`, 0)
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

func TestEventModelMigrationBackfillsRepresentativeCommandVolume(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 29)})
	if err != nil {
		t.Fatal(err)
	}
	db := old.DB()
	insertFinalityService(t, db)
	const commands = 5000
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	commandInsert, err := tx.Prepare(`INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,
operation_id,operation_version,operation_destructive,arguments_json,result_schema_json,
requester_role,requester_scope,idempotency_key,request_digest_sha256,state,created_at_us,updated_at_us)
VALUES(?,?,?,'echo',1,1,'{}','{}','operator','operator',?,zeroblob(32),'accepted',1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	eventInsert, err := tx.Prepare(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,
committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,payload_json)
VALUES(?,?,'service.command.accepted',1,?,'system','service_command',?,'echo',json_object('service_id',?))`)
	if err != nil {
		t.Fatal(err)
	}
	for index := 1; index <= commands; index++ {
		commandID := fmt.Sprintf("cmd_%026d", index)
		if _, err := commandInsert.Exec(commandID, finalityService, finalitySession, fmt.Sprintf("key-%d", index)); err != nil {
			t.Fatal(err)
		}
		if _, err := eventInsert.Exec(index, fmt.Sprintf("evt_%026d", index), index, commandID, finalityService); err != nil {
			t.Fatal(err)
		}
	}
	if err := commandInsert.Close(); err != nil {
		t.Fatal(err)
	}
	if err := eventInsert.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	upgraded := openMigrationTestStore(t, testProjectA, path)
	defer upgraded.Close()
	if elapsed := time.Since(started); elapsed >= 15*time.Second {
		t.Fatalf("0030 migration elapsed %v, want well inside 30s open budget", elapsed)
	}
	assertSingleInt(t, upgraded.DB(), `SELECT count(*) FROM plugin_service_commands
WHERE accepted_event_sequence IS NOT creation_sequence`, 0)
	assertSingleInt(t, upgraded.DB(), `SELECT count(*) FROM plugin_service_commands
WHERE accepted_event_sequence IS NOT NULL`, commands)
	assertSingleInt(t, upgraded.DB(), `SELECT count(*) FROM durable_events
WHERE target_service_id='`+finalityService+`'`, commands)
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
