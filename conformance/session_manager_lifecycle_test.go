//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR7ASessionManagerEnableWithoutPrewrittenConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping session-manager process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	bundle := filepath.Join(harness.root, "config-free-session-manager-bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, filepath.Join("..", "plugins", "session-manager"),
		filepath.Join(bundle, "teamup-session-manager"), "./cmd/teamup-session-manager")
	manifest, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(bundle, "manifest.json")
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "config-free-session-manager")
	active := filepath.Join(project, ".teamup", "plugin-config", "teamup.session-manager", "active")
	if _, err := os.Lstat(active); !os.IsNotExist(err) {
		t.Fatalf("active config was prewritten: %v", err)
	}
	harness.run(t, project, "server", "up", "-d")
	harness.installBundle(t, project, manifestPath)
	enabled := harness.run(t, project, "plugin", "enable", "teamup.session-manager", "--json")
	serviceID := serviceIDFromEnablement(t, enabled)
	api := harness.api(t, project)
	waitServiceAvailability(t, api, api.operator(), serviceID, "ready")
	if info, err := os.Lstat(active); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("service did not create private active config: info=%v err=%v", info, err)
	}
	harness.run(t, project, "plugin", "disable", "teamup.session-manager", "--yes", "--json")
}

// Ratchet integration (P4f F-5, owner 2026-10-30): managed Codex gets no mail
// on redesign after P4f until P6-2a moves it onto the managed link and the
// landing port. Mechanism: wake route removed by P4f before its replacement.
// Nothing restores it here; P6-2a rebuilds this case.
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
	serviceReportGate := filepath.Join(harness.root, "service-report-gate")
	if err = os.Mkdir(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	scenarioPath := filepath.Join(codexHome, "scenario.json")
	scenario := `{"version":1,"methods":{"turn/start":["complete","complete","complete","complete","durable_working","complete","complete","complete","complete","complete"],"turn/steer":["complete"]}}`
	if err = os.WriteFile(scenarioPath, []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env,
		"CODEX_HOME="+codexHome,
		"TEAMUP_TEST_SERVICE_REPORT_GATE="+serviceReportGate,
		"PATH="+fixtureBin+":"+os.Getenv("PATH"),
	)
	project := harness.project(t, "managed-codex")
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
	// The manual server hold keeps this long-running lifecycle test stable;
	// enabling the selected service itself performs its first start attempt.
	api := harness.api(t, project)
	operator := api.operator()
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	byoc := harness.startFixture(t, project, filepath.Join(harness.root, "byoc-ledger"))
	byocMemberID := attachAndPublish(t, byoc, "byoc", "queue")

	spawnOutput, spawnErr := harness.runResult(project, "service", "invoke", "teamup.session-manager", "worker.spawn",
		"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "r7a-spawn", "--yes", "--json")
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
	nativeID, _ := spawnResult["native_conversation_id"].(string)
	if nativeID == "" || !strings.HasPrefix(nativeID, "00000000-0000-") {
		t.Fatalf("spawn result omitted exact native conversation ID: %#v", spawnResult)
	}

	replayEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.spawn",
		"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "r7a-spawn", "--yes", "--json"))
	replayResult := serviceResultDocument(t, serviceCommandDocument(t, replayEnvelope))
	if replayResult["binding_id"] != bindingID || replayResult["member_id"] != memberID || replayResult["revision"] != spawnResult["revision"] ||
		countFixtureEvents(t, codexHome, "thread_started") != 1 {
		t.Fatalf("same-key spawn replay created or replaced native state: replay=%#v", replayEnvelope)
	}

	secondEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.spawn",
		"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "r7a-spawn-second", "--yes", "--json"))
	secondResult := serviceResultDocument(t, serviceCommandDocument(t, secondEnvelope))
	secondBindingID, _ := secondResult["binding_id"].(string)
	secondMemberID, _ := secondResult["member_id"].(string)
	_, secondRevisionOK := numberAsInt64(secondResult["revision"])
	if secondBindingID == "" || secondMemberID == "" || !secondRevisionOK || secondBindingID == bindingID || secondMemberID == memberID ||
		secondResult["controller_state"] != "ready" || secondResult["attachment_state"] != "online" ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 {
		t.Fatalf("second spawn was not isolated: %#v", secondEnvelope)
	}

	releaseInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, revision)
	releaseEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", releaseInput, "--idempotency-key", "r7a-release", "--yes", "--json"))
	releaseResult := serviceResultDocument(t, serviceCommandDocument(t, releaseEnvelope))
	releasedRevision, ok := numberAsInt64(releaseResult["revision"])
	if !ok || releaseResult["controller_state"] != "none" || releaseResult["attachment_state"] != "unknown" {
		t.Fatalf("release result=%#v", releaseEnvelope)
	}
	assertMemberOnline(t, harness, project, secondMemberID, true)
	assertMemberOnline(t, harness, project, byocMemberID, true)

	acquireInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, releasedRevision)
	acquireEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.acquire",
		"--input", acquireInput, "--idempotency-key", "r7a-acquire", "--yes", "--json"))
	acquireResult := serviceResultDocument(t, serviceCommandDocument(t, acquireEnvelope))
	if acquireResult["binding_id"] != bindingID || acquireResult["member_id"] != memberID || acquireResult["controller_state"] != "ready" || acquireResult["attachment_state"] != "online" {
		t.Fatalf("acquire replaced exact identity: %#v", acquireEnvelope)
	}
	acquiredRevision, acquiredRevisionOK := numberAsInt64(acquireResult["revision"])
	if !acquiredRevisionOK || countFixtureEvents(t, codexHome, "thread_resumed") != 1 {
		t.Fatalf("exact acquire evidence was not singular: %#v", acquireEnvelope)
	}

	optionsInput := fmt.Sprintf(`{"binding_id":%q}`, bindingID)
	optionsEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.configure-options",
		"--input", optionsInput, "--idempotency-key", "r7a-configure-options", "--json"))
	optionsResult := serviceResultDocument(t, serviceCommandDocument(t, optionsEnvelope))
	models, _ := optionsResult["models"].([]any)
	optionsRevision, optionsRevisionOK := numberAsInt64(optionsResult["revision"])
	if !optionsRevisionOK || optionsRevision != acquiredRevision || len(models) != 2 || optionsResult["binding_id"] != bindingID {
		t.Fatalf("live configure options=%#v", optionsEnvelope)
	}
	configureInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d,"reasoning_effort":"medium"}`, bindingID, acquiredRevision)
	configureEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.configure",
		"--input", configureInput, "--idempotency-key", "r7a-configure", "--yes", "--json"))
	configureResult := serviceResultDocument(t, serviceCommandDocument(t, configureEnvelope))
	configuredRevision, configuredRevisionOK := numberAsInt64(configureResult["revision"])
	requested, _ := configureResult["requested_settings"].(map[string]any)
	effective, _ := configureResult["effective_settings"].(map[string]any)
	if !configuredRevisionOK || configuredRevision <= acquiredRevision || configureResult["binding_id"] != bindingID || configureResult["member_id"] != memberID ||
		requested["model"] != "fixture-model" || requested["reasoning_effort"] != "medium" || effective["model"] != "fixture-model" || effective["reasoning_effort"] != "medium" ||
		countFixtureEvents(t, codexHome, "thread_settings_updated") != 1 {
		t.Fatalf("configure exact binding=%#v", configureEnvelope)
	}
	configureReplay := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.configure",
		"--input", configureInput, "--idempotency-key", "r7a-configure", "--yes", "--json"))
	configureReplayResult := serviceResultDocument(t, serviceCommandDocument(t, configureReplay))
	if configureReplayResult["revision"] != configureResult["revision"] || countFixtureEvents(t, codexHome, "thread_settings_updated") != 1 {
		t.Fatalf("configure replay repeated native update: %#v", configureReplay)
	}
	sameInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d,"reasoning_effort":"medium"}`, bindingID, configuredRevision)
	sameEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.configure",
		"--input", sameInput, "--idempotency-key", "r7a-configure-same", "--yes", "--json"))
	sameResult := serviceResultDocument(t, serviceCommandDocument(t, sameEnvelope))
	acquiredRevision, acquiredRevisionOK = numberAsInt64(sameResult["revision"])
	if !acquiredRevisionOK || acquiredRevision <= configuredRevision || countFixtureEvents(t, codexHome, "thread_settings_updated") != 1 {
		t.Fatalf("same-pair configure was not journaled cleanly: %#v", sameEnvelope)
	}

	members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
	memberList, _ := members["members"].([]any)
	firstMatches, secondMatches := 0, 0
	for _, value := range memberList {
		member, _ := value.(map[string]any)
		if member["id"] == memberID {
			firstMatches++
		}
		if member["id"] == secondMemberID {
			secondMatches++
		}
	}
	if firstMatches != 1 || secondMatches != 1 {
		t.Fatalf("managed member identity counts=(%d,%d) members=%#v", firstMatches, secondMatches, members)
	}
	assertMemberOnline(t, harness, project, memberID, true)
	assertMemberOnline(t, harness, project, secondMemberID, true)
	assertMemberOnline(t, harness, project, byocMemberID, true)

	acceptedBefore := countFixtureEvents(t, codexHome, "turn_accepted")
	acceptedMessage := admittedMessage(t, sendAdmission(t, harness, project, memberID, "normal"), memberID)
	waitFixtureEventCount(t, codexHome, "turn_accepted", acceptedBefore+1)
	waitFixtureEventCount(t, codexHome, "mailbox_read", 1)
	if countFixtureEvents(t, codexHome, "turn_accepted") != acceptedBefore+1 || countFixtureEvents(t, codexHome, "queue_started") != 0 {
		t.Fatalf("managed connector did not prove exact idle wake start: message=%#v", acceptedMessage)
	}

	// A normal accepted turn remains busy. Idle-only release must refuse to
	// interrupt it or relinquish its controller/owner; priority steering can
	// finish the task before a later explicit clean release.
	waitOnlineAgentStatus(t, harness, project, "idle")
	racedMessage := admittedMessage(t, sendAdmission(t, harness, project, memberID, "normal"), memberID)
	waitFixtureEventCount(t, codexHome, "turn_accepted", acceptedBefore+2)
	waitFixtureEventCount(t, codexHome, "mailbox_read", 2)
	working := waitManagedBindingTurn(t, harness, project, serviceID, bindingID, "working", "r7a-inspect-working-before-release")
	workingRevision, ok := numberAsInt64(working["revision"])
	if !ok {
		t.Fatalf("working observation has no revision: %#v", working)
	}
	raceReleaseInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, workingRevision)
	busyReleaseRaw, busyReleaseErr := harness.runResult(project, "service", "invoke", serviceID, "controller.release",
		"--input", raceReleaseInput, "--idempotency-key", "r7a-release-delivery-race", "--yes", "--json")
	busyRelease := serviceCommandDocument(t, decodeObject(t, busyReleaseRaw))
	if busyReleaseErr == nil || busyRelease["state"] != "failed" || busyRelease["terminal_code"] != "turn_active" {
		t.Fatalf("idle-only release did not preserve working task: error=%v result=%s", busyReleaseErr, busyReleaseRaw)
	}
	retained := inspectManagedBinding(t, harness, project, serviceID, bindingID, "r7a-inspect-retained-busy-owner")
	if retained["controller_state"] != "ready" || retained["member_id"] != memberID {
		t.Fatalf("busy release relinquished managed controller: %#v", retained)
	}
	assertMemberOnline(t, harness, project, memberID, true)
	if countFixtureEvents(t, codexHome, "turn_accepted") != acceptedBefore+2 || countFixtureEvents(t, codexHome, "queue_started") != 0 {
		t.Fatalf("release race duplicated or fabricated a native wake: message=%#v", racedMessage)
	}
	if busyMember := waitOnlineAgentStatus(t, harness, project, "busy"); busyMember != memberID {
		t.Fatal("busy native identity changed")
	}
	admittedMessage(t, sendAdmission(t, harness, project, memberID, "urgent"), memberID)
	waitFixtureEventCount(t, codexHome, "turn_steered", 1)
	retained = waitManagedBindingTurn(t, harness, project, serviceID, bindingID, "idle", "r7a-inspect-after-finish-steer")
	retainedRevision, _ := numberAsInt64(retained["revision"])
	raceReleaseInput = fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, retainedRevision)
	racedReleaseEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", raceReleaseInput, "--idempotency-key", "r7a-release-after-task-finished", "--yes", "--json"))
	racedReleaseResult := serviceResultDocument(t, serviceCommandDocument(t, racedReleaseEnvelope))
	racedReleaseRevision, racedReleaseRevisionOK := numberAsInt64(racedReleaseResult["revision"])
	if !racedReleaseRevisionOK || racedReleaseResult["controller_state"] != "none" || racedReleaseResult["attachment_state"] != "unknown" {
		t.Fatalf("release after delivery race=%#v", racedReleaseEnvelope)
	}
	racedAcquireInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, racedReleaseRevision)
	racedAcquireEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.acquire",
		"--input", racedAcquireInput, "--idempotency-key", "r7a-acquire-after-delivery-race", "--yes", "--json"))
	racedAcquireResult := serviceResultDocument(t, serviceCommandDocument(t, racedAcquireEnvelope))
	racedRequested, _ := racedAcquireResult["requested_settings"].(map[string]any)
	racedEffective, _ := racedAcquireResult["effective_settings"].(map[string]any)
	if racedAcquireResult["binding_id"] != bindingID || racedAcquireResult["member_id"] != memberID ||
		racedAcquireResult["controller_state"] != "ready" || racedAcquireResult["attachment_state"] != "online" ||
		racedRequested["reasoning_effort"] != "medium" || racedEffective["reasoning_effort"] != "medium" ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 || countFixtureEvents(t, codexHome, "thread_resumed") != 2 {
		t.Fatalf("post-race acquire replaced exact identity: %#v", racedAcquireEnvelope)
	}

	runtimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	pidNumber, pidOK := runtimeStatus["pid"].(json.Number)
	pid, pidErr := pidNumber.Int64()
	if !pidOK || pidErr != nil || pid <= 1 || uint64(pid) > uint64(^uint(0)>>1) {
		t.Fatalf("runtime status omitted live PID: %#v", runtimeStatus)
	}
	serverProcess, err := os.FindProcess(int(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer serverProcess.Release()
	if err = serverProcess.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProcessExit(t, serverProcess)
	harness.run(t, project, "server", "up", "-d")
	restartedAPI := harness.api(t, project)
	restartedOperator := restartedAPI.operator()
	waitServiceAvailability(t, restartedAPI, restartedOperator, serviceID, "ready")

	firstAfterCrash := waitManagedBindingReady(t, harness, project, serviceID, bindingID, "r7a-inspect-first-after-crash")
	secondAfterCrash := waitManagedBindingReady(t, harness, project, serviceID, secondBindingID, "r7a-inspect-second-after-crash")
	firstAfterCrashRevision, firstRevisionOK := numberAsInt64(firstAfterCrash["revision"])
	secondAfterCrashRevision, secondRevisionAfterCrashOK := numberAsInt64(secondAfterCrash["revision"])
	if !firstRevisionOK || !secondRevisionAfterCrashOK || firstAfterCrash["member_id"] != memberID || secondAfterCrash["member_id"] != secondMemberID ||
		firstAfterCrash["native_conversation_id"] != nativeID || secondAfterCrash["native_conversation_id"] != secondResult["native_conversation_id"] ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 || countFixtureEvents(t, codexHome, "thread_resumed") != 4 {
		t.Fatalf("automatic recovery failed exact identity or duplicated native state: first=%#v second=%#v", firstAfterCrash, secondAfterCrash)
	}
	// The external fixture owns its own process. Clear its dead transport without
	// asking the replacement server to authenticate the old server's handle,
	// then explicitly reconnect the same native subject.
	byoc.request(map[string]any{
		"request_id": "clear-byoc-after-crash", "subject": "byoc", "command": "crash",
	})
	reconnectedBYOC := byoc.request(map[string]any{
		"request_id": "reconnect-byoc-after-crash", "subject": "byoc",
		"command": "reconnect", "display_name": "Byoc",
	})
	if reconnectedMemberID := memberIDFromAttach(t, reconnectedBYOC); reconnectedMemberID != byocMemberID {
		t.Fatalf("BYOC reconnect replaced identity: got %s, want %s", reconnectedMemberID, byocMemberID)
	}
	waitMemberOnline(t, harness, project, byocMemberID, true)

	firstFinalRelease := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, firstAfterCrashRevision)
	harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", firstFinalRelease, "--idempotency-key", "r7a-release-final", "--yes", "--json")
	secondRelease := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, secondBindingID, secondAfterCrashRevision)
	secondFinalEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", secondRelease, "--idempotency-key", "r7a-release-second", "--yes", "--json"))
	secondFinalResult := serviceResultDocument(t, serviceCommandDocument(t, secondFinalEnvelope))
	secondFinalRevision, secondFinalRevisionOK := numberAsInt64(secondFinalResult["revision"])
	if !secondFinalRevisionOK {
		t.Fatalf("second final release omitted revision: %#v", secondFinalEnvelope)
	}
	assertMemberOnline(t, harness, project, memberID, false)
	assertMemberOnline(t, harness, project, secondMemberID, false)
	waitMemberOnline(t, harness, project, byocMemberID, true)
	if countFixtureEvents(t, codexHome, "thread_started") != 2 || countFixtureEvents(t, codexHome, "thread_resumed") != 4 {
		t.Fatal("release paths repeated a native create or resume effect")
	}

	threadIDs := fixtureThreadIDs(t, codexHome)
	if len(threadIDs) != 2 {
		t.Fatalf("fixture thread identities=%v", threadIDs)
	}
	closeExternal := startExternalCodexWriter(t, fakeCodex, project, harness.env, threadIDs[1])
	busyInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, secondBindingID, secondFinalRevision)
	busyRaw, _ := harness.runResult(project, "service", "invoke", serviceID, "controller.acquire",
		"--input", busyInput, "--idempotency-key", "r7a-external-writer-busy", "--yes", "--json")
	busyEnvelope := decodeObject(t, busyRaw)
	busyCommand := serviceCommandDocument(t, busyEnvelope)
	if busyCommand["state"] != "failed" || busyCommand["terminal_code"] != "busy" ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 {
		t.Fatalf("external writer was not a definite no-effect refusal: %#v", busyEnvelope)
	}
	busyBinding := inspectManagedBinding(t, harness, project, serviceID, secondBindingID, "r7a-inspect-external-busy")
	if busyBinding["controller_state"] != "none" || busyBinding["availability"].(map[string]any)["code"] != "busy" {
		t.Fatalf("external writer refusal projection=%#v", busyBinding)
	}
	closeExternal()
	// A fresh external exact resume proves orderly writer exit released the
	// native lock; Teamup still does not take over or auto-acquire the binding.
	closeExternalAgain := startExternalCodexWriter(t, fakeCodex, project, harness.env, threadIDs[1])
	closeExternalAgain()

	// Under last_state (the default), a deliberate server stop keeps a running
	// worker's intent: after the next start it resumes the same conversation.
	firstReleased := inspectManagedBinding(t, harness, project, serviceID, bindingID, "r7a-before-intentional-down")
	firstReleasedRevision, releasedRevisionOK := numberAsInt64(firstReleased["revision"])
	if !releasedRevisionOK {
		t.Fatalf("released binding omitted revision: %#v", firstReleased)
	}
	intentionalAcquire := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, firstReleasedRevision)
	harness.run(t, project, "service", "invoke", serviceID, "controller.acquire",
		"--input", intentionalAcquire, "--idempotency-key", "r7a-acquire-before-intentional-down", "--yes", "--json")
	if setting := harness.run(t, project, "config", "show"); !strings.Contains(string(setting), "agents_after_server_restart: last_state") {
		t.Fatalf("default agents_after_server_restart = %q", setting)
	}
	resumesBeforeRetainedDown := countFixtureEvents(t, codexHome, "thread_resumed")
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	retainedAPI := harness.api(t, project)
	waitServiceAvailability(t, retainedAPI, retainedAPI.operator(), serviceID, "ready")
	resumed := waitManagedBindingReady(t, harness, project, serviceID, bindingID, "r7a-after-retained-down")
	if resumed["member_id"] != memberID || resumed["native_conversation_id"] != nativeID ||
		countFixtureEvents(t, codexHome, "thread_resumed") != resumesBeforeRetainedDown+1 ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 {
		t.Fatalf("last_state did not resume the same worker once: %#v", resumed)
	}

	// Installing a second manager bundle only selects it; a plugin Restart
	// applies it and the running worker comes back on the same conversation.
	upgradeDirectory := filepath.Join(harness.root, "session-manager-plugin-upgrade")
	if err := os.Mkdir(upgradeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	installRootlessArtifact(t, managerBinary, filepath.Join(upgradeDirectory, "teamup-session-manager"), 0o700)
	var upgradeManifest map[string]any
	if err := json.Unmarshal(manifest, &upgradeManifest); err != nil {
		t.Fatal(err)
	}
	upgradeManifest["plugin_version"] = "0.1.0-conformance-upgrade"
	if err := os.WriteFile(filepath.Join(upgradeDirectory, "manifest.json"), mustJSON(t, upgradeManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	harness.installBundle(t, project, filepath.Join(upgradeDirectory, "manifest.json"))
	pending := decodeObject(t, harness.run(t, project, "plugin", "status", "teamup.session-manager", "--json"))
	pendingPlugin, _ := pending["plugin"].(map[string]any)
	if pendingPlugin["restart_needed"] != true || pendingPlugin["observed_version"] != "0.1.0-conformance-upgrade" ||
		pendingPlugin["running_version"] == "0.1.0-conformance-upgrade" {
		t.Fatalf("installed update is not pending: %#v", pending)
	}
	resumesBeforeUpgrade := countFixtureEvents(t, codexHome, "thread_resumed")
	restartedPlugin := decodeObject(t, harness.run(t, project, "plugin", "restart", "teamup.session-manager", "--json"))
	appliedPlugin, _ := restartedPlugin["plugin"].(map[string]any)
	if appliedPlugin["running_version"] != "0.1.0-conformance-upgrade" || appliedPlugin["restart_needed"] != false {
		t.Fatalf("plugin restart did not apply the update: %#v", restartedPlugin)
	}
	upgradedAPI := harness.api(t, project)
	waitServiceAvailability(t, upgradedAPI, upgradedAPI.operator(), serviceID, "ready")
	upgraded := waitManagedBindingReady(t, harness, project, serviceID, bindingID, "r7a-after-upgrade-restart")
	if upgraded["member_id"] != memberID || upgraded["native_conversation_id"] != nativeID ||
		countFixtureEvents(t, codexHome, "thread_resumed") != resumesBeforeUpgrade+1 ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 {
		t.Fatalf("the worker did not come back once after the upgrade restart: %#v", upgraded)
	}

	// Under off, a deliberate server stop suppresses established running
	// intent even though the exact conversation remains resumable. The
	// earlier hard-crash cut proved the opposite path without an explicit
	// acquire request.
	harness.run(t, project, "config", "set", "agents_after_server_restart", "off")
	resumesBeforeIntentionalDown := countFixtureEvents(t, codexHome, "thread_resumed")
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	intentionalAPI := harness.api(t, project)
	waitServiceAvailability(t, intentionalAPI, intentionalAPI.operator(), serviceID, "ready")
	firstStopped := inspectManagedBinding(t, harness, project, serviceID, bindingID, "r7a-after-intentional-down")
	if firstStopped["controller_state"] != "none" || firstStopped["member_id"] != memberID ||
		firstStopped["native_conversation_id"] != nativeID || countFixtureEvents(t, codexHome, "thread_resumed") != resumesBeforeIntentionalDown {
		t.Fatalf("deliberate stop resurrected or replaced the worker: %#v", firstStopped)
	}

	// Crash after the third native conversation and its correlated onboarding
	// item are durable, but before the active onboarding turn can complete or
	// the spawn can report. Restart may inspect that exact conversation only;
	// it must not replay onboarding or manufacture a replacement worker.
	durableBeforePartial := countFixtureEvents(t, codexHome, "turn_durable")
	resumesBeforePartial := countFixtureEvents(t, codexHome, "thread_resumed")
	workingBeforePartial := countFixtureEvents(t, codexHome, "turn_working")
	// Each new native controller reads the scenario at launch. Select its next
	// exact global turn/start request instead of reusing an ordinal consumed by
	// the earlier busy-release case.
	partialActions := make([]string, countFixtureMethodRequests(t, codexHome, "turn/start")+1)
	for index := range partialActions {
		partialActions[index] = "complete"
	}
	partialActions[len(partialActions)-1] = "durable_working"
	partialScenario, err := json.Marshal(map[string]any{"version": 1, "methods": map[string]any{
		"turn/start": partialActions, "turn/steer": []string{"complete"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(scenarioPath, partialScenario, 0o600); err != nil {
		t.Fatal(err)
	}
	partialResultChannel := make(chan commandResult, 1)
	go func() {
		data, runErr := harness.runResult(project, "service", "invoke", serviceID, "worker.spawn",
			"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "r7a-partial-spawn", "--yes", "--json")
		partialResultChannel <- commandResult{data: data, err: runErr}
	}()
	waitFixtureEventCount(t, codexHome, "thread_started", 3)
	waitFixtureEventCount(t, codexHome, "turn_durable", durableBeforePartial+1)
	waitFixtureEventCount(t, codexHome, "turn_working", workingBeforePartial+1)
	partialThreadIDs := fixtureThreadIDs(t, codexHome)
	if len(partialThreadIDs) != 3 || countFixtureThreadEvents(t, codexHome, "turn_working", partialThreadIDs[2]) != 1 {
		t.Fatalf("partial onboarding did not leave exactly the new worker's turn active: threads=%v", partialThreadIDs)
	}
	partialRuntimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	partialPIDNumber, partialPIDOK := partialRuntimeStatus["pid"].(json.Number)
	partialPID, partialPIDErr := partialPIDNumber.Int64()
	if !partialPIDOK || partialPIDErr != nil || partialPID <= 1 || uint64(partialPID) > uint64(^uint(0)>>1) {
		t.Fatalf("partial runtime status omitted live PID: %#v", partialRuntimeStatus)
	}
	partialServer, err := os.FindProcess(int(partialPID))
	if err != nil {
		t.Fatal(err)
	}
	defer partialServer.Release()
	if err = partialServer.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProcessExit(t, partialServer)
	select {
	case <-partialResultChannel:
	case <-time.After(5 * time.Second):
		t.Fatal("partial spawn caller did not observe the project-server crash")
	}
	harness.run(t, project, "server", "up", "-d")
	partialAPI := harness.api(t, project)
	waitServiceAvailability(t, partialAPI, partialAPI.operator(), serviceID, "ready")
	listEnvelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.list",
		"--input", `{}`, "--idempotency-key", "r7a-list-after-partial", "--json"))
	listResult := serviceResultDocument(t, serviceCommandDocument(t, listEnvelope))
	bindings, _ := listResult["bindings"].([]any)
	partialBindings := 0
	for _, value := range bindings {
		binding, _ := value.(map[string]any)
		if binding["binding_state"] == "creating" && binding["conversation_state"] == "unknown" &&
			binding["controller_state"] == "none" && binding["turn_state"] == "idle" && binding["attachment_state"] == "unknown" {
			partialBindings++
			if binding["member_id"] == nil {
				t.Fatalf("durable partial spawn lost its pinned member evidence: %#v", binding)
			}
		}
	}
	// Reconciliation may Read the exact pinned conversation for evidence; it
	// must not acquire/resume it or submit another onboarding turn.
	if partialBindings != 1 || len(bindings) != 3 || countFixtureEvents(t, codexHome, "thread_started") != 3 ||
		countFixtureEvents(t, codexHome, "turn_durable") != durableBeforePartial+1 || countFixtureEvents(t, codexHome, "thread_resumed") != resumesBeforePartial {
		t.Fatalf("partial restart replayed or replaced native state: partial=%d total=%d started=%d durable=%d (want %d) resumed=%d (want %d), bindings=%#v", partialBindings, len(bindings), countFixtureEvents(t, codexHome, "thread_started"), countFixtureEvents(t, codexHome, "turn_durable"), durableBeforePartial+1, countFixtureEvents(t, codexHome, "thread_resumed"), resumesBeforePartial, bindings)
	}
	replayPartialRaw, _ := harness.runResult(project, "service", "invoke", serviceID, "worker.spawn",
		"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "r7a-partial-spawn", "--yes", "--json")
	replayPartial := decodeObject(t, replayPartialRaw)
	if serviceCommandDocument(t, replayPartial)["state"] != "outcome_unknown" ||
		countFixtureEvents(t, codexHome, "thread_started") != 3 || countFixtureEvents(t, codexHome, "turn_durable") != durableBeforePartial+1 {
		t.Fatalf("partial spawn replay crossed a native effect boundary: %#v", replayPartial)
	}

	// Gate the public result endpoint only after a no-op release has committed
	// its local success/outbox entry. Killing the core in that window must leave
	// the command unknown, then a restarted manager must submit the durable late
	// proof before claiming or replaying any native work.
	lateBinding := inspectManagedBinding(t, harness, project, serviceID, bindingID, "r7a-inspect-before-late-result")
	lateRevision, lateRevisionOK := numberAsInt64(lateBinding["revision"])
	if !lateRevisionOK || lateBinding["controller_state"] != "none" || lateBinding["turn_state"] != "idle" {
		t.Fatalf("late-result fixture binding is not safely released: %#v", lateBinding)
	}
	if err = os.WriteFile(serviceReportGate+".enabled", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lateInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, lateRevision)
	lateResultChannel := make(chan commandResult, 1)
	go func() {
		data, runErr := harness.runResult(project, "service", "invoke", serviceID, "controller.release",
			"--input", lateInput, "--idempotency-key", "r7a-late-result", "--yes", "--json")
		lateResultChannel <- commandResult{data: data, err: runErr}
	}()
	waitFileExists(t, serviceReportGate+".entered")
	lateRuntimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	latePIDNumber, latePIDOK := lateRuntimeStatus["pid"].(json.Number)
	latePID, latePIDErr := latePIDNumber.Int64()
	if !latePIDOK || latePIDErr != nil || latePID <= 1 || uint64(latePID) > uint64(^uint(0)>>1) {
		t.Fatalf("late-result runtime status omitted live PID: %#v", lateRuntimeStatus)
	}
	lateServer, err := os.FindProcess(int(latePID))
	if err != nil {
		t.Fatal(err)
	}
	defer lateServer.Release()
	if err = lateServer.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProcessExit(t, lateServer)
	var lostLateResult commandResult
	select {
	case lostLateResult = <-lateResultChannel:
	case <-time.After(5 * time.Second):
		t.Fatal("late-result caller did not observe the project-server crash")
	}
	lostLateEnvelope := decodeObject(t, lostLateResult.data)
	lateCommandID := ""
	if lostLateCommand, ok := lostLateEnvelope["command"].(map[string]any); ok {
		lateCommandID, _ = lostLateCommand["command_id"].(string)
	} else if failure, ok := lostLateEnvelope["error"].(map[string]any); ok {
		if details, detailsOK := failure["details"].(map[string]any); detailsOK {
			lateCommandID, _ = details["command_id"].(string)
		}
	}
	if lateCommandID == "" {
		t.Fatalf("lost report response omitted durable command identity: %#v", lostLateEnvelope)
	}
	if err = os.Remove(serviceReportGate + ".enabled"); err != nil {
		t.Fatal(err)
	}
	harness.run(t, project, "server", "up", "-d")
	lateAPI := harness.api(t, project)
	lateOperator := lateAPI.operator()
	waitServiceAvailability(t, lateAPI, lateOperator, serviceID, "ready")
	lateCommand := waitServiceCommandState(t, lateAPI, lateOperator, lateCommandID, "succeeded")
	if lateCommand["operation_id"] != "controller.release" || countFixtureEvents(t, codexHome, "thread_started") != 3 ||
		countFixtureEvents(t, codexHome, "turn_durable") != durableBeforePartial+1 {
		t.Fatalf("late proof replayed a native effect: %#v", lateCommand)
	}
	replayedLate := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", lateInput, "--idempotency-key", "r7a-late-result", "--yes", "--json"))
	if serviceCommandDocument(t, replayedLate)["command_id"] != lateCommandID {
		t.Fatalf("late-result idempotency replay changed command identity: %#v", replayedLate)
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

func assertMemberOnline(t *testing.T, harness *conformanceHarness, project, memberID string, want bool) {
	t.Helper()
	members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
	for _, value := range members["members"].([]any) {
		member, _ := value.(map[string]any)
		if member["id"] == memberID {
			if (member["presence"] != "offline") != want {
				t.Fatalf("member %s presence=%v, online wanted %v: %#v", memberID, member["presence"], want, members)
			}
			return
		}
	}
	t.Fatalf("member %s missing: %#v", memberID, members)
}

func waitMemberOnline(t *testing.T, harness *conformanceHarness, project, memberID string, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
		for _, value := range members["members"].([]any) {
			member, _ := value.(map[string]any)
			if member["id"] == memberID && (member["presence"] != "offline") == want {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	assertMemberOnline(t, harness, project, memberID, want)
}

func inspectManagedBinding(t *testing.T, harness *conformanceHarness, project, serviceID, bindingID, key string) map[string]any {
	t.Helper()
	input := fmt.Sprintf(`{"binding_id":%q}`, bindingID)
	envelope := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.inspect",
		"--input", input, "--idempotency-key", key, "--json"))
	return serviceResultDocument(t, serviceCommandDocument(t, envelope))
}

func waitManagedBindingReady(t *testing.T, harness *conformanceHarness, project, serviceID, bindingID, key string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var binding map[string]any
	for attempt := 0; time.Now().Before(deadline); attempt++ {
		binding = inspectManagedBinding(t, harness, project, serviceID, bindingID, fmt.Sprintf("%s-%d", key, attempt))
		if binding["controller_state"] == "ready" && binding["attachment_state"] == "online" {
			return binding
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("automatic recovery did not restore the pinned worker: %#v", binding)
	return nil
}

func waitManagedBindingTurn(t *testing.T, harness *conformanceHarness, project, serviceID, bindingID, turn, key string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var binding map[string]any
	for attempt := 0; time.Now().Before(deadline); attempt++ {
		binding = inspectManagedBinding(t, harness, project, serviceID, bindingID, fmt.Sprintf("%s-%d", key, attempt))
		if binding["controller_state"] == "ready" && binding["attachment_state"] == "online" && binding["turn_state"] == turn {
			return binding
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("managed worker did not observe native %s state: %#v", turn, binding)
	return nil
}

func countFixtureEvents(t *testing.T, codexHome, kind string) int {
	t.Helper()
	ledger, err := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(ledger), `"kind":"`+kind+`"`)
}

func countFixtureMethodRequests(t *testing.T, codexHome, method string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var event struct {
			Kind   string `json:"kind"`
			Method string `json:"method"`
		}
		if len(line) == 0 || json.Unmarshal(line, &event) != nil {
			t.Fatalf("invalid fixture ledger line: %s", line)
		}
		if event.Kind == "request" && event.Method == method {
			count++
		}
	}
	return count
}

func fixtureThreadIDs(t *testing.T, codexHome string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	var result []string
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var event struct {
			Kind     string `json:"kind"`
			ThreadID string `json:"thread_id"`
		}
		if len(line) == 0 || json.Unmarshal(line, &event) != nil {
			t.Fatalf("invalid fixture ledger line: %s", line)
		}
		if event.Kind == "thread_started" {
			result = append(result, event.ThreadID)
		}
	}
	return result
}

func startExternalCodexWriter(t *testing.T, binary, directory string, environment []string, threadID string) func() {
	t.Helper()
	command := exec.Command(binary, "app-server")
	command.Dir, command.Env = directory, environment
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	request := func(id int, method string, params any) {
		line, marshalErr := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, writeErr := stdin.Write(append(line, '\n')); writeErr != nil {
			t.Fatalf("external App Server request: %v", writeErr)
		}
		responseLine, readErr := reader.ReadBytes('\n')
		if readErr != nil {
			t.Fatalf("external App Server response: %v (%s)", readErr, stderr.String())
		}
		var response map[string]any
		if json.Unmarshal(responseLine, &response) != nil || response["error"] != nil || response["result"] == nil {
			t.Fatalf("external App Server rejected %s: %s", method, responseLine)
		}
	}
	request(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "teamup-external-writer", "version": "1"}})
	request(2, "thread/resume", map[string]any{"threadId": threadID, "excludeTurns": true})
	closed := false
	closeWriter := func() {
		if closed {
			return
		}
		closed = true
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- command.Wait() }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = command.Process.Kill()
			<-done
		}
	}
	t.Cleanup(closeWriter)
	return closeWriter
}

func waitFixtureEventCount(t *testing.T, codexHome, kind string, want int) {
	t.Helper()
	// Native status is refreshed every five seconds; allow two observations
	// when a retained wake must wait for a busy-to-idle change.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if countFixtureEvents(t, codexHome, kind) >= want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("fixture event %s did not reach count %d", kind, want)
}

func waitFileExists(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("file did not appear: %s", path)
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
