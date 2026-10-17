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
	// The core shows proved before the manager's separate hold release, so
	// the local control is polled until it is released.
	var inspect map[string]any
	var control map[string]any
	for attempt := 0; time.Now().Before(deadline); attempt++ {
		inspected := decodeObject(t, harness.run(t, project, "service", "invoke", serviceID, "worker.inspect",
			"--input", `{"binding_id":"`+bindingID+`"}`, "--idempotency-key", fmt.Sprintf("managed-removal-inspect-%d", attempt), "--json"))
		inspect = serviceResultDocument(t, serviceCommandDocument(t, inspected))
		removal, _ := inspect["removal"].(map[string]any)
		if controls, _ := removal["controls"].([]any); len(controls) == 1 {
			control, _ = controls[0].(map[string]any)
			if control["state"] == "released" {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if inspect["binding_state"] != "removed" || control["state"] != "released" || control["source"] != "dismissal" || control["pending_reason"] != nil {
		t.Fatalf("inspect after removal=%#v", inspect)
	}
	// The manager's local result keeps its journal projection, while the
	// core stores the generalized P3b cleanup report. Both pin the exact
	// retained conversation, and the core report carries the stopped process
	// as a satisfied link.
	result, _ := control["result"].(map[string]any)
	native, _ := result["native_session"].(map[string]any)
	creators, _ := result["creators"].(map[string]any)
	if result["controller_process"] != "proved" || result["deletion"] != "not_requested" ||
		native["state"] != "retained" || native["subject_namespace"] != "codex" || native["subject_value"] != spawn["native_conversation_id"] ||
		creators["state"] != "resolved" || fmt.Sprint(creators["count"]) != "1" {
		t.Fatalf("manager removal result=%#v (spawned conversation %v)", result, spawn["native_conversation_id"])
	}
	coreControls, _ := cleanup["controls"].([]any)
	if len(coreControls) != 1 {
		t.Fatalf("core cleanup controls=%#v", cleanup)
	}
	coreControl, _ := coreControls[0].(map[string]any)
	coreResult, _ := coreControl["result"].(map[string]any)
	links, _ := coreResult["links"].([]any)
	var retained, stopped bool
	for _, item := range links {
		link, _ := item.(map[string]any)
		switch link["resource"] {
		case "native_session":
			subject, _ := link["subject"].(map[string]any)
			retained = link["action"] == "retain" && link["disposition"] == "satisfied" && link["item_state"] == "retained" &&
				subject["namespace"] == "codex" && subject["value"] == spawn["native_conversation_id"]
		case "process":
			stopped = link["action"] == "stop" && link["disposition"] == "satisfied"
		}
	}
	if coreResult["kind"] != "dismissal" || coreResult["outcome"] != "cleaned" || fmt.Sprint(coreResult["revision"]) != "1" ||
		len(links) != 2 || !retained || !stopped {
		t.Fatalf("core removal result=%#v (spawned conversation %v)", coreResult, spawn["native_conversation_id"])
	}
	// The core's own record shows the control's exact hold released and no
	// open hold left for the manager.
	database, err := sql.Open("sqlite", "file:"+filepath.Join(project, ".teamup", "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var released sql.NullInt64
	if err := database.QueryRow(`SELECT released_at_us FROM service_work_holds WHERE service_id = ? AND hold_id = ?`,
		serviceID, "ctl:"+fmt.Sprint(coreControl["control_id"])).Scan(&released); err != nil || !released.Valid {
		t.Fatalf("control hold released_at=%v err=%v", released, err)
	}
	var open int
	if err := database.QueryRow(`SELECT count(*) FROM service_work_holds WHERE service_id = ? AND released_at_us IS NULL`, serviceID).Scan(&open); err != nil || open != 0 {
		t.Fatalf("open work holds=%d err=%v", open, err)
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
