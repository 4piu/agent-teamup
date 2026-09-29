package discordbridge_test

import (
	"encoding/json"
	"os"
	"testing"
)

func TestManifestDeclaresBridgeService(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		PluginID      string            `json:"plugin_id"`
		ComponentKind string            `json:"component_kind"`
		Operations    []json.RawMessage `json:"operations"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.PluginID != "teamup.discord-bridge" || document.ComponentKind != "service" ||
		len(document.Operations) != 0 {
		t.Fatalf("unexpected manifest authority: %#v", document)
	}
}
