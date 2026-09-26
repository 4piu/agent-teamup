package webui

import (
	"encoding/json"
	"os"
	"testing"
)

func TestManifestIsManualPermissionlessClient(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ManifestVersion int      `json:"manifest_version"`
		PluginID        string   `json:"plugin_id"`
		ComponentKind   string   `json:"component_kind"`
		StartupModes    []string `json:"startup_modes"`
		Permissions     []string `json:"requested_permissions"`
		ManagedAdapters []any    `json:"managed_adapters"`
		Operations      []any    `json:"operations"`
		Entrypoint      struct {
			Executable string   `json:"executable"`
			Arguments  []string `json:"arguments"`
		} `json:"entrypoint"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.ManifestVersion != 2 || document.PluginID != webUIPluginID || document.ComponentKind != "client" {
		t.Fatalf("manifest identity = %#v", document)
	}
	if len(document.StartupModes) != 1 || document.StartupModes[0] != "manual" || len(document.Permissions) != 0 || len(document.ManagedAdapters) != 0 || len(document.Operations) != 0 {
		t.Fatalf("manifest authority = %#v", document)
	}
	if document.Entrypoint.Executable != "teamup-webui" || len(document.Entrypoint.Arguments) != 0 {
		t.Fatalf("manifest entrypoint = %#v", document.Entrypoint)
	}
}
