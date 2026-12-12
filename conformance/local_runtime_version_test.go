//go:build linux

package conformance

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	ensureRaw := h.run(t, project, "server", "ensure", "--json")
	var ensure map[string]json.RawMessage
	if err := json.Unmarshal(ensureRaw, &ensure); err != nil {
		t.Fatalf("parse ensure: %v (%s)", err, ensureRaw)
	}
	if _, present := ensure["running_version"]; present {
		t.Fatalf("server ensure changed shape: %s", ensureRaw)
	}

	t.Run("retired project channel", func(t *testing.T) {
		stopped := h.project(t, "stopped")
		pin := filepath.Join(stopped, ".teamup", "toolchain.json")
		raw, err := os.ReadFile(pin)
		if err != nil {
			t.Fatal(err)
		}
		legacy := append([]byte(`{"channel":"dev",`), bytes.TrimSpace(raw)[1:]...)
		if err := os.WriteFile(pin, legacy, 0o600); err != nil {
			t.Fatal(err)
		}
		const remedy = `toolchain.json: "channel" is no longer kept per project; remove that line (the channel is now set for the whole computer with teamup channel)`
		for _, executable := range []string{h.manager, h.executableFor(stopped)} {
			command := exec.Command(executable, "start")
			command.Dir, command.Env = stopped, h.env
			output, err := command.CombinedOutput()
			if err == nil || !strings.Contains(string(output), remedy) {
				t.Errorf("%s start: %v, %s", filepath.Base(executable), err, output)
			}
		}
	})
}
