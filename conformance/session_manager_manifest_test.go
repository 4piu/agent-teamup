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
	// P6-2a (P6 R-3, R-41; contract 2026-10-30-p6-2a-codex-contract-claude.md
	// §3 Registration): the session manager is a worker host reached through
	// the /v1/hosts routes. The 26 operations of the old host stack are
	// deleted, so the manifest declares none; it declares exactly the Antigravity,
	// Claude Code, Codex, Copilot and OpenCode adapters, in sorted order, and owns templates.json.
	if manifest.PluginID != "teamup.session-manager" || len(manifest.Operations) != 0 {
		t.Fatalf("session-manager plugin=%q operations=%d, want teamup.session-manager with none", manifest.PluginID, len(manifest.Operations))
	}
	adapters, _ := document["managed_adapters"].([]any)
	if len(adapters) != 5 {
		t.Fatalf("managed_adapters = %v, want exactly antigravity-acp, claude-stream-json, codex-app-server, copilot-acp and opencode-service", document["managed_adapters"])
	}
	for i, want := range [][3]string{{"antigravity-acp", "1", "antigravity"}, {"claude-stream-json", "1", "claude-code-session-v1"}, {"codex-app-server", "1", "codex"}, {"copilot-acp", "1", "copilot"}, {"opencode-service", "1", "opencode"}} {
		if a, _ := adapters[i].(map[string]any); a["adapter_id"] != want[0] || a["adapter_version"] != want[1] || a["subject_namespace"] != want[2] {
			t.Fatalf("managed_adapters[%d] = %v, want %v", i, adapters[i], want)
		}
	}
	if schemas, _ := document["config_schemas"].(map[string]any); schemas["templates.json"] == nil {
		t.Fatalf("the host owns the templates.json schema: config_schemas = %v", document["config_schemas"])
	}
}
