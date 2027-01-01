//go:build linux

package main

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A server that cannot open its database exits during startup. The starter
// reports the server's own reason at once, instead of a readiness timeout
// (the 2026-10-13 live room behind on migration 0015 showed only the timeout).
func TestServerStartupFailureReportsTheServersReason(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping executable server fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	project := harness.newProject(t, "startup-error")
	harness.deferDown(t, project)
	harness.mustRun(t, project, "start")
	harness.mustRun(t, project, "stop")

	// Record a migration from a newer executable.
	databasePath := filepath.Join(project, ".teamup", "data", "room.sqlite3")
	database, err := sql.Open("sqlite", "file:"+databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO schema_migrations(migration_number,migration_name,checksum_sha256,applied_at_us)
SELECT max(migration_number)+1,'newer.sql',zeroblob(32),1 FROM schema_migrations`); err != nil {
		t.Fatal(err)
	}
	// A refusal must leave the file unchanged even with a rollback journal.
	if _, err := database.Exec("PRAGMA journal_mode = DELETE"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	const want = "This project's chat database is from a newer Teamup. Run teamup update."
	started := time.Now()
	output, err := harness.run(project, nil, "start")
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(output, "the server exited during startup") || !strings.Contains(output, want) ||
		strings.Contains(output, "context deadline exceeded") || strings.Contains(output, "teamup: teamup:") {
		t.Fatalf("start error = %v\n%s", err, output)
	}
	// It fails as the child exits, well before the readiness timeout.
	if elapsed > 5*time.Second {
		t.Fatalf("start took %s", elapsed)
	}
	logged, readErr := os.ReadFile(filepath.Join(project, ".teamup", "logs", "server.log"))
	if readErr != nil || !strings.Contains(string(logged), want) {
		t.Fatalf("server stderr log = %q, %v", logged, readErr)
	}
	after, err := os.ReadFile(databasePath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("newer database changed after refusal: %v", err)
	}
	if _, err := os.Stat(databasePath + ".pre-migration.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("newer database backup lookup = %v, want no backup", err)
	}
}
