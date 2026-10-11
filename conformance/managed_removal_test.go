//go:build linux

package conformance

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This black-box test dismisses a managed worker's member and follows the
// removal across both stores: the manager consumes the control, the core
// retires the binding, the manager stops the controller process and reports
// a final result, and the dismissal shows cleanup proved.
func TestManagedWorkerDismissalProvesRemoval(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed removal process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "session-manager-plugin")
	fixtureBin := filepath.Join(harness.root, "bin")
	for _, directory := range []string{pluginDirectory, fixtureBin} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	managerBinary := filepath.Join(pluginDirectory, "teamup-session-manager")
	fakeCodex := filepath.Join(fixtureBin, "codex")
	buildBinary(t, filepath.Join("..", "plugins", "session-manager"), managerBinary, "./cmd/teamup-session-manager")
	buildBinary(t, "fixture-codex-app-server", fakeCodex, ".")
	manifest, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err = os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(harness.root, "codex-home")
	if err = os.Mkdir(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "CODEX_HOME="+codexHome, "PATH="+fixtureBin+":"+os.Getenv("PATH"))
	project := harness.project(t, "managed-removal")
	harness.run(t, project, "server", "up", "-d")
	harness.installBundle(t, project, manifestPath)
	configPath := filepath.Join(pluginDirectory, "config.json")
	encodedConfig, err := json.Marshal(map[string]any{
		"format_version": 1,
		"profiles": map[string]any{"default": map[string]any{
			"adapter": configAdapterID, "supported_version": configCodexVersion,
			"codex_binary": fakeCodex, "teamup_binary": harness.executableFor(project),
			"model": "fixture-model", "reasoning_effort": "low",
			"sandbox": "danger-full-access", "approval_policy": "never",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, encodedConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	copyPluginActiveConfig(t, project, "teamup.session-manager", configPath, "session-manager.json")
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "teamup.session-manager", "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("enablement omitted service ID: %#v", enabled)
	}
	if failure, _ := enabled["start_failure"].(string); failure != "" {
		t.Fatalf("session manager did not start: %s", failure)
	}
	api := harness.api(t, project)
	operator := api.operator()
	waitServiceAvailability(t, api, operator, serviceID, "ready")

	spawned := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.spawn",
		"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "managed-removal-spawn", "--yes", "--json"))
	spawn := serviceResultDocument(t, serviceCommandDocument(t, spawned))
	memberID, _ := spawn["member_id"].(string)
	bindingID, _ := spawn["binding_id"].(string)
	if memberID == "" || bindingID == "" || spawn["controller_state"] != "ready" {
		t.Fatalf("spawn result=%#v", spawned)
	}
	if len(fixtureProcesses(t, fakeCodex)) == 0 {
		t.Fatal("no managed controller process is running before removal")
	}

	api.dismiss(memberID, operator)

	// The manager's reconciler picks the control up on its own interval.
	deadline := time.Now().Add(30 * time.Second)
	var dismissal map[string]any
	for time.Now().Before(deadline) {
		var status int
		status, dismissal = api.request(http.MethodGet, "/v1/members/"+memberID+"/dismissal", nil, operator)
		cleanup, _ := dismissal["cleanup"].(map[string]any)
		if status == http.StatusOK && cleanup["state"] == "proved" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cleanup, _ := dismissal["cleanup"].(map[string]any)
	if cleanup["state"] != "proved" {
		t.Fatalf("dismissal cleanup did not become proved: %#v", dismissal)
	}
	if processes := fixtureProcesses(t, fakeCodex); len(processes) != 0 {
		t.Fatalf("managed controller processes survived removal: %v", processes)
	}
	inspected := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.inspect",
		"--input", `{"binding_id":"`+bindingID+`"}`, "--idempotency-key", "managed-removal-inspect", "--json"))
	inspect := serviceResultDocument(t, serviceCommandDocument(t, inspected))
	removal, _ := inspect["removal"].(map[string]any)
	controls, _ := removal["controls"].([]any)
	if inspect["binding_state"] != "removed" || len(controls) != 1 {
		t.Fatalf("inspect after removal=%#v", inspect)
	}
	control, _ := controls[0].(map[string]any)
	result, _ := control["result"].(map[string]any)
	native, _ := result["native_session"].(map[string]any)
	if control["source"] != "dismissal" || control["state"] != "released" || control["pending_reason"] != nil ||
		result["controller_process"] != "proved" || native["state"] != "retained" {
		t.Fatalf("removal control=%#v", control)
	}
	// A reported removal releases its hold, so the manager holds nothing.
	status, holds := api.request(http.MethodGet, "/v1/services/"+serviceID+"/work-holds", nil, operator)
	if status == http.StatusOK {
		if open, _ := holds["holds"].([]any); len(open) != 0 {
			t.Fatalf("work holds after removal=%#v", holds)
		}
	}
}

// fixtureProcesses lists live processes whose executable is the fixture.
func fixtureProcesses(t *testing.T, executable string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if strings.Trim(entry.Name(), "0123456789") != "" {
			continue
		}
		target, err := os.Readlink(filepath.Join("/proc", entry.Name(), "exe"))
		if err != nil || strings.TrimSuffix(target, " (deleted)") != executable {
			continue
		}
		if stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat")); err == nil {
			if fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
				continue
			}
		}
		found = append(found, entry.Name())
	}
	return found
}
