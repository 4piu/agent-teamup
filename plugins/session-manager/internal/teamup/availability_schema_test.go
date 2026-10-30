package teamup

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func validateAdapterAvailability(t *testing.T, available bool, reason *string) error {
	t.Helper()
	data, err := os.ReadFile("testdata/worker_report.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	schema.Ref = "#/$defs/CapabilityReport/properties/adapters/items"
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := map[string]any{
		"adapter": "codex-app-server", "available": available,
		"models": []any{}, "default_model": nil, "default_effort": nil,
		"remove_options": []any{"keep"}, "candidates": []any{},
		"capabilities": map[string]any{"compact": true, "stop_task": true, "change_model": true},
	}
	if reason != nil {
		report["unavailable_reason"] = *reason
	}
	return resolved.Validate(report)
}

func TestUnavailableAdapterSchemaRequiresReason(t *testing.T) {
	reason := "Couldn't read Codex's models."
	if err := validateAdapterAvailability(t, false, &reason); err != nil {
		t.Fatal("valid unavailable adapter rejected", err)
	}
	if err := validateAdapterAvailability(t, false, nil); err == nil {
		t.Fatal("unavailable adapter without a reason accepted")
	}
}

func TestAvailableAdapterSchemaForbidsReason(t *testing.T) {
	if err := validateAdapterAvailability(t, true, nil); err != nil {
		t.Fatal("valid available adapter rejected", err)
	}
	reason := "Couldn't read Codex's models."
	if err := validateAdapterAvailability(t, true, &reason); err == nil {
		t.Fatal("available adapter with a reason accepted")
	}
}
