//go:build linux

package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This black-box test proves the managed-only native delivery route:
// room delivery -> Codex MCP connector -> private binding driver -> owning App
// Server. It steers the exact onboarding turn, then starts a new turn on the
// same idle conversation and rejects a concurrent new turn without effect.
func TestManagedCodexNativeDeliveryMethods(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Codex steer process conformance in short mode")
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
	scenario := `{"version":1,"methods":{"turn/start":["durable_working","durable_working"],"turn/steer":["complete"]}}`
	if err = os.WriteFile(filepath.Join(codexHome, "scenario.json"), []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env,
		"CODEX_HOME="+codexHome,
		"PATH="+fixtureBin+":"+os.Getenv("PATH"),
	)
	project := harness.project(t, "managed-codex-steer")
	harness.run(t, project, "server", "up", "-d")
	harness.installBundle(t, project, manifestPath)
	configPath := filepath.Join(pluginDirectory, "config.json")
	configDocument := map[string]any{
		"format_version": 1,
		"profiles": map[string]any{"default": map[string]any{
			"adapter": configAdapterID, "supported_version": configCodexVersion,
			"codex_binary": fakeCodex, "teamup_binary": harness.executableFor(project),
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
	copyPluginActiveConfig(t, project, "teamup.session-manager", configPath, "session-manager.json")
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "teamup.session-manager",
		"--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("enablement omitted service ID: %#v", enabled)
	}
	if failure, _ := enabled["start_failure"].(string); failure != "" {
		t.Fatalf("session manager did not start: %s", failure)
	}
	api := harness.api(t, project)
	waitServiceAvailability(t, api, api.operator(), serviceID, "ready")

	spawnResult := make(chan commandResult, 1)
	go func() {
		data, runErr := harness.runResult(project, "service", "invoke", serviceID, "worker.spawn",
			"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "managed-steer-spawn", "--yes", "--json")
		spawnResult <- commandResult{data: data, err: runErr}
	}()

	memberID := waitOnlineAgentMethod(t, harness, project, "codex/steer")
	_, deliveryID := sendDelivery(t, harness, project, memberID, "codex/steer", `{}`)
	delivery := waitDeliveryState(t, harness, project, deliveryID, "succeeded")
	result, _ := delivery["result"].(map[string]any)
	if delivery["terminal_code"] != "native_turn_steered" || result["native_thread_id"] == "" || result["active_turn_id"] == "" || countFixtureEvents(t, codexHome, "turn_steered") != 1 {
		t.Fatalf("managed steer delivery=%#v", delivery)
	}

	var spawned commandResult
	select {
	case spawned = <-spawnResult:
	case <-time.After(10 * time.Second):
		t.Fatal("managed spawn did not finish after its onboarding turn was steered and completed")
	}
	if spawned.err != nil {
		t.Fatalf("managed spawn: %v\n%s", spawned.err, spawned.data)
	}
	spawnEnvelope := decodeObject(t, spawned.data)
	spawn := serviceResultDocument(t, serviceCommandDocument(t, spawnEnvelope))
	if spawn["member_id"] != memberID || spawn["controller_state"] != "ready" || spawn["attachment_state"] != "online" {
		t.Fatalf("spawn result=%#v", spawnEnvelope)
	}

	// Once the exact turn is idle, another steer is a definite-no-effect
	// failure and must not create another fixture steer event.
	_, idleDeliveryID := sendDelivery(t, harness, project, memberID, "codex/steer", `{}`)
	idleDelivery := waitDeliveryState(t, harness, project, idleDeliveryID, "failed")
	if idleDelivery["terminal_code"] != "native_not_active" || countFixtureEvents(t, codexHome, "turn_steered") != 1 {
		t.Fatalf("idle steer delivery=%#v", idleDelivery)
	}

	// The same now-idle managed conversation accepts a new task from the room.
	// Success is turn/start acceptance, not completion of that long-running turn.
	_, startDeliveryID := sendDelivery(t, harness, project, memberID, "codex/start-turn", `{}`)
	started := waitDeliveryState(t, harness, project, startDeliveryID, "succeeded")
	startResult, _ := started["result"].(map[string]any)
	if started["terminal_code"] != "native_turn_started" || startResult["native_thread_id"] != result["native_thread_id"] || startResult["native_turn_id"] == "" || countFixtureEvents(t, codexHome, "turn_accepted") != 2 {
		t.Fatalf("managed start-turn delivery=%#v", started)
	}
	// The native turn is still active. A second start-turn fails before effect,
	// rather than becoming a hidden queue or a duplicate turn.
	_, busyDeliveryID := sendDelivery(t, harness, project, memberID, "codex/start-turn", `{}`)
	busy := waitDeliveryState(t, harness, project, busyDeliveryID, "failed")
	if busy["terminal_code"] != "native_busy" || countFixtureEvents(t, codexHome, "turn_accepted") != 2 {
		t.Fatalf("busy start-turn delivery=%#v", busy)
	}
}

func waitOnlineAgentMethod(t *testing.T, harness *conformanceHarness, project, methodID string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := decodeObject(t, harness.run(t, project, "chat", "snapshot", "--json"))
		live, _ := snapshot["live"].(map[string]any)
		members, _ := live["members"].([]any)
		for _, rawMember := range members {
			member, _ := rawMember.(map[string]any)
			if member["online"] != true {
				continue
			}
			status, _ := member["agent_status"].(map[string]any)
			methods, _ := status["methods"].([]any)
			for _, rawMethod := range methods {
				method, _ := rawMethod.(map[string]any)
				if method["method_id"] == methodID {
					memberID, _ := member["member_id"].(string)
					if memberID != "" {
						return memberID
					}
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no online agent advertised %s", methodID)
	return ""
}
