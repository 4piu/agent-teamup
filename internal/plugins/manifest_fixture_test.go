package plugins

import (
	"encoding/json"
	"testing"
)

func validManifestValue(executable string) map[string]any {
	return map[string]any{
		"manifest_version": ManifestVersion,
		"plugin_id":        "fixture.echo",
		"component_kind":   "service",
		"display_name":     "Fixture Echo",
		"plugin_version":   "1.2.3-test",
		"protocol":         map[string]any{"min": 1, "max": 2},
		"entrypoint":       map[string]any{"executable": executable, "arguments": []any{"--fixed", "value with spaces"}},
		"operations": []any{map[string]any{
			"id": "echo", "version": 1, "description": "Echo one value.", "destructive": false,
			"allowed_callers": []any{"operator", "agent"},
			"input_schema": map[string]any{
				"$schema": jsonSchema2020URI, "type": "object", "additionalProperties": false,
				"properties": map[string]any{"value": map[string]any{"type": "string"}},
			},
			"result_schema": map[string]any{"type": "object"},
		}},
		"resource_disclosures": map[string]any{
			"network": []any{"loopback"}, "notes": map[string]any{"filesystem": "plugin-owned"},
		},
	}
}

func marshalManifest(t *testing.T, value map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
