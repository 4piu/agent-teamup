//go:build acceptance

package at141

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

// oldCommit is the build the live room ran before the 2026-10-22 install
// (backup upgrade-49c9ffbf-20261021T0024Z). AT141_OLD_COMMIT overrides it.
func oldCommit() string {
	if commit := os.Getenv("AT141_OLD_COMMIT"); commit != "" {
		return commit
	}
	return "49c9ffbf"
}

// T-5 (AT-141 A1): the live install as it happened. The room and a joined
// BYOC Claude connector run the old build; the room is stopped, the new build
// is installed and the database upgraded by hand, the room restarts, and the
// connector process keeps running the old code. With the conversation idle,
// an urgent message must wake it, or the mismatch must be visible: the
// connector must not say it's connected. The test reports which happened.
func TestT5OldConnectorAcrossInstall(t *testing.T) {
	old := buildAt(t, oldCommit())
	r := newRoomWith(t, old, old)
	c := r.joinClaude("41000000-0000-4000-8000-000000000005")
	baseline(t, r, c)
	roomID := r.roomID()
	r.mustRun(r.path, "server", "down")
	r.install(builtBinary)
	migrate(t, roomID, r.path)
	r.up()
	t.Logf("server now runs the new build; the connector process still runs %s", oldCommit())
	time.Sleep(20 * time.Second) // idle: no tool call, no typing
	id := r.send(c.memberID, "AT-141 T-5 urgent after the install, idle", "urgent")
	select {
	case wake := <-c.wakes:
		t.Logf("T-5 outcome: the old connector WAS woken: %q", wake)
		c.readAndAcknowledge(id)
		return
	case err := <-c.socketErr:
		t.Fatal(err)
	case <-time.After(wakeWithin):
	}
	connected, status := c.connected()
	if connected {
		t.Fatalf("T-5 outcome: no wake within %s, and the old connector still says connected (an invisible mismatch): %s", wakeWithin, status)
	}
	t.Logf("T-5 outcome: no wake, but the mismatch is visible: %s", status)
}

// migrate applies the pending room migrations by hand, as the live install did
// (production refuses an older format by design).
func migrate(t *testing.T, roomID, projectPath string) {
	t.Helper()
	path := filepath.Join(projectPath, ".teamup", "data", "room.sqlite3")
	store, err := storage.OpenWithOptions(roomID, path, storage.Options{})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if store, err = storage.Open(roomID, path); err != nil {
		t.Fatalf("production open after the migration: %v", err)
	}
	_ = store.Close()
}
