//go:build linux

package conformance

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestR6ExternalPluginRegistrationCheckpoint(t *testing.T) {
	root := t.TempDir()
	teamup := filepath.Join(root, "teamup")
	pluginDirectory := filepath.Join(root, "fixture-plugin")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "..", teamup, "./cmd/teamup")
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "started")
	environment := append(os.Environ(),
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"TEAMUP_FIXTURE_STARTED_FILE="+marker,
	)

	register := exec.Command(teamup, "plugin", "register", manifestPath, "--json")
	register.Env = environment
	output, err := register.CombinedOutput()
	if err != nil {
		t.Fatalf("register external fixture: %v\n%s", err, output)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registration executed external fixture: %v", err)
	}
	var envelope struct {
		Operation string `json:"operation"`
		Outcome   string `json:"outcome"`
		Plugin    struct {
			PluginID     string `json:"plugin_id"`
			ManifestPath string `json:"manifest_path"`
		} `json:"plugin"`
	}
	if err := json.Unmarshal(output, &envelope); err != nil {
		t.Fatalf("register JSON: %v\n%s", err, output)
	}
	if envelope.Operation != "plugin.register" || envelope.Outcome != "succeeded" ||
		envelope.Plugin.PluginID != "fixture.service" || envelope.Plugin.ManifestPath != manifestPath {
		t.Fatalf("register envelope = %#v", envelope)
	}

	unregister := exec.Command(teamup, "plugin", "unregister", "fixture.service", "--json")
	unregister.Env = environment
	if output, err := unregister.CombinedOutput(); err != nil {
		t.Fatalf("unregister external fixture: %v\n%s", err, output)
	}
	for _, path := range []string{manifestPath, filepath.Join(pluginDirectory, "teamup-fixture-plugin")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unregister removed external file %s: %v", path, err)
		}
	}
}

func TestR6ProjectPluginEnablementCheckpoint(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "fixture-plugin")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(harness.root, "started")
	harness.env = append(harness.env, "TEAMUP_FIXTURE_STARTED_FILE="+marker)

	harness.run(t, harness.root, "plugin", "register", manifestPath, "--json")
	project := harness.project(t, "project")
	enabled := decodeObject(t, harness.run(t, project,
		"plugin", "enable", "fixture.service", "--startup", "with-project", "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	if enabled["outcome"] != "succeeded" || plugin["state"] != "inactive" || plugin["enabled"] != true || plugin["service_id"] == "" {
		t.Fatalf("enable result = %#v", enabled)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("enablement executed external fixture: %v", err)
	}

	// Enabling uses the already-running project server. Restart it so the
	// with-project policy receives its one startup attempt.
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()
	status, snapshot := api.request("GET", "/v1/snapshot", nil, operator)
	if status != 200 {
		t.Fatalf("snapshot status=%d document=%#v", status, snapshot)
	}
	services, _ := snapshot["enabled_services"].([]any)
	if len(services) != 1 {
		t.Fatalf("enabled services = %#v", snapshot["enabled_services"])
	}
	service, _ := services[0].(map[string]any)
	if service["plugin_id"] != "fixture.service" || service["service_id"] != plugin["service_id"] || service["startup_mode"] != "with_project" {
		t.Fatalf("enabled service projection = %#v", service)
	}
	serviceID, _ := plugin["service_id"].(string)
	deadline := time.Now().Add(5 * time.Second)
	var liveService map[string]any
	for time.Now().Before(deadline) {
		status, response := api.request(http.MethodGet, "/v1/services/"+serviceID, nil, operator)
		liveService, _ = response["service"].(map[string]any)
		if status == http.StatusOK && liveService["availability"] == "ready" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	operations, _ := liveService["operations"].([]any)
	if liveService["availability"] != "ready" || len(operations) != 1 {
		t.Fatalf("automatically started external fixture did not publish a ready catalog: %#v", liveService)
	}
	runtimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	if runtimeStatus["presence_demand"] != false {
		t.Fatalf("service process created room presence demand: %#v", runtimeStatus)
	}
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	status, response := api.request(http.MethodGet, "/v1/services/"+serviceID, nil, operator)
	stoppedService, _ := response["service"].(map[string]any)
	if status != http.StatusOK || stoppedService["availability"] != "offline" {
		t.Fatalf("stopped service projection = %#v (status %d)", stoppedService, status)
	}

	if output, err := harness.runResult(project, "plugin", "unregister", "fixture.service", "--json"); err == nil {
		t.Fatalf("unregister accepted enabled plugin: %s", output)
	}
	disabled := decodeObject(t, harness.run(t, project, "plugin", "disable", "fixture.service", "--json"))
	disabledPlugin, _ := disabled["plugin"].(map[string]any)
	if disabledPlugin["enabled"] != false || disabledPlugin["service_id"] != plugin["service_id"] {
		t.Fatalf("disable result = %#v", disabled)
	}
	harness.run(t, project, "plugin", "unregister", "fixture.service", "--json")
	for _, path := range []string{manifestPath, filepath.Join(pluginDirectory, "teamup-fixture-plugin")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unregister removed external file %s: %v", path, err)
		}
	}
}
