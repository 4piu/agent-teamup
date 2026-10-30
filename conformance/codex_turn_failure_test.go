//go:build linux

package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AT-95 S1 acceptance (C-15): end to end with a fake provider. The fixture Codex app server fails turns exactly as the
// real one does (the turn ends failed with its kind, and the thread stays at systemError until a turn starts), and the
// real session manager, connector and core run around it. AS-1 and AS-2 are without notices; AS-4 pauses and resumes.
//
// Run: go test -count=1 -run TestTurnFailure -v ./conformance   (AT95_ARTIFACTS=<dir> keeps each native ledger)

type failureRig struct {
	harness   *conformanceHarness
	project   string
	codexHome string
	serviceID string
	memberID  string
	bindingID string
	revision  int64
	started   time.Time
}

func startFailureRig(t *testing.T, name, scenario string) *failureRig {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping the managed Codex failure acceptance in short mode")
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
	if err = os.WriteFile(filepath.Join(codexHome, "scenario.json"), []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "CODEX_HOME="+codexHome, "PATH="+fixtureBin+":"+os.Getenv("PATH"))
	project := harness.project(t, name)
	// P4f removes wake_retry_min_ms and wake_retry_max_ms (refused keys, p4f.yaml
	// removed_settings), so the scenario no longer sets them.
	harness.run(t, project, "server", "up", "-d")
	harness.installBundle(t, project, manifestPath)
	configPath := filepath.Join(pluginDirectory, "config.json")
	encoded, err := json.Marshal(map[string]any{"format_version": 1, "profiles": map[string]any{"default": map[string]any{
		"adapter": configAdapterID, "supported_version": configCodexVersion, "codex_binary": fakeCodex,
		"teamup_binary": harness.executableFor(project), "model": "fixture-model", "reasoning_effort": "low",
		"sandbox": "danger-full-access", "approval_policy": "never"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	copyPluginActiveConfig(t, project, "teamup.session-manager", configPath, "session-manager.json")
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "teamup.session-manager", "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("enablement omitted service ID: %#v", enabled)
	}
	api := harness.api(t, project)
	waitServiceAvailability(t, api, api.operator(), serviceID, "ready")
	spawned := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.spawn",
		"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", name+"-spawn", "--yes", "--json"))
	result := serviceResultDocument(t, serviceCommandDocument(t, spawned))
	rig := &failureRig{harness: harness, project: project, codexHome: codexHome, serviceID: serviceID, started: time.Now()}
	rig.memberID, _ = result["member_id"].(string)
	rig.bindingID, _ = result["binding_id"].(string)
	rig.revision, _ = numberAsInt64(result["revision"])
	if rig.memberID == "" || rig.bindingID == "" {
		t.Fatalf("spawn result=%#v", spawned)
	}
	t.Cleanup(func() {
		if dir := os.Getenv("AT95_ARTIFACTS"); dir != "" {
			target := filepath.Join(dir, name)
			if os.MkdirAll(target, 0o755) == nil {
				if data, readErr := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson")); readErr == nil {
					_ = os.WriteFile(filepath.Join(target, "ledger.ndjson"), data, 0o644)
				}
			}
		}
	})
	if got := waitOnlineAgentStatus(t, harness, project, "idle"); got != rig.memberID {
		t.Fatalf("idle member %s, spawned %s", got, rig.memberID)
	}
	return rig
}

func (rig *failureRig) send(t *testing.T, text string) map[string]any {
	t.Helper()
	raw := rig.harness.run(t, rig.project, "chat", "send", "--channel", firstChannelID(t, rig.harness, rig.project), "--to", rig.memberID,
		"--text", text, "--priority", "normal", "--json")
	return admittedMessage(t, decodeObject(t, raw), rig.memberID)
}

