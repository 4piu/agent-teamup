//go:build acceptance

package at141

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	// From here the project runs the build under test, which has no `server
	// on-demand`: the same timeline steps are `config set on_demand` (P2 D9).
	// Before the install the old build's own command is kept.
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
	if migrator, ok := migrators[builtBinary]; ok {
		if output, err := exec.Command(migrator, roomID, path).CombinedOutput(); err != nil {
			t.Fatalf("migrate with the build under test: %v\n%s", err, output)
		}
		return
	}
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

// T-9 (AT-141 part 2): the 2026-10-22 install, step for step, from Claude-PM's
// transcript. The connector runs the old build throughout, as PID 5300 did:
//
//	06:46:02 on-demand off, server down (54 s with no server, the database migrated in place)
//	06:46:57 install done, on-demand on, server ensure
//	06:47:48 on-demand off, server down (the manager store migrated)
//	06:47:57 on-demand on, server ensure
//
// then idle, then an urgent message. AT141_OUTAGE scales the first outage (s).
func TestT9InstallTimelineReplay(t *testing.T) {
	old := buildAt(t, oldCommit())
	r := newRoomWith(t, old, old)
	r.mustRun(r.path, "config", "set", "on_demand", "true")
	c := r.joinClaude("41000000-0000-4000-8000-000000000009")
	baseline(t, r, c)
	roomID := r.roomID()
	outage := 54 * time.Second
	if v, err := strconv.Atoi(os.Getenv("AT141_OUTAGE")); err == nil && v > 0 {
		outage = time.Duration(v) * time.Second
	}
	r.mustRun(r.path, "config", "set", "on_demand", "false")
	r.mustRun(r.path, "server", "down")
	time.Sleep(outage / 2)
	r.install(builtBinary)
	migrate(t, roomID, r.path)
	time.Sleep(outage / 2)
	r.mustRun(r.path, "config", "set", "on_demand", "true")
	r.mustRun(r.path, "server", "ensure")
	time.Sleep(50 * time.Second)
	r.mustRun(r.path, "config", "set", "on_demand", "false")
	r.mustRun(r.path, "server", "down")
	time.Sleep(9 * time.Second)
	r.mustRun(r.path, "config", "set", "on_demand", "true")
	r.mustRun(r.path, "server", "ensure")
	t.Logf("replayed the install timeline; the connector still runs %s", oldCommit())
	time.Sleep(60 * time.Second) // idle
	id := r.send(c.memberID, "AT-141 T-9 urgent after the install timeline", "urgent")
	select {
	case wake := <-c.wakes:
		t.Logf("T-9 outcome: woken: %q", wake)
		c.readAndAcknowledge(id)
	case err := <-c.socketErr:
		t.Fatal(err)
	case <-time.After(wakeWithin):
		connected, status := c.connected()
		t.Fatalf("T-9 outcome: no wake within %s after the install timeline (connector says connected=%v): %s", wakeWithin, connected, status)
	}
}
