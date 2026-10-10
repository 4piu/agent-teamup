package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// S1: a managed worker owned by the session manager keeps an on-demand server
// up past its idle timeout through the manager's work holds alone, and the
// server idles out once a verified release settles them. Model-free: the
// worker is the fixture Codex App Server.
func TestS1ManagedOwnershipHoldsOnDemandServer(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping session-manager process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "session-manager-plugin")
	fixtureBin := filepath.Join(harness.root, "bin")
	codexHome := filepath.Join(harness.root, "codex-home")
	for _, directory := range []string{pluginDirectory, fixtureBin, codexHome} {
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
	scenario := `{"version":1,"methods":{"turn/start":["complete"]}}`
	if err = os.WriteFile(filepath.Join(codexHome, "scenario.json"), []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "CODEX_HOME="+codexHome, "PATH="+fixtureBin+":"+os.Getenv("PATH"))
	project := harness.project(t, "managed-work-holds")

	// The harness sets TEAMUP_TEST_IDLE_TIMEOUT=2s; no manual hold anywhere in
	// this test.
	const idleTimeout = 2 * time.Second
	harness.run(t, project, "server", "ensure")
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
	serviceID := serviceIDFromEnablement(t, harness.run(t, project, "plugin", "enable", "teamup.session-manager", "--json"))
	api := harness.api(t, project)
	waitServiceAvailability(t, api, api.operator(), serviceID, "ready")
	if status := serverStatus(t, harness, project); status["on_demand"] != true || status["manual_hold"] != false {
		t.Fatalf("test server is not on demand: %#v", status)
	}

	spawn := serviceResultDocument(t, serviceCommandDocument(t, decodeObject(t, harness.run(t, project, "service", "invoke", serviceID,
		"worker.spawn", "--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "s1-hold-spawn", "--yes", "--json"))))
	bindingID, _ := spawn["binding_id"].(string)
	revision, revisionOK := numberAsInt64(spawn["revision"])
	if bindingID == "" || !revisionOK || spawn["controller_state"] != "ready" {
		t.Fatalf("spawn result=%#v", spawn)
	}
	ownedSince := time.Now()

	// Through three idle periods the server observes the manager's open hold
	// and stays up. Status is passive, so polling it is not a use.
	var owned map[string]any
	for deadline := ownedSince.Add(idleTimeout + 15*time.Second); ; {
		owned = serverStatus(t, harness, project)
		if owned["state"] != "running" {
			t.Fatalf("server stopped while a worker was owned: %#v", owned)
		}
		if holds, _ := owned["work_holds"].(map[string]any); holds != nil && time.Since(ownedSince) > 3*idleTimeout {
			if work, _ := holds["manager_work"].(json.Number).Int64(); work > 0 {
				break
			}
			t.Fatalf("idle check found no manager work while owned: %#v", owned)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no hold observation after the idle deadline: %#v", owned)
		}
		time.Sleep(250 * time.Millisecond)
	}

	// A verified release settles the acquisition; nothing else holds the
	// server, so it idles out.
	release := serviceResultDocument(t, serviceCommandDocument(t, decodeObject(t, harness.run(t, project, "service", "invoke", serviceID,
		"controller.release", "--input", fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, revision),
		"--idempotency-key", "s1-hold-release", "--yes", "--json"))))
	if release["controller_state"] != "none" {
		t.Fatalf("release result=%#v", release)
	}
	releasedAt := time.Now()
	for deadline := releasedAt.Add(idleTimeout + 15*time.Second); ; {
		status := serverStatus(t, harness, project)
		if status["state"] != "running" {
			if time.Since(releasedAt) < idleTimeout/2 {
				t.Fatalf("server stopped %v after the release use: %#v", time.Since(releasedAt), status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server stayed up after a verified release: %#v", status)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func serverStatus(t *testing.T, harness *conformanceHarness, project string) map[string]any {
	t.Helper()
	output, err := harness.runResult(project, "server", "status", "--json")
	if err != nil && len(output) == 0 {
		t.Fatalf("server status: %v", err)
	}
	return decodeObject(t, output)
}
