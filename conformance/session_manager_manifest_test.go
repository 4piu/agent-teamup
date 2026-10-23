package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func TestR7ASessionManagerManifestUsesPublicPluginContract(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entrypoint, ok := document["entrypoint"].(map[string]any)
	if !ok {
		t.Fatal("session-manager manifest has no entrypoint object")
	}
	entrypoint["executable"] = executable
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := plugins.LoadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	// The public catalog, accepted conversation/process extensions,
	// and frozen AT-184 decisions 1-3 define this exact surface.
	wantOperations := map[string]struct {
		version     int
		destructive bool
		coordinator bool
	}{
		"worker.spawn-options":     {1, false, false},
		"worker.spawn":             {3, true, true},
		"worker.enroll":            {4, true, true},
		"worker.enroll-candidates": {1, false, false},
		"worker.list":              {1, false, false},
		"worker.processes":         {1, false, true},
		"worker.inspect":           {1, false, false},
		"worker.turns":             {1, false, true},
		"worker.conversation":      {1, false, true},
		"worker.conversation-item": {1, false, true},
		"worker.message":           {1, true, true},
		"worker.message-cancel":    {1, true, true},
		"worker.message-discard":   {1, true, true},
		"worker.message-resend":    {1, true, true},
		"worker.message-steer":     {1, true, true},
		"worker.configure-options": {1, false, false},
		"worker.configure":         {1, true, false},
		"controller.acquire":       {1, true, false},
		"controller.release":       {1, true, false},
		"worker.cancel":            {1, true, false},
		"worker.remove":            {2, true, true},
		"worker.close-unresolved":  {1, true, false},
		"controller.pause":         {1, true, false},
		"controller.stop-task":     {1, true, false},
		"worker.clear":             {1, true, true},
		"worker.compact":           {1, true, true},
	}
	if manifest.PluginID != "teamup.session-manager" || len(manifest.Operations) != len(wantOperations) {
		t.Fatalf("session-manager plugin=%q operations=%d, want teamup.session-manager with %d", manifest.PluginID, len(manifest.Operations), len(wantOperations))
	}
	seenOperations := make(map[string]bool, len(wantOperations))
	foundEnroll, foundCandidates, foundSpawnOptions, foundPause, foundStop := false, false, false, false, false
	foundConversation, foundMessage, foundMessageSteer, foundProcesses := false, false, false, false
	for _, operation := range manifest.Operations {
		want, known := wantOperations[operation.ID]
		if !known || seenOperations[operation.ID] {
			t.Fatalf("unexpected or duplicate operation %q", operation.ID)
		}
		seenOperations[operation.ID] = true
		if operation.Version != want.version || operation.Destructive != want.destructive {
			t.Fatalf("operation %s version/destructive=%d/%t, want %d/%t", operation.ID, operation.Version, operation.Destructive, want.version, want.destructive)
		}
		wantCallers := []plugins.CallerRole{plugins.CallerOperator}
		if want.coordinator {
			wantCallers = []plugins.CallerRole{plugins.CallerOperator, plugins.CallerCoordinator}
		}
		if len(operation.AllowedCallers) != len(wantCallers) {
			t.Fatalf("operation authority = %#v", operation)
		}
		for index := range wantCallers {
			if operation.AllowedCallers[index] != wantCallers[index] {
				t.Fatalf("operation authority = %#v", operation)
			}
		}
		if operation.ID == "worker.enroll" {
			foundEnroll = operation.Version == 4
		}
		if operation.ID == "worker.enroll-candidates" {
			foundCandidates = operation.Version == 1 && !operation.Destructive
		}
		if operation.ID == "worker.spawn-options" {
			foundSpawnOptions = operation.Version == 1
		}
		if operation.ID == "controller.pause" {
			foundPause = operation.Version == 1
		}
		if operation.ID == "controller.stop-task" {
			foundStop = operation.Version == 1 && operation.Destructive
		}
		if operation.ID == "worker.conversation" {
			foundConversation = operation.Version == 1 && !operation.Destructive
		}
		if operation.ID == "worker.message" {
			foundMessage = operation.Version == 1 && operation.Destructive
		}
		if operation.ID == "worker.message-steer" {
			foundMessageSteer = operation.Version == 1 && operation.Destructive
		}
		if operation.ID == "worker.processes" {
			foundProcesses = operation.Version == 1 && !operation.Destructive
		}
	}
	if !foundEnroll || !foundCandidates || !foundSpawnOptions || !foundPause || !foundStop || !foundConversation || !foundMessage || !foundMessageSteer || !foundProcesses {
		t.Fatal("session-manager manifest lacks the current worker enrollment/options/Pause/conversation contract")
	}
}
