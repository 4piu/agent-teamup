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
	// P6-1 (P6 R-3, R-41; system/room.md §1): the session manager is a worker
	// host reached through the /v1/hosts routes. The 26 operations of the
	// old host stack (worker.spawn … controller.stop-task, worker.clear,
	// worker.compact) are deleted, so the manifest declares none; it
	// declares exactly the Claude Code adapter and owns templates.json.
	if manifest.PluginID != "teamup.session-manager" || len(manifest.Operations) != 0 {
		t.Fatalf("session-manager plugin=%q operations=%d, want teamup.session-manager with none", manifest.PluginID, len(manifest.Operations))
	}
	adapters, _ := document["managed_adapters"].([]any)
	if len(adapters) != 1 {
		t.Fatalf("managed_adapters = %v, want exactly claude-stream-json in P6-1", document["managed_adapters"])
	}
	if a, _ := adapters[0].(map[string]any); a["adapter_id"] != "claude-stream-json" || a["adapter_version"] != "1" || a["subject_namespace"] != "claude-code-session-v1" {
		t.Fatalf("managed_adapters[0] = %v, want claude-stream-json/1/claude-code-session-v1", adapters[0])
	}
	if schemas, _ := document["config_schemas"].(map[string]any); schemas["templates.json"] == nil {
		t.Fatalf("the host owns the templates.json schema: config_schemas = %v", document["config_schemas"])
	}
}
