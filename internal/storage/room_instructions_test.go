package storage

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRoomInstructionsMigrationDoesNotBackfillAndPreservesCurrent(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 21)})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations", 53)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM room_instructions", 0)
	mustExec(t, current.DB(), `INSERT INTO room_instructions(singleton, instruction_digest, revision, author_role, author_member_id, updated_at_us) VALUES(1, '', 7, 'operator', NULL, 12)`)
	if err := current.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, reopened.DB(), "SELECT revision FROM room_instructions", 7)
	assertSingleInt(t, reopened.DB(), "SELECT length(instruction_digest) FROM room_instructions", 0)
	assertSingleInt(t, reopened.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestRoomInstructionsStorageBoundsAndSingleCurrentRow(t *testing.T) {
	store := openMigrationTestStore(t, testProjectA, privateDBPath(t))
	mustExec(t, store.DB(), `INSERT INTO room_instructions(singleton, instruction_digest, revision, author_role, author_member_id, updated_at_us) VALUES(1, ?, 1, 'system', NULL, 0)`, strings.Repeat("a", 64))
	for _, query := range []string{
		`INSERT INTO room_instructions(singleton, instruction_digest, revision, author_role, author_member_id, updated_at_us) VALUES(1, 'second', 2, 'system', NULL, 0)`,
		`INSERT INTO room_instructions(singleton, instruction_digest, revision, author_role, author_member_id, updated_at_us) VALUES(2, 'wrong room', 1, 'system', NULL, 0)`,
		`UPDATE room_instructions SET revision=0`,
		`UPDATE room_instructions SET author_role='agent'`,
		`UPDATE room_instructions SET author_member_id='mem_00000000000000000000000001'`,
		`UPDATE room_instructions SET updated_at_us=-1`,
	} {
		if _, err := store.DB().Exec(query); err == nil {
			t.Fatalf("constraint accepted: %s", query)
		}
	}
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM pragma_table_info('room_instructions') WHERE name = 'instruction_text'", 0)
}

func TestCoordinatorRoomInstructionsMigrationPreservesPolicy(t *testing.T) {
	path := privateDBPath(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 31)})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, old.DB(), `INSERT INTO room_instructions VALUES(1, 'existing policy', 8, 'operator', NULL, 42)`)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current := openMigrationTestStore(t, testProjectA, path)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM room_instructions WHERE instruction_digest='' AND revision=8 AND author_role='operator' AND author_member_id IS NULL AND updated_at_us=42", 1)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

// Migration 0035 adds the member address to durable events; existing rows stay
// unaddressed.
func TestEventMemberTargetColumnExistsAndIsNullForOldRows(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM pragma_table_info('durable_events') WHERE name='target_member_id'", 1)
	assertSingleInt(t, store.DB(), "SELECT count(*) FROM durable_events WHERE target_member_id IS NOT NULL", 0)
}

func TestInstructionChangeSequenceMigration(t *testing.T) {
	for _, test := range []struct {
		name                string
		floor, roomSequence int
	}{
		{"room_retained", 39, 57},
		{"room_pruned", 60, 60},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := privateDBPath(t)
			old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 50)})
			if err != nil {
				t.Fatal(err)
			}
			db := old.DB()
			const retainedChannel = "chn_00000000000000000000000002"
			mustExec(t, db, `UPDATE project_sequence SET next=100, floor=? WHERE singleton=1`, test.floor)
			mustExec(t, db, `INSERT INTO room_instructions VALUES(1, '', 3, 'operator', NULL, 12)`)
			for id, name := range map[string]string{testChannelA: "pruned", retainedChannel: "retained"} {
				mustExec(t, db, `INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us)
		VALUES(?,?,0,'active',1,1)`, id, name)
				mustExec(t, db, `INSERT INTO channel_instructions VALUES(?, '', 2, 'operator', NULL, 12)`, id)
			}
			for _, event := range []struct {
				sequence     int
				kind, source string
			}{
				{40, "room", testProjectA},
				{57, "room", testProjectA},
				{32, "channel", testChannelA},
				{71, "channel", retainedChannel},
				{92, "channel", retainedChannel},
			} {
				eventType := event.kind + ".instructions.updated"
				mustExec(t, db, `INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,
		actor_role,affected_entity_type,affected_entity_id,affected_revision,operation,payload_json)
		VALUES(?,?,?,1,12,'system',?,?,1,?,'{}')`, event.sequence, fmt.Sprintf("evt_%026d", event.sequence),
					eventType, event.kind, event.source, eventType)
			}
			mustExec(t, db, `DELETE FROM durable_events WHERE sequence <= ?`, test.floor)
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			unmigrated, err := Open(testProjectA, path)
			if unmigrated != nil {
				_ = unmigrated.Close()
			}
			if !errors.Is(err, ErrLegacyFormat) {
				t.Errorf("opening previous schema: got %v, want %v", err, ErrLegacyFormat)
			}

			migrated := openMigrationTestStore(t, testProjectA, path)
			assertSingleInt(t, migrated.DB(), `SELECT changed_sequence FROM room_instructions WHERE revision=3`, test.roomSequence)
			assertSingleInt(t, migrated.DB(), `SELECT changed_sequence FROM channel_instructions WHERE channel_id='`+testChannelA+`' AND revision=2`, test.floor)
			assertSingleInt(t, migrated.DB(), `SELECT changed_sequence FROM channel_instructions WHERE channel_id='`+retainedChannel+`' AND revision=2`, 92)
			assertSingleInt(t, migrated.DB(), `SELECT count(*) FROM pragma_foreign_key_check`, 0)
			if err := migrated.Close(); err != nil {
				t.Fatal(err)
			}
			current, err := Open(testProjectA, path)
			if err != nil {
				t.Fatal(err)
			}
			defer current.Close()
		})
	}
}
