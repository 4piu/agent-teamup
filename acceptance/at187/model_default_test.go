//go:build acceptance && linux

package at187

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

// This test crosses the real core, store, service manager, connector proxy,
// native argument builder and executable boundary. Only Claude is controlled.
func TestSavedClaudeModelDefaultAfterClear(t *testing.T) {
	testenv.ScrubHostHarness()
	root := os.Getenv("AT187_RUN_ROOT")
	if root == "" || !strings.HasPrefix(root, "/home/foo/teamup-logs/at187/") {
		t.Fatal("AT187_RUN_ROOT must be a fresh directory under the card logs")
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if supplied := os.Getenv("AT187_SOURCE"); supplied != "" {
		source = supplied
	}
	caches, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cachePaths := strings.Fields(string(caches))
	socketTemporary := os.Getenv("AT187_SOCKET_TMPDIR")
	if socketTemporary == "" {
		socketTemporary = filepath.Join(root, "tmp")
	}
	env := append(os.Environ(), "HOME="+filepath.Join(root, "home"), "XDG_CONFIG_HOME="+filepath.Join(root, "config"), "XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_STATE_HOME="+filepath.Join(root, "state"), "XDG_RUNTIME_DIR="+filepath.Join(root, "run"), "TMPDIR="+socketTemporary, "TEAMUP_ENABLE_TEST_COMMANDS=1", "AT187_LEDGER="+filepath.Join(root, "native.ndjson"))
	env = append(env, "GOCACHE="+cachePaths[0], "GOMODCACHE="+cachePaths[1], "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	for _, name := range []string{"home", "run", "tmp", "bundle"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	command := func(dir, binary string, arguments ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, arguments...)
		cmd.Dir = dir
		cmd.Env = env
		data, err := cmd.CombinedOutput()
		t.Logf("%s %q => %v\n%s", binary, arguments, err, data)
		return data, err
	}
	must := func(dir, binary string, arguments ...string) []byte {
		data, err := command(dir, binary, arguments...)
		if err != nil {
			t.Fatalf("fixture command failed: %v", err)
		}
		return data
	}
	build := func(dir, target, output string) {
		if prebuilt := os.Getenv("AT187_BIN_ROOT"); prebuilt != "" {
			relative, err := filepath.Rel(root, output)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(prebuilt, relative))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(output, data, 0700); err != nil {
				t.Fatal(err)
			}
			t.Logf("reused exact baseline binary %s", filepath.Join(prebuilt, relative))
			return
		}
		must(dir, "go", "build", "-o", output, target)
	}
	core := filepath.Join(root, "teamup-core")
	installer := filepath.Join(root, "teamup")
	build(source, "./cmd/teamup-core", core)
	build(source, "./cmd/teamup", installer)
	build(filepath.Join(source, "plugins/session-manager"), "./cmd/teamup-session-manager", filepath.Join(root, "bundle/teamup-session-manager"))
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		data, err := os.ReadFile(filepath.Join(source, "plugins/session-manager", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "bundle", name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	native := filepath.Join(root, "claude-controlled")
	data, err := os.ReadFile("native.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(native, data, 0700); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "room")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	must(root, core, "init", project)
	if localInstaller := os.Getenv("AT187_LOCAL_INSTALLER"); localInstaller != "" {
		must(source, localInstaller, "local", "--project", project, "--binary", core)
	} else {
		must(source, "sh", filepath.Join(source, "scripts/install.sh"), "local", "--project", project, "--binary", core)
	}
	core = filepath.Join(project, ".teamup/bin/teamup-core")
	t.Cleanup(func() {
		_, err := command(project, core, "server", "down", "--force")
		if err != nil {
			t.Errorf("scratch server cleanup: %v", err)
		}
	})
	must(project, core, "server", "up", "-d")
	must(project, installer, "install", filepath.Join(root, "bundle"))
	active := filepath.Join(project, ".teamup/plugin-config/teamup.session-manager/active")
	if err := os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"format_version": 1, "managed_claude_launch_gap_ms": 0, "profiles": map[string]any{"claude": map[string]any{"adapter": "claude-stream-json", "supported_version": "2.1.278", "claude_binary": native, "teamup_binary": core, "sandbox": "danger-full-access", "approval_policy": "never"}}}
	profiles := config["profiles"].(map[string]any)
	for name, pair := range map[string][2]string{"modelonly": {"sonnet", ""}, "effortonly": {"", "low"}, "paired": {"sonnet", "low"}} {
		profiles[name] = map[string]any{"adapter": "claude-stream-json", "supported_version": "2.1.278", "claude_binary": native, "teamup_binary": core, "sandbox": "danger-full-access", "approval_policy": "never", "model": pair[0], "reasoning_effort": pair[1]}
	}
	data, _ = json.Marshal(config)
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	decode := func(data []byte) map[string]any {
		var result map[string]any
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatalf("invalid JSON: %v %s", err, data)
		}
		return result
	}
	enabled := decode(must(project, core, "plugin", "enable", "teamup.session-manager", "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	service, _ := plugin["service_id"].(string)
	if service == "" || enabled["start_failure"] != nil && enabled["start_failure"] != "" {
		t.Fatalf("manager unavailable: %#v", enabled)
	}
	invoke := func(operation string, input map[string]any) map[string]any {
		data, _ := json.Marshal(input)
		output, runErr := command(project, core, "service", "invoke", service, operation, "--input", string(data), "--idempotency-key", fmt.Sprintf("at187-%d", time.Now().UnixNano()), "--yes", "--json")
		result := decode(output)
		cmd, _ := result["command"].(map[string]any)
		if runErr != nil || cmd["state"] != "succeeded" {
			ledger, _ := os.ReadFile(filepath.Join(root, "native.ndjson"))
			t.Fatalf("%s did not succeed: %s; native ledger (proves launches/absence of a new launch):\n%s", operation, output, ledger)
		}
		document, _ := cmd["result"].(map[string]any)
		if document == nil {
			t.Fatalf("no result: %s", output)
		}
		return document
	}
	spawned := invoke("worker.spawn", map[string]any{"harness_id": "claude", "profile_id": "claude"})
	binding, member, oldSession := spawned["binding_id"], spawned["member_id"], spawned["native_conversation_id"]
	if spawned["controller_state"] != "ready" {
		t.Fatalf("default worker not ready: %#v", spawned)
	}
	channels := decode(must(project, core, "chat", "channels", "--json"))
	rows, _ := channels["channels"].([]any)
	if len(rows) == 0 {
		t.Fatal("scratch room has no channel")
	}
	channel, _ := rows[0].(map[string]any)
	const historyMarker = "AT187 retained history before model configure and Clear"
	sent := decode(must(project, core, "chat", "send", "--channel", fmt.Sprint(channel["id"]), "--to", fmt.Sprint(member), "--text", historyMarker, "--json"))
	message, _ := sent["message"].(map[string]any)
	messageID, _ := message["id"].(string)
	if messageID == "" {
		t.Fatalf("history seed missing message identity: %#v", sent)
	}
	assertHistory := func() {
		shown := must(project, core, "chat", "show", messageID, "--json")
		if !strings.Contains(string(shown), historyMarker) || !strings.Contains(string(shown), fmt.Sprint(member)) {
			t.Fatalf("history/member identity lost: %s", shown)
		}
	}
	configured := invoke("worker.configure", map[string]any{"binding_id": binding, "expected_revision": spawned["revision"], "model": "sonnet"})
	requested, _ := configured["requested_settings"].(map[string]any)
	if requested["model"] != "sonnet" || requested["reasoning_effort"] != nil {
		t.Fatalf("saved model-only setting: %#v", configured)
	}
	released := invoke("controller.release", map[string]any{"binding_id": binding, "expected_revision": configured["revision"]})
	cleared := invoke("worker.clear", map[string]any{"binding_id": binding, "expected_revision": released["revision"]})
	fresh := invoke("controller.acquire", map[string]any{"binding_id": binding, "expected_revision": cleared["revision"]})
	if fresh["controller_state"] != "ready" || fresh["member_id"] != member || fresh["native_conversation_id"] == oldSession || fresh["native_conversation_id"] == nil {
		t.Fatalf("fresh start identity/readiness: %#v", fresh)
	}
	requested, _ = fresh["requested_settings"].(map[string]any)
	if requested["model"] != "sonnet" || requested["reasoning_effort"] != nil {
		t.Fatalf("fresh start changed defaults: %#v", fresh)
	}
	ledger, err := os.ReadFile(filepath.Join(root, "native.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	launches, completed := 0, false
	for _, line := range strings.Split(strings.TrimSpace(string(ledger)), "\n") {
		event := decode([]byte(line))
		if event["kind"] == "launch" {
			launches++
			if launches == 2 {
				raw, _ := event["args"].([]any)
				args := make([]string, len(raw))
				for i, v := range raw {
					args[i] = fmt.Sprint(v)
				}
				found := false
				for i, arg := range args {
					if arg == "--effort" || strings.HasPrefix(arg, "--effort=") {
						t.Fatalf("invented effort: %v", args)
					}
					if arg == "--model" && i+1 < len(args) && args[i+1] == "sonnet" {
						found = true
					}
				}
				if !found {
					t.Fatalf("chosen model missing: %v", args)
				}
			}
		}
		if event["kind"] == "turn_completed" && event["session"] == fresh["native_conversation_id"] && event["model"] == "sonnet" && event["effort"] == nil {
			completed = true
		}
	}
	if launches != 2 || !completed {
		t.Fatalf("controlled fresh turn evidence launches=%d completed=%v:\n%s", launches, completed, ledger)
	}
	t.Log("PASS: two actual native launches; new conversation, same member, chosen model, no effort, controlled onboarding turn handled")
	assertHistory()
	countLaunches := func() int {
		data, err := os.ReadFile(filepath.Join(root, "native.ndjson"))
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if decode([]byte(line))["kind"] == "launch" {
				count++
			}
		}
		return count
	}
	expectRefusal := func(operation string, input map[string]any, code string, launches int) {
		encoded, _ := json.Marshal(input)
		output, runErr := command(project, core, "service", "invoke", service, operation, "--input", string(encoded), "--idempotency-key", fmt.Sprintf("at187-refusal-%d", time.Now().UnixNano()), "--yes", "--json")
		envelope := decode(output)
		result, _ := envelope["command"].(map[string]any)
		if runErr == nil || result["terminal_code"] != code || result["state"] != "failed" {
			t.Fatalf("expected honest %s refusal: %s", code, output)
		}
		if countLaunches() != launches {
			t.Fatalf("%s refusal changed launch count: %s", operation, output)
		}
	}
	expectRefusal("worker.configure", map[string]any{"binding_id": binding, "expected_revision": fresh["revision"], "reasoning_effort": "low"}, "unsupported_configuration", 2)
	expectRefusal("worker.configure", map[string]any{"binding_id": binding, "expected_revision": fresh["revision"], "model": "not-in-native-catalog"}, "unsupported_configuration", 2)
	expectRefusal("worker.spawn", map[string]any{"harness_id": "claude", "profile_id": "modelonly"}, "unsupported_configuration", 2)
	expectRefusal("worker.spawn", map[string]any{"harness_id": "claude", "profile_id": "effortonly"}, "unsupported_configuration", 2)
	expectRefusal("controller.release", map[string]any{"binding_id": binding, "expected_revision": spawned["revision"]}, "revision_conflict", 2)
	current := invoke("worker.inspect", map[string]any{"binding_id": binding})
	releasedAgain := invoke("controller.release", map[string]any{"binding_id": binding, "expected_revision": current["revision"]})
	resumed := invoke("controller.acquire", map[string]any{"binding_id": binding, "expected_revision": releasedAgain["revision"]})
	assertSame := func(state map[string]any) {
		requested, _ := state["requested_settings"].(map[string]any)
		if state["controller_state"] != "ready" || state["member_id"] != member || state["native_conversation_id"] != fresh["native_conversation_id"] || requested["model"] != "sonnet" || requested["reasoning_effort"] != nil {
			t.Fatalf("existing conversation/default changed: %#v", state)
		}
	}
	assertSame(resumed)
	assertHistory()
	must(project, core, "server", "down", "--force")
	must(project, core, "server", "up", "-d")
	deadline := time.Now().Add(35 * time.Second)
	managerReady := false
	for time.Now().Before(deadline) {
		status := decode(must(project, core, "plugin", "status", "teamup.session-manager", "--json"))
		plugin, _ := status["plugin"].(map[string]any)
		if plugin["service_availability"] == "ready" {
			if id, ok := plugin["service_id"].(string); ok && id != "" {
				service = id
			}
			managerReady = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !managerReady {
		t.Fatal("real manager did not become available after scratch restart")
	}
	var recovered map[string]any
	for time.Now().Before(deadline) {
		recovered = invoke("worker.inspect", map[string]any{"binding_id": binding})
		if recovered["controller_state"] == "ready" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	assertSame(recovered)
	assertHistory()
	if countLaunches() != 4 {
		t.Fatalf("expected initial/fresh/resume/recovery four launches, got %d", countLaunches())
	}
	ledger, err = os.ReadFile(filepath.Join(root, "native.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	completedTurns := 0
	for _, line := range strings.Split(strings.TrimSpace(string(ledger)), "\n") {
		event := decode([]byte(line))
		if event["kind"] == "turn_completed" && event["session"] == fresh["native_conversation_id"] {
			if event["model"] != "sonnet" || event["effort"] != nil {
				t.Fatalf("resume/recovery invented native defaults: %s", line)
			}
			completedTurns++
		}
	}
	if completedTurns < 3 {
		t.Fatalf("fresh/resumed/recovered conversations did not handle turns: %d", completedTurns)
	}
	lastRelease := invoke("controller.release", map[string]any{"binding_id": binding, "expected_revision": recovered["revision"]})
	if err := os.WriteFile(filepath.Join(root, "exit-next-launch"), []byte("controlled fault"), 0600); err != nil {
		t.Fatal(err)
	}
	expectRefusal("controller.acquire", map[string]any{"binding_id": binding, "expected_revision": lastRelease["revision"]}, "provider_unavailable", 5)
	paired := invoke("worker.spawn", map[string]any{"harness_id": "claude", "profile_id": "paired"})
	pairSettings, _ := paired["requested_settings"].(map[string]any)
	if paired["controller_state"] != "ready" || pairSettings["model"] != "sonnet" || pairSettings["reasoning_effort"] != "low" || countLaunches() != 6 {
		t.Fatalf("explicit supported pair changed: %#v", paired)
	}
	t.Log("PASS: history/member/default persist across Clear, exact-conversation stop/resume and real server restart; reachable settings/stale-revision refusals do not launch; actual launched early exit stays provider failure")
}
