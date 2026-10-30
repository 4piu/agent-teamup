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

func sourceRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}
func writeFixture(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}
func requiredBuild(t *testing.T, key string) string {
	t.Helper()
	path := os.Getenv(key)
	if !filepath.IsAbs(path) {
		t.Fatalf("%s must name the absolute exact model-free build (see README)", key)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	return path
}
func (r *room) awaitActivity(member, want string) {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var page struct {
			Members []struct {
				ID, Presence string
				Activity     *struct {
					Status     string
					Historical bool
				}
			}
		}
		decode(r.t, r.must("chat", "members", "--json"), &page)
		for _, m := range page.Members {
			if m.ID == member && m.Presence == "online" && m.Activity != nil && m.Activity.Status == want && !m.Activity.Historical {
				r.t.Logf("native activity observed: member=%s status=%s historical=false", member, want)
				return
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("member %s did not become current online %s", member, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type nativeEvent struct {
	Kind  string
	Input []struct{ Text string }
}

func nativeEvents(t *testing.T, path string) []nativeEvent {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var events []nativeEvent
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e nativeEvent
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		events = append(events, e)
	}
	return events
}
func nativeInputs(t *testing.T, path, kind string) []string {
	var inputs []string
	for _, event := range nativeEvents(t, path) {
		if event.Kind != kind {
			continue
		}
		var text []string
		for _, item := range event.Input {
			text = append(text, item.Text)
		}
		inputs = append(inputs, strings.Join(text, "\n"))
	}
	return inputs
}
func awaitNativeInput(t *testing.T, path, kind string, n int) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		inputs := nativeInputs(t, path, kind)
		if len(inputs) >= n {
			t.Logf("native %s #%d: %s", kind, n, inputs[n-1])
			return inputs[n-1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing native %s #%d; ledger=%+v", kind, n, nativeEvents(t, path))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Ratchet integration (P4f F-5, owner 2026-10-30): managed Codex gets no mail
// on redesign after P4f until P6-2a moves it onto the managed link and the
// landing port. Mechanism: wake route removed by P4f before its replacement.
// Nothing restores it here; P6-2a rebuilds this case.
//
// A real session manager owns the real managed connector/driver; only Codex's
// app-server is the existing conformance host. Its ledger records real native
// method arguments. That host deliberately reads mail on wake, so these tests
// do not attribute its reads/seen changes to the feature's background peek.
func TestManagedCodexIdleStartAndBusySteerKeepTheirDistinctPayloads(t *testing.T) {
	r := newRoom(t)
	manager := requiredBuild(t, "AT185_MANAGER_BINARY")
	sessionManager := requiredBuild(t, "AT185_SESSION_MANAGER_BINARY")
	codex := requiredBuild(t, "AT185_CODEX_FIXTURE_BINARY")
	home := filepath.Join(r.root, "codex-home")
	bundle := filepath.Join(r.root, "bundle")
	bin := filepath.Join(r.root, "bin")
	for _, dir := range []string{home, bundle, bin} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"codex": codex, "teamup": manager} {
		if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Private native sockets have a 100-byte path bound.
	r.env = append(r.env, "CODEX_HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+r.managedSocketTemp())
	scenario := `{"version":1,"methods":{"turn/start":["complete","complete","durable_working","complete"],"turn/steer":["complete"]}}`
	writeFixture(t, filepath.Join(home, "scenario.json"), []byte(scenario), 0600)
	// The server launches the manager; restart this fresh scratch server so it
	// inherits only the controlled native executable and disposable native home.
	r.must("server", "down")
	r.must("server", "up", "-d")
	data, err := os.ReadFile(sessionManager)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(bundle, "teamup-session-manager"), data, 0700)
	data, err = os.ReadFile(filepath.Join(sourceRoot(t), "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(bundle, "manifest.json"), data, 0600)
	writeFixture(t, filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), []byte("Model-free test bundle; production manifest and binary.\n"), 0600)
	install := exec.Command(manager, "install", bundle)
	install.Dir = r.path
	install.Env = r.env
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("scratch bundle install: %v\n%s", err, out)
	}
	config := map[string]any{"format_version": 1, "profiles": map[string]any{"default": map[string]any{"adapter": "codex-app-server", "supported_version": "0.153.4", "codex_binary": filepath.Join(bin, "codex"), "teamup_binary": r.executable(), "model": "fixture-model", "reasoning_effort": "low", "sandbox": "danger-full-access", "approval_policy": "never"}}}
	data, err = json.Marshal(config)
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
		t.Fatalf("session manager enable failed: %+v", enabled)
	}
	t.Cleanup(func() {
		out, err := r.run("plugin", "disable", "teamup.session-manager", "--yes", "--json")
		if err != nil {
			t.Errorf("scratch manager cleanup: %v %s", err, out)
		}
	})
	handle := r.operator()
	readyDeadline := time.Now().Add(10 * time.Second)
	for {
		projection := r.api("GET", "/v1/services/"+enabled.Plugin.ServiceID, nil, handle)
		service, ok := projection["service"].(map[string]any)
		if ok && service["availability"] == "ready" {
			break
		}
		if time.Now().After(readyDeadline) {
			t.Fatalf("session manager did not become ready: %+v", projection)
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
	decode(t, r.must("service", "invoke", enabled.Plugin.ServiceID, "worker.spawn", "--input", `{"harness_id":"codex","profile_id":"default"}`, "--idempotency-key", "at185-managed-spawn", "--yes", "--json"), &spawned)
	member := spawned.Command.Result.MemberID
	if spawned.Command.State != "succeeded" || member == "" || spawned.Command.Result.ControllerState != "ready" || spawned.Command.Result.AttachmentState != "online" {
		t.Fatalf("managed spawn did not become ready: %+v", spawned)
	}
	r.awaitActivity(member, "idle")
	ledger := filepath.Join(home, "ledger.ndjson")
	// This conformance host models reading after a wake, rather than obeying
	// onboarding prose. A warmup establishes an ordinary inbox result that
	// presents pending instructions before the content-eligible idle case.
	r.send(member, "AT185 managed setup instruction presentation", "urgent")
	awaitNativeInput(t, ledger, "turn_durable", 2)
	awaitNativeInput(t, ledger, "mailbox_read", 1)
	r.awaitActivity(member, "idle")
	const idleBody = "AT185_MANAGED_IDLE full task café"
	first := r.send(member, idleBody, "urgent")
	started := awaitNativeInput(t, ledger, "turn_durable", 3)
	containsAll(t, started, first, idleBody)
	if len(started) > 8192 {
		t.Fatalf("managed fitting content exceeded bound: %d", len(started))
	}
	r.awaitActivity(member, "busy")
	const normalBody = "AT185_MANAGED_BUSY_NORMAL"
	normal := r.send(member, normalBody, "normal")
	time.Sleep(2 * time.Second)
	if count := len(nativeInputs(t, ledger, "turn_durable")); count != 3 {
		t.Fatalf("busy normal started native turn: %d", count)
	}
	if count := len(nativeInputs(t, ledger, "turn_steered")); count != 0 {
		t.Fatalf("busy normal steered native turn: %d", count)
	}
	const steerBody = "AT185_MANAGED_BUSY_PRIORITY"
	urgent := r.send(member, steerBody, "urgent")
	steered := awaitNativeInput(t, ledger, "turn_steered", 1)
	hintOnly(t, steered, "AT185_", idleBody, normalBody, steerBody)
	resumed := awaitNativeInput(t, ledger, "turn_durable", 4)
	containsAll(t, resumed, normal, normalBody)
	for _, id := range []string{first, normal, urgent} {
		if state := r.state(id, member); state.State != "unread" {
			t.Fatalf("native fixture read unexpectedly acknowledged %s: %+v", id, state)
		}
	}
}
func containsAll(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("wake lacks complete actionable content %q: %s", part, text)
		}
	}
}
func hintOnly(t *testing.T, text string, bodies ...string) {
	t.Helper()
	if !strings.Contains(strings.ToLower(text), "inbox") {
		t.Fatalf("fallback lacks instruction to read inbox: %s", text)
	}
	for _, body := range bodies {
		if strings.Contains(text, body) {
			t.Fatalf("short hint leaked body/excerpt %q: %s", body, text)
		}
	}
}
