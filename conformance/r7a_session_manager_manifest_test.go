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
	if manifest.PluginID != "teamup.session-manager" || len(manifest.Operations) != 8 {
		t.Fatalf("session-manager manifest = %#v", manifest)
	}
	foundEnroll := false
	for _, operation := range manifest.Operations {
		if len(operation.AllowedCallers) != 1 || operation.AllowedCallers[0] != plugins.CallerOperator {
			t.Fatalf("operation authority = %#v", operation)
		}
		if operation.ID == "worker.enroll" {
			foundEnroll = true
		}
	}
	if !foundEnroll {
		t.Fatal("session-manager manifest does not publish worker.enroll")
	}
}
