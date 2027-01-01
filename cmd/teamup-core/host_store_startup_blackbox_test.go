//go:build linux

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func TestRoomServesChatAfterAgentManagerRefusesItsDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping executable session-manager fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	root := harness.newProject(t, "host-store-refusal")
	harness.deferDown(t, root)
	installScratchSessionManager(t, harness, root, "/bin/false")
	harness.mustRun(t, root, "start")
	const manager = plugins.SessionManagerPluginID
	harness.mustRun(t, root, "plugin", "enable", manager, "--json")
	pluginStatus := func() plugins.PluginStatus {
		t.Helper()
		raw := harness.mustRun(t, root, "plugin", "status", manager, "--json")
		var response struct{ Plugin plugins.PluginStatus }
		if err := json.Unmarshal([]byte(raw), &response); err != nil {
			t.Fatalf("plugin status %q: %v", raw, err)
		}
		return response.Plugin
	}
	var status plugins.PluginStatus
	for limit := time.Now().Add(10 * time.Second); time.Now().Before(limit); time.Sleep(25 * time.Millisecond) {
		status = pluginStatus()
		if status.ServiceAvailability == plugins.ServiceAvailabilityReady {
			break
		}
	}
	if status.ServiceAvailability != plugins.ServiceAvailabilityReady || status.ServiceID == "" {
		t.Fatalf("session manager did not start on its initial store: %+v", status)
	}
	harness.mustRun(t, root, "stop")

	path := filepath.Join(root, ".teamup", "data", "host", status.ServiceID+".sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE unknown_format(value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if out := harness.mustRun(t, root, "start"); out != "Room running.\n" {
		t.Fatalf("room start: %q", out)
	}

	pluginLog := filepath.Join(root, ".teamup", "logs", "plugins", manager+".stderr.log")
	want := "The agents' database at " + path + " can't be used by this Teamup."
	var logged []byte
	for limit := time.Now().Add(10 * time.Second); time.Now().Before(limit); time.Sleep(25 * time.Millisecond) {
		logged, err = os.ReadFile(pluginLog)
		status = pluginStatus()
		if err == nil && strings.Contains(string(logged), want) && plugins.PluginStoppedAfterProblem(status) {
			break
		}
	}
	if !strings.Contains(string(logged), want) || !plugins.PluginStoppedAfterProblem(status) {
		t.Fatalf("expected plugin startup refusal in the plugin log and status: %+v\n%s", status, logged)
	}

	history := harness.mustRun(t, root, "history", "--limit", "1", "--json")
	if !json.Valid([]byte(history)) {
		t.Fatalf("room did not serve chat history: %s", history)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("host store changed on refusal: %v", err)
	}
	if _, err := os.Stat(path + ".pre-migration.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup lookup on refusal: %v, want no backup", err)
	}
}
