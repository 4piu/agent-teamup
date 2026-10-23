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
}
