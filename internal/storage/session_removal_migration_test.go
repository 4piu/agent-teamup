package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSessionRecordsRemoved(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := Open("prj_00000000000000000000000000", filepath.Join(dir, "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var count int
	if err := store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM sqlite_schema WHERE name='logical_sessions'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("session table remains")
	}
	for _, pair := range [][2]string{{"agent_members", "current_session_id"}, {"messages", "sender_session_id"}} {
		if err := store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, pair[0], pair[1]).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s.%s remains", pair[0], pair[1])
		}
	}
	rows, err := store.DB().QueryContext(context.Background(), `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
