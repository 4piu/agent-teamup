//go:build linux

package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This black-box test verifies busy priority steering, idle normal start and
// busy normal queueing on the same managed conversation.
func TestManagedCodexPriorityAndNormalRouting(t *testing.T) {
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
	setSendWait(t, project, 2000)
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

	memberID := waitOnlineAgentStatus(t, harness, project, "busy")
	steerAdmission := sendAdmission(t, harness, project, memberID, "priority")
	steerResult := simplifiedResult(t, steerAdmission)
	deliveryID := steerResult["delivery_id"].(string)
	delivery := waitDeliveryState(t, harness, project, deliveryID, "succeeded")
	priorityResult, _ := steerResult["priority_result"].(map[string]any)
	if priorityResult["action"] != "steer" || priorityResult["outcome"] != "applied" || countFixtureEvents(t, codexHome, "turn_steered") != 1 {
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

	// The same now-idle managed conversation accepts a new task from the room.
	// Success is turn/start acceptance, not completion of that long-running turn.
	if idleMember := waitOnlineAgentStatus(t, harness, project, "idle"); idleMember != memberID {
		t.Fatal("idle native identity changed")
	}
	_, startDeliveryID := sendDelivery(t, harness, project, memberID, "normal")
	started := waitDeliveryState(t, harness, project, startDeliveryID, "succeeded")
	if countFixtureEvents(t, codexHome, "turn_accepted") != 2 || countFixtureEvents(t, codexHome, "turn_steered") != 1 {
		t.Fatalf("managed start-turn delivery=%#v", started)
	}
	// This managed surface has no proven native queue. A busy normal message
	// stays in Teamup's pending queue without starting a duplicate turn.
	if busyMember := waitOnlineAgentStatus(t, harness, project, "busy"); busyMember != memberID {
		t.Fatal("busy native identity changed")
	}
	busyAdmission := sendAdmission(t, harness, project, memberID, "normal")
	busyResult := simplifiedResult(t, busyAdmission)
	busy := waitDeliveryState(t, harness, project, busyResult["delivery_id"].(string), "pending")
	if busyResult["disposition"] != "queued" || busyResult["queue_location"] != "teamup" || countFixtureEvents(t, codexHome, "turn_accepted") != 2 || countFixtureEvents(t, codexHome, "queue_accepted") != 0 {
		t.Fatalf("busy normal delivery=%#v", busy)
	}
}

func waitOnlineAgentStatus(t *testing.T, harness *conformanceHarness, project, wantedStatus string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := decodeObject(t, harness.run(t, project, "chat", "snapshot", "--json"))
		members, _ := snapshot["members"].([]any)
		for _, rawMember := range members {
			member, _ := rawMember.(map[string]any)
			if member["kind"] != "agent" || member["status"] != wantedStatus {
				continue
			}
			memberID, _ := member["id"].(string)
			if memberID != "" {
				return memberID
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no agent reported native status %s", wantedStatus)
	return ""
}
