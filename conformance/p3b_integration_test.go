//go:build linux

package conformance

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// p3bRoom is a real core with the real session manager and the fixture Codex
// app server, for the P3b core/manager contract rows.
type p3bRoom struct {
	harness   *conformanceHarness
	project   string
	serviceID string
	api       *externalAPI
	operator  string
	codexHome string
	fakeCodex string
}

// newP3BRoom boots the room. A scenario keeps the onboarding turn running, so
// a spawn stays unfinished until the test ends it.
func newP3BRoom(t *testing.T, name, scenario string) *p3bRoom {
	t.Helper()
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
	if scenario != "" {
		if err = os.WriteFile(filepath.Join(codexHome, "scenario.json"), []byte(scenario), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	harness.env = replaceEnvironment(harness.env, "CODEX_HOME="+codexHome, "PATH="+fixtureBin+":"+os.Getenv("PATH"))
	project := harness.project(t, name)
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
	return &p3bRoom{harness: harness, project: project, serviceID: serviceID, api: api, operator: operator, codexHome: codexHome, fakeCodex: fakeCodex}
}

// invoke runs one operator command on the session manager and returns the
// command envelope.
func (room *p3bRoom) invoke(t *testing.T, operation, input, key string) map[string]any {
	t.Helper()
	return decodeObject(t, room.harness.run(t, room.project, "service", "invoke", room.serviceID, operation,
		"--input", input, "--idempotency-key", key, "--yes", "--json"))
}

// startSpawn begins a spawn that stays unfinished and returns the channel its
// final envelope arrives on.
func (room *p3bRoom) startSpawn(key string) <-chan commandResult {
	result := make(chan commandResult, 1)
	go func() {
		data, err := room.harness.runResult(room.project, "service", "invoke", room.serviceID, "worker.spawn",
			"--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", key, "--yes", "--json")
		result <- commandResult{data: data, err: err}
	}()
	return result
}

// commandByOperation returns the newest core command of an operation.
func (room *p3bRoom) commandByOperation(t *testing.T, operation string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		status, page := room.api.request(http.MethodGet, "/v1/service-commands?limit=100", nil, room.operator)
		commands, _ := page["commands"].([]any)
		if status == http.StatusOK {
			for index := len(commands) - 1; index >= 0; index-- {
				if command, _ := commands[index].(map[string]any); command["operation_id"] == operation {
					return command
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no %s command appeared", operation)
	return nil
}

func (room *p3bRoom) coreDatabase(t *testing.T) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+filepath.Join(room.project, ".teamup", "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

// inFlightSpawn starts a spawn that stays unfinished and returns its command
// and binding, once the worker's member is online and busy in its onboarding
// turn.
func (room *p3bRoom) inFlightSpawn(t *testing.T, key string) (spawn <-chan commandResult, commandID, bindingID string) {
	t.Helper()
	spawn = room.startSpawn(key)
	waitOnlineAgentStatus(t, room.harness, room.project, "busy")
	command := room.commandByOperation(t, "worker.spawn")
	commandID, _ = command["command_id"].(string)
	listed := serviceResultDocument(t, serviceCommandDocument(t, room.invoke(t, "worker.list", `{}`, key+"-list")))
	bindings, _ := listed["bindings"].([]any)
	for _, value := range bindings {
		if binding, _ := value.(map[string]any); binding["origin_command_id"] == commandID {
			bindingID, _ = binding["binding_id"].(string)
		}
	}
	if commandID == "" || bindingID == "" {
		t.Fatalf("in-flight spawn command=%q binding=%q list=%#v", commandID, bindingID, listed)
	}
	return spawn, commandID, bindingID
}

// waitCore polls a read-only query on the core's database until it holds.
func (room *p3bRoom) waitCore(t *testing.T, what, query string, args ...any) {
	t.Helper()
	database := room.coreDatabase(t)
	deadline := time.Now().Add(30 * time.Second)
	for {
		var ok bool
		if err := database.QueryRow(query, args...).Scan(&ok); err == nil && ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("core never showed %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Core wire §6: worker.cancel on an unfinished spawn. The manager commits its
// decision and the core records it (the target becomes cancelling and the
// cancel's obligation and hold are stored); once cleanup is proved the manager
// reports cancellation and the core makes the spawn cancelled. The effect
// authority, obligation and hold travel on the real routes.
func TestP3BCancelReachesCancelledAtTheCore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping P3b core/manager conformance in short mode")
	}
	room := newP3BRoom(t, "p3b-cancel", `{"version":1,"methods":{"turn/start":["durable_working"]}}`)
	spawn, commandID, bindingID := room.inFlightSpawn(t, "p3b-cancel-spawn")
	cancelCommand := serviceCommandDocument(t, room.invoke(t, "worker.cancel",
		fmt.Sprintf(`{"binding_id":%q,"command_id":%q}`, bindingID, commandID), "p3b-cancel"))
	cancelled := serviceResultDocument(t, cancelCommand)
	cancelCommandID, _ := cancelCommand["command_id"].(string)
	// The cancel's control is named by its command, and the core completes the
	// cancel command with its own admitted receipt.
	controlID := "ctl_" + strings.TrimPrefix(cancelCommandID, "cmd_")
	if cancelled["decision"] != "admitted" || cancelled["target_command_id"] != commandID || cancelled["target_final"] != "cancelling" {
		t.Fatalf("cancel result = %#v", cancelled)
	}
	final := waitServiceCommandState(t, room.api, room.operator, commandID, "cancelled")
	if final["state"] != "cancelled" || final["terminal_code"] != "cancelled" {
		t.Fatalf("spawn after cancellation = %#v", final)
	}
	select {
	case <-spawn:
	case <-time.After(30 * time.Second):
		t.Fatal("the cancelled spawn's caller never returned")
	}
	database := room.coreDatabase(t)
	var decision, obligation, hold string
	var epoch, revision int64
	if err := database.QueryRow(`SELECT decision,target_effect_epoch,obligation_id,obligation_revision,hold_id FROM service_command_cancel_records WHERE target_command_id=?`, commandID).
		Scan(&decision, &epoch, &obligation, &revision, &hold); err != nil {
		t.Fatal(err)
	}
	if decision != "admitted" || epoch != 1 || obligation != controlID || revision != 1 || hold != "ctl:"+controlID {
		t.Fatalf("recorded cancel = %s epoch=%d obligation=%s/%d hold=%s", decision, epoch, obligation, revision, hold)
	}
	var kind, application string
	if err := database.QueryRow(`SELECT kind,application FROM service_command_report_ledger WHERE command_id=? AND kind='cancellation'`, commandID).Scan(&kind, &application); err != nil || application != "applied" {
		t.Fatalf("cancellation report kind=%q application=%q err=%v", kind, application, err)
	}
	// The core completed the cancel command itself when it recorded the
	// decision; the manager sends no ordinary report that would contradict it.
	var ordinary int
	if err := database.QueryRow(`SELECT count(*) FROM service_command_report_ledger WHERE command_id=?`, cancelCommandID).Scan(&ordinary); err != nil || ordinary != 0 {
		t.Fatalf("the cancel command has %d manager reports, want none: err=%v", ordinary, err)
	}
	room.waitCore(t, "the cancel's hold released", `SELECT released_at_us IS NOT NULL FROM service_work_holds WHERE service_id=? AND hold_id=?`, room.serviceID, "ctl:"+controlID)
	room.waitCore(t, "no open work hold", `SELECT count(*)=0 FROM service_work_holds WHERE service_id=? AND released_at_us IS NULL`, room.serviceID)
	if processes := fixtureProcesses(t, room.fakeCodex); len(processes) != 0 {
		t.Fatalf("controller processes survived a proved cancellation: %v", processes)
	}
}

// Core wire §3 and §5: abandoning an unfinished spawn forces it and writes one
// operation-scope outbox row in the same commit. The manager consumes the row
// naming its obligation and the open successor hold, proves cleanup, reports
// it, and only then releases that hold.
func TestP3BAbandonForcesTheSpawnAndTheManagerHandsOverCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping P3b core/manager conformance in short mode")
	}
	room := newP3BRoom(t, "p3b-abandon", `{"version":1,"methods":{"turn/start":["durable_working"]}}`)
	spawn, commandID, _ := room.inFlightSpawn(t, "p3b-abandon-spawn")
	command := room.commandByOperation(t, "worker.spawn")
	revision, _ := numberAsInt64(command["revision"])
	status, admitted := room.api.requestHeaders(http.MethodPost, "/v1/service-commands/"+commandID+":abandon",
		map[string]any{"expected_revision": revision, "confirm": true}, room.operator, map[string]string{"Idempotency-Key": "p3b-abandon"})
	abandon, _ := admitted["abandon"].(map[string]any)
	controlID, _ := abandon["control_id"].(string)
	if status != http.StatusOK || abandon["outcome"] != "forced" || controlID == "" {
		t.Fatalf("abandon = %d %#v", status, admitted)
	}
	forced := waitServiceCommandState(t, room.api, room.operator, commandID, "forced")
	if forced["state"] != "forced" {
		t.Fatalf("spawn after abandon = %#v", forced)
	}
	select {
	case <-spawn:
	case <-time.After(30 * time.Second):
		t.Fatal("the abandoned spawn's caller never returned")
	}
	room.waitCore(t, "the abandon control consumed", `SELECT consumed_at_us IS NOT NULL FROM service_command_abandon_controls WHERE control_id=?`, controlID)
	database := room.coreDatabase(t)
	var obligation, hold string
	var obligationRevision int64
	if err := database.QueryRow(`SELECT obligation_id,obligation_revision,hold_id FROM service_control_handovers WHERE control_id=?`, controlID).
		Scan(&obligation, &obligationRevision, &hold); err != nil {
		t.Fatal(err)
	}
	if obligation != controlID || obligationRevision != 1 || hold != "ctl:"+controlID {
		t.Fatalf("handover = %s/%d %s", obligation, obligationRevision, hold)
	}
	var state string
	if err := database.QueryRow(`SELECT state FROM plugin_service_commands WHERE command_id=?`, commandID).Scan(&state); err != nil || state != "forced" {
		t.Fatalf("abandoned command state=%q err=%v", state, err)
	}
	room.waitCore(t, "the abandon cleanup result applied", `SELECT count(*)=1 FROM service_control_results WHERE control_id=? AND revision=1 AND kind='abandon' AND outcome='cleaned'`, controlID)
	var application, outcome, resource, resourceID, action, disposition string
	if err := database.QueryRow(`SELECT l.application,r.outcome,
 json_extract(r.result_json,'$.links[0].resource'),json_extract(r.result_json,'$.links[0].resource_id'),
 json_extract(r.result_json,'$.links[0].action'),json_extract(r.result_json,'$.links[0].disposition')
FROM service_control_report_ledger l
JOIN service_control_results r ON r.control_id=l.control_id AND r.revision=l.revision
WHERE l.control_id=? AND l.revision=1`, controlID).
		Scan(&application, &outcome, &resource, &resourceID, &action, &disposition); err != nil {
		t.Fatal(err)
	}
	if application != "applied" || outcome != "cleaned" || resource != "creator" || !strings.HasPrefix(resourceID, "res_") || action != "settle" || disposition != "satisfied" {
		t.Fatalf("cleanup result = application=%q outcome=%q link=%s/%s/%s/%s", application, outcome, resource, resourceID, action, disposition)
	}
	room.waitCore(t, "the abandon's exact hold released", `SELECT released_at_us IS NOT NULL FROM service_work_holds WHERE service_id=? AND hold_id=?`, room.serviceID, hold)
	room.waitCore(t, "no open work hold", `SELECT count(*)=0 FROM service_work_holds WHERE service_id=? AND released_at_us IS NULL`, room.serviceID)
}

// Core wire §4 (recovery creator): after a server crash the manager recovers a
// running worker on its own. Its recovery journal registers as its own effect
// creator before any effect, confirms and claims with that authority, and
// reports its outcome on the recovery finalizer; the reservation hold ends
// with it. It never borrows the spawn's authority.
func TestP3BAutomaticRecoveryRegistersAndReportsItsOwnAuthority(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping P3b core/manager conformance in short mode")
	}
	room := newP3BRoom(t, "p3b-recovery", "")
	spawned := serviceResultDocument(t, serviceCommandDocument(t, room.invoke(t, "worker.spawn", `{"harness_id":"codex","profile_id":"default"}`, "p3b-recovery-spawn")))
	bindingID, _ := spawned["binding_id"].(string)
	if bindingID == "" {
		t.Fatalf("spawn result = %#v", spawned)
	}
	status := decodeObject(t, room.harness.run(t, room.project, "server", "status", "--json"))
	pidNumber, _ := status["pid"].(json.Number)
	pid, err := pidNumber.Int64()
	if err != nil || pid <= 1 {
		t.Fatalf("runtime status = %#v", status)
	}
	process, err := os.FindProcess(int(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer process.Release()
	if err = process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProcessExit(t, process)
	room.harness.run(t, room.project, "server", "up", "-d")
	restarted := room.harness.api(t, room.project)
	waitServiceAvailability(t, restarted, restarted.operator(), room.serviceID, "ready")
	waitManagedBindingReady(t, room.harness, room.project, room.serviceID, bindingID, "p3b-recovery-inspect")

	room.waitCore(t, "the recovery authority succeeded", `SELECT count(*)>=1 FROM managed_recovery_authorities WHERE service_id=? AND state='succeeded'`, room.serviceID)
	database := room.coreDatabase(t)
	var commandID string
	var epoch int64
	var origin string
	if err := database.QueryRow(`SELECT command_id,epoch FROM managed_recovery_authorities WHERE service_id=? AND state='succeeded' ORDER BY command_id LIMIT 1`, room.serviceID).Scan(&commandID, &epoch); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(commandID, "cmd_manager_recovery_") || epoch != 1 {
		t.Fatalf("recovery authority = %s epoch %d", commandID, epoch)
	}
	var application string
	if err := database.QueryRow(`SELECT application FROM recovery_authority_report_ledger WHERE service_id=? AND command_id=?`, room.serviceID, commandID).Scan(&application); err != nil || application != "applied" {
		t.Fatalf("recovery report application=%q err=%v", application, err)
	}
	// The owner the recovery claimed carries the recovery's authority, not the
	// spawn's.
	if err := database.QueryRow(`SELECT authority_command_id FROM agent_control_owners WHERE owner_binding_id=?`, bindingID).Scan(&origin); err != nil || origin != commandID {
		t.Fatalf("owner authority = %q err=%v, want %s", origin, err, commandID)
	}
	room.waitCore(t, "the recovery reservation hold released", `SELECT released_at_us IS NOT NULL FROM service_work_holds WHERE service_id=? AND hold_id=?`, room.serviceID, "res:"+commandID)
}
