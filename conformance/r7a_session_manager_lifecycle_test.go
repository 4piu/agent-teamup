//go:build linux

package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestR7ASessionManagerSpawnReleaseAndExactAcquire(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping session-manager process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "session-manager-plugin")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	managerBinary := filepath.Join(pluginDirectory, "teamup-session-manager")
	fixtureBin := filepath.Join(harness.root, "bin")
	if err := os.Mkdir(fixtureBin, 0o700); err != nil {
		t.Fatal(err)
	}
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
	managerState := filepath.Join(harness.root, "manager-state")
	for _, directory := range []string{codexHome, managerState} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	harness.env = replaceEnvironment(harness.env,
		"CODEX_HOME="+codexHome,
		"PATH="+fixtureBin+":"+os.Getenv("PATH"),
	)
	harness.run(t, harness.root, "plugin", "register", manifestPath, "--json")
	project := harness.project(t, "managed-codex")
	harness.run(t, project, "connector", "codex", "install")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configDocument := map[string]any{
		"format_version": 1,
		"state_path":     filepath.Join(managerState, "state.sqlite3"),
		"profiles": map[string]any{"default": map[string]any{
			"adapter": configAdapterID, "supported_version": configCodexVersion,
			"workspace": project, "codex_binary": fakeCodex, "teamup_binary": harness.teamup,
			"model": "fixture-model", "reasoning_effort": "low",
			"sandbox": "danger-full-access", "approval_policy": "never",
		}},
	}
	encodedConfig, err := json.Marshal(configDocument)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, encodedConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "teamup.session-manager",
		"--startup", "with-project", "--config", configPath, "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("enablement omitted service ID: %#v", enabled)
	}
	// Enabling starts an on-demand server for the configuration change, but a
	// with-project service receives its startup attempt when the project server
	// itself starts. Hold that server for the duration of this lifecycle test.
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()
	waitServiceAvailability(t, api, operator, serviceID, "ready")

	spawnOutput, spawnErr := harness.runResult(project, "service", "invoke", "teamup.session-manager", "worker.spawn",
		"--input", `{"profile_id":"default"}`, "--idempotency-key", "r7a-spawn", "--yes", "--json")
	if spawnErr != nil {
		ledger, _ := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
		t.Fatalf("managed spawn: %v\n%s\nfixture ledger:\n%s", spawnErr, spawnOutput, ledger)
	}
	spawnEnvelope := decodeObject(t, spawnOutput)
	spawnCommand := serviceCommandDocument(t, spawnEnvelope)
	spawnResult := serviceResultDocument(t, spawnCommand)
	bindingID, _ := spawnResult["binding_id"].(string)
	memberID, _ := spawnResult["member_id"].(string)
	revision, revisionOK := numberAsInt64(spawnResult["revision"])
	if spawnCommand["state"] != "succeeded" || bindingID == "" || memberID == "" || !revisionOK || spawnResult["controller_state"] != "ready" || spawnResult["attachment_state"] != "online" {
		t.Fatalf("spawn result=%#v", spawnEnvelope)
	}
	if strings.Contains(string(mustJSON(t, spawnResult)), "00000000-0000-") {
		t.Fatalf("spawn result leaked native locator: %#v", spawnResult)
	}

	releaseInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, revision)
	releaseEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", releaseInput, "--idempotency-key", "r7a-release", "--yes", "--json"))
	releaseResult := serviceResultDocument(t, serviceCommandDocument(t, releaseEnvelope))
	releasedRevision, ok := numberAsInt64(releaseResult["revision"])
	if !ok || releaseResult["controller_state"] != "none" || releaseResult["attachment_state"] != "unknown" {
		t.Fatalf("release result=%#v", releaseEnvelope)
	}

	acquireInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, releasedRevision)
	acquireEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.acquire",
		"--input", acquireInput, "--idempotency-key", "r7a-acquire", "--yes", "--json"))
	acquireResult := serviceResultDocument(t, serviceCommandDocument(t, acquireEnvelope))
	if acquireResult["binding_id"] != bindingID || acquireResult["member_id"] != memberID || acquireResult["controller_state"] != "ready" || acquireResult["attachment_state"] != "online" {
		t.Fatalf("acquire replaced exact identity: %#v", acquireEnvelope)
	}

	members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
	memberList, _ := members["members"].([]any)
	matches := 0
	for _, value := range memberList {
		member, _ := value.(map[string]any)
		if member["id"] == memberID {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("managed member identity count=%d members=%#v", matches, members)
	}
}

const (
	configAdapterID    = "codex-app-server"
	configCodexVersion = "0.153.4"
)

func replaceEnvironment(source []string, replacements ...string) []string {
	replaced := make(map[string]string, len(replacements))
	for _, value := range replacements {
		name, _, _ := strings.Cut(value, "=")
		replaced[name] = value
	}
	result := make([]string, 0, len(source)+len(replacements))
	for _, value := range source {
		name, _, _ := strings.Cut(value, "=")
		if _, present := replaced[name]; !present {
			result = append(result, value)
		}
	}
	for _, value := range replacements {
		result = append(result, value)
	}
	return result
}

func numberAsInt64(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Int64()
		return parsed, err == nil && parsed >= 1
	case float64:
		return int64(number), number >= 1 && number == float64(int64(number))
	default:
		return 0, false
	}
}

func serviceResultDocument(t *testing.T, command map[string]any) map[string]any {
	t.Helper()
	result, ok := command["result"].(map[string]any)
	if !ok {
		t.Fatalf("service command omitted result: %#v", command)
	}
	return result
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
