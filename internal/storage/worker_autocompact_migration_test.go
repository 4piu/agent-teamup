package storage

import (
	"fmt"
	"strings"
	"testing"
)

func TestWorkerAutocompactMigrationPreservesCommands(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 39))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "worker")
	kinds := []string{"create", "add_existing", "pause", "resume", "start", "stop", "clear", "compact", "change_model", "stop_task", "remove"}
	for i, kind := range kinds {
		state := []string{"pending", "done", "refused", "failed", "unknown"}[i%5]
		var text any
		if state != "pending" {
			text = "original result"
		}
		mustExec(t, db, `INSERT INTO worker_commands(command_id,member_id,kind,args_json,sender_kind,sender_member_id,idempotency_key,state,result_text,result_json,created_at_us,updated_at_us) VALUES(?,?,?,'{"original":true}','member',?,?,?,?,'{"kept":1}',1,2)`, fmt.Sprintf("cmd_%026d", i), testMemberA, kind, testMemberA, fmt.Sprintf("key-%d", i), state, text)
	}
	before := snapshotMailboxQueryRows(t, db, `SELECT * FROM worker_commands ORDER BY command_id`)
	indexes := snapshotMailboxQueryRows(t, db, `SELECT name,sql FROM sqlite_schema WHERE tbl_name='worker_commands' AND type='index' ORDER BY name`)
	var schema string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='worker_commands'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	// Exercise the worker table rebuild and reopen the database before removing the old authority stores.
	middle := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 40))
	assertSingleInt(t, middle.DB(), "SELECT count(*) FROM schema_migrations", 40)
	if rows := snapshotMailboxQueryRows(t, middle.DB(), `SELECT * FROM worker_commands ORDER BY command_id`); rows != before {
		t.Fatalf("the worker table rebuild changed command rows: %s", rows)
	}
	assertSingleInt(t, middle.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
	if err := middle.Close(); err != nil {
		t.Fatal(err)
	}
	middle = openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 40))
	assertSingleInt(t, middle.DB(), "SELECT count(*) FROM schema_migrations", 40)
	assertSingleInt(t, middle.DB(), "SELECT count(*) FROM members WHERE kind='system'", 1)
	if err := middle.Close(); err != nil {
		t.Fatal(err)
	}
	current := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 41))
	db = current.DB()
	assertSingleInt(t, db, "SELECT count(*) FROM schema_migrations", 41)
	if after := snapshotMailboxQueryRows(t, db, `SELECT * FROM worker_commands ORDER BY command_id`); after != before {
		t.Fatalf("rows changed: %s -> %s", before, after)
	}
	if after := snapshotMailboxQueryRows(t, db, `SELECT name,sql FROM sqlite_schema WHERE tbl_name='worker_commands' AND type='index' ORDER BY name`); after != indexes {
		t.Fatalf("indexes changed: %s -> %s", indexes, after)
	}
	var afterSchema string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='worker_commands'`).Scan(&afterSchema); err != nil {
		t.Fatal(err)
	}
	// SQLite quotes the table name when ALTER TABLE renames it.
	afterSchema = strings.Replace(afterSchema, `"worker_commands"`, `worker_commands`, 1)
	if want := strings.Replace(schema, "'stop_task','remove'", "'stop_task','remove','change_autocompact'", 1); afterSchema != want {
		t.Fatalf("unexpected schema change:\n%s\nwant:\n%s", afterSchema, want)
	}
	if got := snapshotMailboxQueryRows(t, db, `PRAGMA foreign_key_check`); got != "null" {
		t.Fatalf("foreign keys: %s", got)
	}
	mustExec(t, db, `INSERT INTO worker_commands(command_id,member_id,kind,args_json,sender_kind,idempotency_key,state,created_at_us,updated_at_us) VALUES('cmd_00000000000000000000000100',?,'change_autocompact','{"autocompact":200000}','operator','new-limit','pending',3,3)`, testMemberA)
	if err := current.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 41))
	assertSingleInt(t, reopened.DB(), "SELECT count(*) FROM schema_migrations", 41)
	assertSingleInt(t, reopened.DB(), "SELECT count(*) FROM worker_commands WHERE kind='change_autocompact'", 1)
	assertSingleInt(t, reopened.DB(), "SELECT count(*) FROM members WHERE kind='system'", 1)
	assertSingleInt(t, reopened.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)

}
