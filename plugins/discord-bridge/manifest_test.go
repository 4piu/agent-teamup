package discordbridge_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestManifestDeclaresExactBridgeAuthority(t *testing.T) {
	data, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		PluginID             string            `json:"plugin_id"`
		ComponentKind        string            `json:"component_kind"`
		StartupModes         []string          `json:"startup_modes"`
		RequestedPermissions []string          `json:"requested_permissions"`
		Operations           []json.RawMessage `json:"operations"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	want := []string{"service.publish", "room.read", "events.read", "bridge.messages"}
	if document.PluginID != "teamup.discord-bridge" || document.ComponentKind != "service" ||
		!reflect.DeepEqual(document.StartupModes, []string{"manual", "with_project"}) ||
		!reflect.DeepEqual(document.RequestedPermissions, want) || len(document.Operations) != 0 {
		t.Fatalf("unexpected manifest authority: %#v", document)
	}
}
