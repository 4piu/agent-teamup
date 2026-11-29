package sessionmanager_test

import (
	"encoding/json"
	"os"
	"testing"
)

// R-2/R-3/R-41 and S11: the host declares the one implemented adapter.
// Worker control uses room routes; the removed operation catalog and resource
// disclosures must not survive as a second public control surface.
func TestManifestDeclaresOnlyClaudeHost(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ManifestVersion int    `json:"manifest_version"`
		PluginID        string `json:"plugin_id"`
		ComponentKind   string `json:"component_kind"`
		Adapters        []struct {
			ID        string `json:"adapter_id"`
			Version   string `json:"adapter_version"`
			Namespace string `json:"subject_namespace"`
		} `json:"managed_adapters"`
		Operations    []json.RawMessage `json:"operations"`
		Disclosures   json.RawMessage   `json:"resource_disclosures"`
		ConfigSchemas map[string]string `json:"config_schemas"`
	}
	if err = json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.ManifestVersion != 2 || document.PluginID != "teamup.session-manager" || document.ComponentKind != "service" {
		t.Fatalf("host identity changed: %+v", document)
	}
	want := []struct{ id, namespace string }{{"antigravity-acp", "antigravity"}, {"claude-stream-json", "claude-code-session-v1"}, {"codex-app-server", "codex"}, {"copilot-acp", "copilot"}, {"opencode-service", "opencode"}}
	ok := len(document.Adapters) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = document.Adapters[i].ID == want[i].id && document.Adapters[i].Version == "1" && document.Adapters[i].Namespace == want[i].namespace
	}
	if !ok {
		t.Fatalf("P6-1 adapter declarations: %+v", document.Adapters)
	}
	if document.Operations == nil || len(document.Operations) != 0 {
		t.Fatal("legacy operation catalog remains")
	}
	if len(document.Disclosures) != 0 {
		t.Fatalf("legacy disclosures remain: %s", document.Disclosures)
	}
	// P2's configuration delivery is still part of the host bundle.
	if document.ConfigSchemas["plugins/teamup.session-manager.json"] != "schemas/plugin.schema.json" || document.ConfigSchemas["templates.json"] != "schemas/templates.schema.json" {
		t.Fatalf("host section schemas: %+v", document.ConfigSchemas)
	}
}
