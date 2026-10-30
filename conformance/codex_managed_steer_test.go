//go:build linux

package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This black-box test verifies busy priority steering, idle normal start and
// a busy normal wake waiting for idle on the same managed conversation.
// Ratchet integration (P4f F-5, owner 2026-10-30): managed Codex gets no mail
// on redesign after P4f until P6-2a moves it onto the managed link and the
// landing port. Mechanism: wake route removed by P4f before its replacement.
// Nothing restores it here; P6-2a rebuilds these cases.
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
	scenario := `{"version":1,"methods":{"turn/start":["durable_working","durable_working"],"turn/steer":["complete","complete"]}}`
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

	memberID := waitOnlineAgentStatus(t, harness, project, "busy")
	steerAdmission := sendAdmission(t, harness, project, memberID, "urgent")
	steered := admittedMessage(t, steerAdmission, memberID)
	waitFixtureEventCount(t, codexHome, "turn_steered", 1)
	waitFixtureEventCount(t, codexHome, "mailbox_read", 1)
	assertManagedWakeContentFree(t, codexHome, "turn_steered", "fixture delivery")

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
	// AT-185 permits complete content on this idle native start; the fixture
	// agent still reads and never acks, so explicit read/ack semantics persist.
	if idleMember := waitOnlineAgentStatus(t, harness, project, "idle"); idleMember != memberID {
		t.Fatal("idle native identity changed")
	}
	started := admittedMessage(t, sendAdmission(t, harness, project, memberID, "normal"), memberID)
	waitFixtureEventCount(t, codexHome, "turn_accepted", 2)
	waitFixtureEventCount(t, codexHome, "mailbox_read", 2)
	waitFixtureEventCount(t, codexHome, "turn_durable", 2)
	if countFixtureEvents(t, codexHome, "turn_accepted") != 2 || countFixtureEvents(t, codexHome, "turn_steered") != 1 {
		t.Fatalf("managed start wake=%#v", started)
	}
	assertLatestManagedWakeComplete(t, codexHome, "turn_durable", steered["id"].(string), started["id"].(string), "fixture delivery")
	// This managed surface has no proven native queue. A busy normal message
	// stays unread without starting another turn while the worker is busy.
	if busyMember := waitOnlineAgentStatus(t, harness, project, "busy"); busyMember != memberID {
		t.Fatal("busy native identity changed")
	}
	busyAdmission := sendAdmission(t, harness, project, memberID, "normal")
	busy := admittedMessage(t, busyAdmission, memberID)
	for _, message := range []map[string]any{steered, started, busy} {
		shown := decodeObject(t, harness.run(t, project, "chat", "show", message["id"].(string), "--json"))
		if state := readState(t, shown, memberID)["state"]; state != "unread" {
			t.Fatalf("wake or read acknowledged the entry: %#v", shown)
		}
	}
	if countFixtureEvents(t, codexHome, "turn_accepted") != 2 || countFixtureEvents(t, codexHome, "queue_accepted") != 0 {
		t.Fatalf("busy normal wake started another turn: %#v", busy)
	}
	// The fixture agent's earlier inbox reads reset the wake bucket. A new
	// priority hint finishes the busy turn; the retained normal hint then starts
	// on idle with complete content and without acknowledging any entry.
	priority := admittedMessage(t, sendAdmission(t, harness, project, memberID, "urgent"), memberID)
	waitFixtureEventCount(t, codexHome, "turn_steered", 2)
	waitFixtureEventCount(t, codexHome, "turn_accepted", 3)
	waitFixtureEventCount(t, codexHome, "mailbox_read", 4)
	waitFixtureEventCount(t, codexHome, "turn_durable", 3)
	if countFixtureEvents(t, codexHome, "turn_accepted") != 3 || countFixtureEvents(t, codexHome, "queue_accepted") != 0 {
		t.Fatal("retained normal wake did not start exactly once after idle")
	}
	assertManagedWakeContentFree(t, codexHome, "turn_steered", "fixture delivery")
	assertLatestManagedWakeComplete(t, codexHome, "turn_durable", busy["id"].(string), priority["id"].(string), "fixture delivery")
}

func assertLatestManagedWakeComplete(t *testing.T, codexHome, kind string, required ...string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	latest := ""
	for _, line := range strings.Split(string(data), "\n") {
		var event struct {
			Kind  string `json:"kind"`
			Input []struct {
				Text string `json:"text"`
			} `json:"input"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Kind != kind {
			continue
		}
		for _, input := range event.Input {
			if strings.HasPrefix(input.Text, "Teamup: ") {
				latest = input.Text
			}
		}
	}
	if latest == "" || !strings.Contains(latest, "[complete: true]") {
		t.Fatalf("eligible idle wake lacks a complete inbox result: %s", latest)
	}
	for _, part := range required {
		if !strings.Contains(latest, part) {
			t.Fatalf("eligible idle wake lacks %q: %s", part, latest)
		}
	}
}

func assertManagedWakeContentFree(t *testing.T, codexHome, kind, forbidden string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		var event struct {
			Kind  string `json:"kind"`
			Input []struct {
				Text string `json:"text"`
			} `json:"input"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Kind != kind {
			continue
		}
		for _, input := range event.Input {
			if strings.Contains(input.Text, forbidden) {
				t.Fatalf("native wake contains message content: %s", line)
			}
			if strings.HasPrefix(input.Text, "Teamup: ") && strings.Contains(input.Text, "Read inbox.") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no content-free %s wake in native ledger", kind)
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
			activity, _ := member["activity"].(map[string]any)
			if member["kind"] != "agent" || member["presence"] != "online" || activity == nil ||
				activity["historical"] != false || activity["status"] != wantedStatus {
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
