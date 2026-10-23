//go:build acceptance

package at185

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Reuses the tester-owned AT-187 model-free stream-JSON host protocol. The
// actual manager, managed Claude driver, MCP proxy and server remain shipping
// components. This compatibility wake lacks a fresh native idle-start receipt
// and must retain its summary even when public activity currently says idle.
func TestManagedClaudeCompatibilityWakeStaysSummaryWithoutInboxSideEffects(t *testing.T) {
	r := newRoom(t)
	r.retainEvidence = true
	manager := requiredBuild(t, "AT185_MANAGER_BINARY")
	service := requiredBuild(t, "AT185_SESSION_MANAGER_BINARY")
	native, err := nativeHostSources.ReadFile("native_hosts/claude-controlled.py")
	if err != nil {
		t.Fatal(err)
	}
	nativePath := filepath.Join(r.root, "claude-controlled")
	writeFixture(t, nativePath, native, 0700)
	bin := filepath.Join(r.root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(manager, filepath.Join(bin, "teamup")); err != nil {
		t.Fatal(err)
	}
	// Keep the manager's random private control socket paths within100 bytes.
	r.env = append(r.env, "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+r.managedSocketTemp())
	r.must("server", "down")
	r.must("server", "up", "-d")
	bundle := filepath.Join(r.root, "bundle")
	for _, file := range []struct {
		source, target string
		mode           os.FileMode
	}{
		{service, "teamup-session-manager", 0700},
		{filepath.Join(sourceRoot(t), "plugins", "session-manager", "manifest.json"), "manifest.json", 0600},
		{filepath.Join(sourceRoot(t), "plugins", "session-manager", "THIRD_PARTY_NOTICES.txt"), "THIRD_PARTY_NOTICES.txt", 0600},
	} {
		data, err := os.ReadFile(file.source)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(bundle, file.target), data, file.mode)
	}
	install := exec.Command(manager, "install", bundle)
	install.Dir = r.path
	install.Env = r.env
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("scratch managed bundle install: %v\n%s", err, output)
	}
	profile := map[string]any{"adapter": "claude-stream-json", "supported_version": "2.1.278", "claude_binary": nativePath, "teamup_binary": r.executable(), "sandbox": "danger-full-access", "approval_policy": "never"}
	config := map[string]any{"format_version": 1, "managed_claude_launch_gap_ms": 0, "profiles": map[string]any{"default": profile}}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(r.path, ".teamup", "plugin-config", "teamup.session-manager", "active", "session-manager.json"), data, 0600)
	var enabled struct {
		Plugin struct {
			ServiceID string `json:"service_id"`
		}
		StartFailure string `json:"start_failure"`
	}
	decode(t, r.must("plugin", "enable", "teamup.session-manager", "--json"), &enabled)
	if enabled.Plugin.ServiceID == "" || enabled.StartFailure != "" {
		t.Fatalf("managed service enable failed: %+v", enabled)
	}
	t.Cleanup(func() {
		if out, err := r.run("plugin", "disable", "teamup.session-manager", "--yes", "--json"); err != nil {
			t.Errorf("scratch managed cleanup: %v %s", err, out)
		}
	})
	handle := r.operator()
	deadline := time.Now().Add(10 * time.Second)
	for {
		projection := r.api("GET", "/v1/services/"+enabled.Plugin.ServiceID, nil, handle)
		if svc, ok := projection["service"].(map[string]any); ok && svc["availability"] == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scratch managed service never ready: %+v", projection)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var spawned struct {
		Command struct {
			State  string
			Result struct {
				MemberID        string `json:"member_id"`
				ControllerState string `json:"controller_state"`
				AttachmentState string `json:"attachment_state"`
			}
		}
	}
	decode(t, r.must("service", "invoke", enabled.Plugin.ServiceID, "worker.spawn", "--input", `{"harness_id":"claude","profile_id":"default"}`, "--idempotency-key", "at185-managed-claude", "--yes", "--json"), &spawned)
	member := spawned.Command.Result.MemberID
	if spawned.Command.State != "succeeded" || member == "" || spawned.Command.Result.ControllerState != "ready" || spawned.Command.Result.AttachmentState != "online" {
		t.Fatalf("managed Claude did not become ready: %+v", spawned)
	}
	r.awaitActivity(member, "idle")
	ledger := filepath.Join(r.root, "native.ndjson")
	inputs := func() []string {
		t.Helper()
		raw, err := os.ReadFile(ledger)
		if err != nil {
			t.Fatal(err)
		}
		var prompts []string
		for _, line := range strings.Split(string(raw), "\n") {
			var frame struct {
				Kind    string
				Message struct{ Content string }
			}
			if json.Unmarshal([]byte(line), &frame) == nil && frame.Kind == "user_input" {
				prompts = append(prompts, frame.Message.Content)
			}
		}
		return prompts
	}
	initial := len(inputs())
	if initial == 0 {
		t.Fatal("FIXTURE: managed startup produced no recorded native input")
	}
	const body = "AT185_MANAGED_CLAUDE compatibility path must not inject this body"
	id := r.send(member, body, "urgent")
	deadline = time.Now().Add(20 * time.Second)
	for len(inputs()) <= initial {
		if time.Now().After(deadline) {
			t.Fatal("managed compatibility wake never reached real native driver")
		}
		time.Sleep(100 * time.Millisecond)
	}
	prompts := inputs()
	t.Logf("managed Claude compatibility wake (%d UTF-8 bytes): %s", len(prompts[initial]), prompts[initial])
	hintOnly(t, prompts[initial], body)
	if state := r.state(id, member); state.State != "unread" || state.SeenAt != nil {
		t.Fatalf("managed compatibility wake changed seen/ack: %+v", state)
	}
	time.Sleep(2 * time.Second)
	if count := len(inputs()); count != initial+1 {
		t.Fatalf("managed compatibility wake created unexpected extra native inputs: initial=%d final=%d", initial, count)
	}
}
