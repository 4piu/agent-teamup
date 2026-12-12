//go:build linux

package conformance

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestLocalRuntimeReportsTheRunningBuildVersion(t *testing.T) {
	h := newConformanceHarness(t)
	project := h.project(t, "running-version")
	api := h.api(t, project)
	code, health := api.request(http.MethodGet, "/health", nil, "")
	if code != http.StatusOK {
		t.Fatalf("health status %d: %+v", code, health)
	}
	var build struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(h.run(t, project, "version", "--json"), &build); err != nil || build.Version == "" {
		t.Fatalf("read core build: %+v, %v", build, err)
	}

	statusRaw := h.run(t, project, "status", "--json")
	status, err := jsonschema.UnmarshalJSON(bytes.NewReader(statusRaw))
	if err != nil {
		t.Fatalf("parse status: %v (%s)", err, statusRaw)
	}
	path := filepath.Join("..", "protocol", "local-runtime.schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(path, document); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]any{"Health": health, "Status": status} {
		schema, err := compiler.Compile(path + "#/$defs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Errorf("%s shape: %v", name, err)
		}
	}
	if health["version"] != build.Version || status.(map[string]any)["running_version"] != build.Version {
		t.Fatalf("build %q, health %q, status %s", build.Version, health["version"], statusRaw)
	}
}