// activity returns the member's published activity document.
func (rig *failureRig) activity(t *testing.T) map[string]any {
	t.Helper()
	snapshot := decodeObject(t, rig.harness.run(t, rig.project, "chat", "snapshot", "--json"))
	members, _ := snapshot["members"].([]any)
	for _, raw := range members {
		member, _ := raw.(map[string]any)
		if member["id"] == rig.memberID {
			activity, _ := member["activity"].(map[string]any)
			return activity
		}
	}
	t.Fatalf("member %s is not in the snapshot", rig.memberID)
	return nil
}

func (rig *failureRig) waitActivity(t *testing.T, status string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if activity := rig.activity(t); activity != nil && activity["status"] == status && activity["historical"] == false {
			return activity
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("activity did not reach %s within %v; last %#v", status, timeout, rig.activity(t))
	return nil
}

func (rig *failureRig) waitEvents(t *testing.T, kind string, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if countFixtureEvents(t, rig.codexHome, kind) >= want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("fixture event %s did not reach %d within %v (have %d)", kind, want, timeout, countFixtureEvents(t, rig.codexHome, kind))
}

func (rig *failureRig) wakeTexts(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rig.codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, line := range strings.Split(string(data), "\n") {
		var event struct {
			Kind          string `json:"kind"`
			CorrelationID string `json:"correlation_id"`
			Input         []struct {
				Text string `json:"text"`
			} `json:"input"`
		}
		// A mailbox wake is a turn whose correlation is a private input ID (inp_…) and whose prompt starts "Teamup:";
		// the onboarding turn (teamup-onboarding:…) is not one.
		if json.Unmarshal([]byte(line), &event) != nil || event.Kind != "turn_durable" || !strings.HasPrefix(event.CorrelationID, "inp_") {
			continue
		}
		for _, input := range event.Input {
			if strings.HasPrefix(input.Text, "Teamup:") {
				texts = append(texts, input.Text)
			}
		}
	}
	return texts
}

func (rig *failureRig) waitWakes(t *testing.T, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if len(rig.wakeTexts(t)) >= want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("mailbox wakes did not reach %d within %v (have %q)", want, timeout, rig.wakeTexts(t))
}

func reasonOf(t *testing.T, activity map[string]any) map[string]any {
	t.Helper()
	reason, _ := activity["reason"].(map[string]any)
	if reason == nil {
		t.Fatalf("activity has no reason: %#v", activity)
	}
	return reason
}

// AS-1: a worker's turn fails with "model at capacity"; messages arrive; the provider recovers. (Without notices.)
// Ratchet integration (P4f F-5, owner 2026-10-30): managed Codex gets no mail
// on redesign after P4f until P6-2a moves it onto the managed link and the
// landing port. Mechanism: wake route removed by P4f before its replacement.
// Nothing restores it here; P6-2a rebuilds these cases.
func TestTurnFailureAS1TemporaryFailureRetriesAndRecovers(t *testing.T) {
	rig := startFailureRig(t, "as1", `{"version":1,"methods":{"turn/start":["complete","fail_server_overloaded","fail_server_overloaded","complete"]}}`)
	first := rig.send(t, "first message")
	sentAt := time.Now()
	rig.waitEvents(t, "turn_accepted", 2, 10*time.Second)
	unavailable := rig.waitActivity(t, "unavailable", 20*time.Second)
	shownAfter := time.Since(sentAt)
	reason := reasonOf(t, unavailable)
	if reason["code"] != "turn_failed.temporary" || reason["summary"] != "The model is at capacity." || reason["retry_at"] == nil {
		t.Fatalf("temporary failure shown as %#v", unavailable)
	}
	t.Logf("AS-1: Unavailable shown %.1fs after the message, reason=%v retry_at=%v", shownAfter.Seconds(), reason["summary"], reason["retry_at"])
	second := rig.send(t, "second message, while unavailable")

	// A retry happens without anyone acting; the schedule is 1 s, then 2 s after each failure.
	failedAt := time.Now()
	rig.waitEvents(t, "turn_accepted", 3, 30*time.Second)
	t.Logf("AS-1: first retry started %.1fs after the failure was shown", time.Since(failedAt).Seconds())
	rig.waitEvents(t, "turn_accepted", 4, 60*time.Second)
	t.Logf("AS-1: recovering retry started %.1fs after the failure was shown", time.Since(failedAt).Seconds())
	rig.waitActivity(t, "idle", 20*time.Second)
	texts := rig.wakeTexts(t)
	last := texts[len(texts)-1]
	if !strings.Contains(last, "Teamup: 2 unread") {
		t.Fatalf("the recovering wake did not cover both messages: %q (all: %q)", last, texts)
	}
	rig.waitEvents(t, "mailbox_read", 2, 10*time.Second)
	for _, message := range []map[string]any{first, second} {
		shown := decodeObject(t, rig.harness.run(t, rig.project, "chat", "show", message["id"].(string), "--json"))
		t.Logf("AS-1: message %v read state for the worker: %v", message["id"], readState(t, shown, rig.memberID)["state"])
	}
	if got := countFixtureEvents(t, rig.codexHome, "turn_accepted"); got != 4 {
		t.Fatalf("turns accepted = %d, want 4 (onboarding, wake, two retries)", got)
	}
}

// AS-2: a worker's turn fails with an authentication error: Unavailable with the reason and no automatic retry.
// Ratchet integration (P4f F-5, owner 2026-10-30): managed Codex gets no mail
// on redesign after P4f until P6-2a moves it onto the managed link and the
// landing port. Mechanism: wake route removed by P4f before its replacement.
// Nothing restores it here; P6-2a rebuilds these cases.
func TestTurnFailureAS2PermanentFailureHasNoAutomaticRetry(t *testing.T) {
	rig := startFailureRig(t, "as2", `{"version":1,"methods":{"turn/start":["complete","fail_unauthorized","complete"]}}`)
	message := rig.send(t, "needs a sign-in")
	rig.waitEvents(t, "turn_accepted", 2, 10*time.Second)
	unavailable := rig.waitActivity(t, "unavailable", 20*time.Second)
	reason := reasonOf(t, unavailable)
	if reason["code"] != "turn_failed.permanent" || reason["summary"] != "The provider needs sign-in. Someone needs to act." || reason["retry_at"] != nil {
		t.Fatalf("permanent failure shown as %#v", unavailable)
	}
	// The first temporary retry would come within about 6 s (status read every 5 s, then 1 s); wait three times that.
	time.Sleep(18 * time.Second)
	if got := countFixtureEvents(t, rig.codexHome, "turn_accepted"); got != 2 {
		t.Fatalf("a permanent failure was retried: %d turns accepted", got)
	}
	if state := readState(t, decodeObject(t, rig.harness.run(t, rig.project, "chat", "show", message["id"].(string), "--json")), rig.memberID)["state"]; state != "unread" {
		t.Fatalf("the message is %v, want unread", state)
	}
	if activity := rig.activity(t); activity["status"] != "unavailable" {
		t.Fatalf("after 18 s the activity is %#v", activity)
	}
	t.Logf("AS-2: Unavailable with %q, no retry in 18 s, message unread", reason["summary"])
}

// AS-4: during an episode the owner pauses the worker; retries stop; resuming starts a wake.
// Ratchet integration (P4f F-5, owner 2026-10-30): managed Codex gets no mail
// on redesign after P4f until P6-2a moves it onto the managed link and the
// landing port. Mechanism: wake route removed by P4f before its replacement.
// Nothing restores it here; P6-2a rebuilds these cases.
func TestTurnFailureAS4PauseStopsRetriesAndResumeStartsAWake(t *testing.T) {
	rig := startFailureRig(t, "as4", `{"version":1,"methods":{"turn/start":["complete","fail_server_overloaded","complete","complete"]}}`)
	idle := inspectManagedBinding(t, rig.harness, rig.project, rig.serviceID, rig.bindingID, "as4-inspect-idle")
	t.Logf("AS-4: binding while idle: controller_state=%v turn_state=%v", idle["controller_state"], idle["turn_state"])
	rig.send(t, "message before the pause")
	rig.waitEvents(t, "turn_accepted", 2, 10*time.Second)
	rig.waitActivity(t, "unavailable", 20*time.Second)

	// Pause at once, before the first retry can fire. The revision is read fresh: status updates move it.
	current := inspectManagedBinding(t, rig.harness, rig.project, rig.serviceID, rig.bindingID, "as4-inspect-before")
	revision, _ := numberAsInt64(current["revision"])
	t.Logf("AS-4: binding before Pause: controller_state=%v turn_state=%v pause_state=%v binding_state=%v", current["controller_state"], current["turn_state"], current["pause_state"], current["binding_state"])
	pauseInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, rig.bindingID, revision)
	pauseEnvelope := decodeObject(t, rig.harness.run(t, rig.project, "service", "invoke", rig.serviceID, "controller.pause",
		"--input", pauseInput, "--idempotency-key", "as4-pause", "--yes", "--json"))
	pauseResult := serviceResultDocument(t, serviceCommandDocument(t, pauseEnvelope))
	t.Logf("AS-4: pause result pause_state=%v controller_state=%v", pauseResult["pause_state"], pauseResult["controller_state"])
	deadline := time.Now().Add(30 * time.Second)
	var pausedBinding map[string]any
	for attempt := 0; time.Now().Before(deadline); attempt++ {
		pausedBinding = inspectManagedBinding(t, rig.harness, rig.project, rig.serviceID, rig.bindingID, fmt.Sprintf("as4-inspect-%d", attempt))
		if pausedBinding["pause_state"] == "paused" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if pausedBinding["pause_state"] != "paused" {
		t.Fatalf("Pause did not complete for a failed worker: %#v", pausedBinding)
	}
	pausedRevision, _ := numberAsInt64(pausedBinding["revision"])
	turnsAtPause := countFixtureEvents(t, rig.codexHome, "turn_accepted")
	wakesAtPause := len(rig.wakeTexts(t))
	// Retries stop: no turn starts for well over the backoff and the status read interval.
	time.Sleep(15 * time.Second)
	if got := countFixtureEvents(t, rig.codexHome, "turn_accepted"); got != turnsAtPause {
		t.Fatalf("retries continued while paused: %d turns at the pause, %d after", turnsAtPause, got)
	}
	snapshot := decodeObject(t, rig.harness.run(t, rig.project, "chat", "snapshot", "--json"))
	members, _ := snapshot["members"].([]any)
	paused := false
	for _, raw := range members {
		if member, _ := raw.(map[string]any); member["id"] == rig.memberID {
			paused = member["delivery_paused"] == true
		}
	}
	if !paused {
		t.Fatalf("the worker is not shown as paused: %#v", members)
	}
	t.Logf("AS-4: paused; no turn started in 15 s (turns accepted %d)", turnsAtPause)

	resumeAt := time.Now()
	resumeInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, rig.bindingID, pausedRevision)
	rig.harness.run(t, rig.project, "service", "invoke", rig.serviceID, "controller.acquire",
		"--input", resumeInput, "--idempotency-key", "as4-resume", "--yes", "--json")
	// The first accepted turn after the resume is the manager's onboarding; the oracle is a mailbox wake.
	rig.waitWakes(t, wakesAtPause+1, 40*time.Second)
	wakes := rig.wakeTexts(t)
	if last := wakes[len(wakes)-1]; !strings.HasPrefix(last, "Teamup: 1 unread") {
		t.Fatalf("the wake after the resume is %q", last)
	}
	t.Logf("AS-4: a mailbox wake (inp_… turn, %q) started %.1fs after the resume", wakes[len(wakes)-1], time.Since(resumeAt).Seconds())
	rig.waitActivity(t, "idle", 30*time.Second)
}
