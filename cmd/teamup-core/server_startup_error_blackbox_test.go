package main

import (
	"database/sql"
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
	harness.mustRun(t, project, "server", "up", "-d")
	harness.mustRun(t, project, "server", "down")

	// Make the database one migration behind the executable.
	databasePath := filepath.Join(project, ".teamup", "data", "room.sqlite3")
	database, err := sql.Open("sqlite", "file:"+databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("DELETE FROM schema_migrations WHERE migration_number = (SELECT max(migration_number) FROM schema_migrations)"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	output, err := harness.run(project, nil, "server", "up", "-d")
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(output, "the server exited during startup") || !strings.Contains(output, "unsupported older format") ||
		strings.Contains(output, "context deadline exceeded") || strings.Contains(output, "teamup: teamup:") {
		t.Fatalf("start error = %v\n%s", err, output)
	}
	// It fails as the child exits, well before the readiness timeout.
	if elapsed > 5*time.Second {
		t.Fatalf("start took %s", elapsed)
	}
	logged, readErr := os.ReadFile(filepath.Join(project, ".teamup", "logs", "server.stderr.log"))
	if readErr != nil || !strings.Contains(string(logged), "unsupported older format") {
		t.Fatalf("server stderr log = %q, %v", logged, readErr)
	}
}
