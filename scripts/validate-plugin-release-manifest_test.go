package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRunValidatesCompleteReleaseManifestAndExpectedIdentity(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "fixture-client")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := map[string]any{
		"manifest_version":      2,
		"plugin_id":             "fixture.client",
		"component_kind":        "client",
		"display_name":          "Fixture Client",
		"plugin_version":        "1.2.3",
		"protocol":              map[string]any{"min": 2, "max": 2},
		"entrypoint":            map[string]any{"executable": "fixture-client", "arguments": []any{}},
		"startup_modes":         []any{"manual"},
		"requested_permissions": []any{},
		"managed_adapters":      []any{},
		"operations":            []any{},
	}
	manifestPath := filepath.Join(directory, "manifest.json")
	writeReleaseManifestFixture(t, manifestPath, base)
	args := []string{manifestPath, "fixture.client", "client", "1.2.3", "fixture-client"}
	if err := run(args); err != nil {
		t.Fatalf("valid release manifest: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(map[string]any, []string)
	}{
		{name: "expected plugin ID", mutate: func(_ map[string]any, args []string) { args[1] = "other.client" }},
		{name: "expected component kind", mutate: func(_ map[string]any, args []string) { args[2] = "service" }},
		{name: "expected version", mutate: func(_ map[string]any, args []string) { args[3] = "1.2.4" }},
		{name: "exact protocol", mutate: func(document map[string]any, _ []string) {
			document["protocol"] = map[string]any{"min": 1, "max": 2}
		}},
		{name: "old manifest", mutate: func(document map[string]any, _ []string) { document["manifest_version"] = 1 }},
		{name: "old protocol", mutate: func(document map[string]any, _ []string) { document["protocol"] = map[string]any{"min": 1, "max": 1} }},
		{name: "expected executable", mutate: func(_ map[string]any, args []string) { args[4] = "different-client" }},
		{name: "strict unknown field", mutate: func(document map[string]any, _ []string) { document["unknown"] = true }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := cloneReleaseManifestFixture(t, base)
			candidateArgs := append([]string(nil), args...)
			test.mutate(document, candidateArgs)
			candidatePath := filepath.Join(directory, test.name+".json")
			writeReleaseManifestFixture(t, candidatePath, document)
			candidateArgs[0] = candidatePath
			if err := run(candidateArgs); err == nil {
				t.Fatal("invalid release manifest unexpectedly passed")
			}
		})
	}
}

func writeReleaseManifestFixture(t *testing.T, path string, document map[string]any) {
	t.Helper()
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cloneReleaseManifestFixture(t *testing.T, document map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	var clone map[string]any
	if err := json.Unmarshal(data, &clone); err != nil {
		t.Fatal(err)
	}
	return clone
}
