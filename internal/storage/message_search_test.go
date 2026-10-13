package storage

import (
	"strings"
	"testing"
)

// Migration 0016 indexes the messages a room already has, and its triggers
// keep the index exact for new and deleted messages.
func TestSearchMigrationIndexesExistingMessages(t *testing.T) {
	path := openPreMailboxFixture(t)
	old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 15)})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := old.DB().QueryRow(`SELECT content_text FROM messages ORDER BY accepted_sequence LIMIT 1`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	word := strings.Fields(text)[0]
	store := openMigrationTestStore(t, testProjectA, path)
	db := store.DB()
	var existing int
	if err := db.QueryRow(`SELECT count(*) FROM messages`).Scan(&existing); err != nil || existing == 0 {
		t.Fatalf("fixture messages = %d, %v", existing, err)
	}
	var indexed int
	if err := db.QueryRow(`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH ?`, `"`+strings.ReplaceAll(word, `"`, `""`)+`"`).Scan(&indexed); err != nil || indexed == 0 {
		t.Fatalf("existing text %q indexed = %d, %v", word, indexed, err)
	}
	// FTS5's own consistency check against the messages table.
	mustExec(t, db, `INSERT INTO messages_fts(messages_fts, rank) VALUES('integrity-check', 1)`)
	assertSingleInt(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
}
