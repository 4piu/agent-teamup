package storage

import (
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
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM schema_migrations", 39)
	assertSingleInt(t, current.DB(), "SELECT count(*) FROM room_instructions", 0)
	mustExec(t, current.DB(), `INSERT INTO room_instructions VALUES(1, '', 7, 'operator', NULL, 12)`)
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
	mustExec(t, store.DB(), `INSERT INTO room_instructions VALUES(1, ?, 1, 'system', NULL, 0)`, strings.Repeat("a", 64))
	for _, query := range []string{
		`INSERT INTO room_instructions VALUES(1, 'second', 2, 'system', NULL, 0)`,
		`INSERT INTO room_instructions VALUES(2, 'wrong room', 1, 'system', NULL, 0)`,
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
