package sessionmanager_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
)

// the host declares the one implemented adapter.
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
		t.Fatalf("managed adapter declarations: %+v", document.Adapters)
	}
	if document.Operations == nil || len(document.Operations) != 0 {
		t.Fatal("legacy operation catalog remains")
	}
	if len(document.Disclosures) != 0 {
		t.Fatalf("legacy disclosures remain: %s", document.Disclosures)
	}
	// Configuration delivery is still part of the host bundle.
	if len(document.ConfigSchemas) != 2 || document.ConfigSchemas["plugin.session-manager.json"] != "schemas/plugin.schema.json" || document.ConfigSchemas["templates.json"] != "schemas/templates.schema.json" {
		t.Fatalf("host section schemas: %+v", document.ConfigSchemas)
	}
}

func TestPackagedSettingsMatchTheSessionManagerSchema(t *testing.T) {
	schema, err := os.ReadFile("schemas/plugin.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := os.ReadFile("config-defaults/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := configprovider.CheckPluginFileAgainst(schema, defaults); err != nil {
		t.Fatal(err)
	}
	if err := configprovider.CheckPluginAnnotations(schema, defaults); err != nil {
		t.Fatal(err)
	}
}
