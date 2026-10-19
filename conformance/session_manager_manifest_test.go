package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	if manifest.PluginID != "teamup.session-manager" || len(manifest.Operations) != 24 {
		t.Fatalf("session-manager manifest = %#v", manifest)
	}
	foundEnroll, foundCandidates, foundSpawnOptions, foundPause, foundStop := false, false, false, false, false
	foundConversation, foundMessage, foundMessageSteer, foundProcesses := false, false, false, false
	for _, operation := range manifest.Operations {
		wantCallers := []plugins.CallerRole{plugins.CallerOperator}
		if operation.ID == "worker.turns" || operation.ID == "worker.conversation" || operation.ID == "worker.conversation-item" || operation.ID == "worker.processes" || strings.HasPrefix(operation.ID, "worker.message") {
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
