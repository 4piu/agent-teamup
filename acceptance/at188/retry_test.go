//go:build acceptance && linux

package at188

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Existing model-free conformance native host supports fail_server_overloaded;
// no real model, credentials or provider endpoint participates in this rig.
type retryRig struct {
	r                        *room
	member, binding, service string
	serial                   int
}

func startRetryRig(t *testing.T, min, max int64, recoveryOnboarding int) *retryRig {
	r := newRoom(t)
	// Tool IPC only: the manager creates lifecycle/driver Unix sockets below
	// TMPDIR. The long evidence root cannot fit their unchanged 100-byte bound.
	ipc, e := os.MkdirTemp("/tmp", "a188-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		// Registered before manager cleanup, so disable/close runs first (LIFO).
		// Stop any surviving owned server before removing only our IPC directory.
		_, _ = r.run("server", "down", "--force")
		if e := os.RemoveAll(ipc); e != nil {
			t.Errorf("remove owned tool IPC directory: %v", e)
		}
	})
	info, e := os.Stat(ipc)
	if e != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("FIXTURE: tool IPC directory must be private: %v, %v", info, e)
	}
	// os.MkdirTemp's decimal uint32 suffix is at most 10 bytes; both socket
	// names carry 32 hex bytes. Check the exact lifecycle and driver prefixes.
	for _, prefix := range []string{"lifecycle-", "codex-driver-"} {
		prospective := filepath.Join(ipc, "tu-sm-codex."+strings.Repeat("9", 10), prefix+strings.Repeat("f", 32)+".sock")
		if len(prospective) > 100 {
			t.Fatalf("FIXTURE: generated %s socket cannot fit unchanged 100-byte bound: %d", prefix, len(prospective))
		}
		t.Logf("tool IPC socket capacity: prefix=%s maximum_path_bytes=%d limit=100", prefix, len(prospective))
	}
	var env []string
	for _, entry := range r.env {
		if !strings.HasPrefix(entry, "TMPDIR=") {
			env = append(env, entry)
		}
	}
	r.env = append(env, "TMPDIR="+ipc)
	r.set(map[string]any{"wake_retry_min_ms": min, "wake_retry_max_ms": max})
	home, bundle, bin := filepath.Join(r.root, "native-home"), filepath.Join(r.root, "manager-bundle"), filepath.Join(r.root, "native-bin")
	for _, d := range []string{home, bundle, bin} {
		if e := os.Mkdir(d, 0700); e != nil {
			t.Fatal(e)
		}
	}
	for name, key := range map[string]string{"codex": "AT188_CODEX_FIXTURE_BINARY", "teamup": "AT188_MANAGER_BINARY"} {
		if e := os.Symlink(requiredBuild(t, key), filepath.Join(bin, name)); e != nil {
			t.Fatal(e)
		}
	}
	r.env = append(r.env, "CODEX_HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"))
	methods := []string{"complete"}
	for i := 0; i < 16; i++ {
		methods = append(methods, "fail_server_overloaded")
	}
	if recoveryOnboarding < 2 || recoveryOnboarding >= len(methods) {
		t.Fatal("FIXTURE: invalid recovery-onboarding occurrence")
	}
	methods[recoveryOnboarding-1] = "complete"
	scenario, _ := json.Marshal(map[string]any{"version": 1, "methods": map[string]any{"turn/start": methods}})
	writeFixture(t, filepath.Join(home, "scenario.json"), scenario, 0600)
	r.restart()
	data, e := os.ReadFile(requiredBuild(t, "AT188_SESSION_MANAGER_BINARY"))
	if e != nil {
		t.Fatal(e)
	}
	writeFixture(t, filepath.Join(bundle, "teamup-session-manager"), data, 0700)
	source, e := exec.Command("go", "env", "GOMOD").Output()
	if e != nil {
		t.Fatal(e)
	}
	sourceRoot := filepath.Dir(strings.TrimSpace(string(source)))
	data, e = os.ReadFile(filepath.Join(sourceRoot, "plugins/session-manager/manifest.json"))
	if e != nil {
		t.Fatal(e)
	}
	writeFixture(t, filepath.Join(bundle, "manifest.json"), data, 0600)
	writeFixture(t, filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), []byte("Controlled native-host acceptance bundle.\n"), 0600)
	cmd := exec.Command(requiredBuild(t, "AT188_MANAGER_BINARY"), "install", bundle)
	cmd.Dir = r.path
	cmd.Env = r.env
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("fixture bundle install: %v %s", e, out)
	}
	config := map[string]any{"format_version": 1, "profiles": map[string]any{"default": map[string]any{"adapter": "codex-app-server", "supported_version": "0.153.4", "codex_binary": filepath.Join(bin, "codex"), "teamup_binary": r.executable(), "model": "fixture-model", "reasoning_effort": "low", "sandbox": "danger-full-access", "approval_policy": "never"}}}
	data, _ = json.Marshal(config)
	writeFixture(t, filepath.Join(r.path, ".teamup/plugin-config/teamup.session-manager/active/session-manager.json"), data, 0600)
	r.must("plugin", "enable", "teamup.session-manager", "--json")
	rig := &retryRig{r: r}
	rig.ready()
	t.Cleanup(func() {
		if out, e := r.run("plugin", "disable", "teamup.session-manager", "--yes", "--json"); e != nil {
			t.Errorf("owned manager cleanup: %v %s", e, out)
		}
	})
	result := rig.invoke("worker.spawn", map[string]any{"harness_id": "codex", "profile_id": "default"})
	rig.member, _ = result["member_id"].(string)
	rig.binding, _ = result["binding_id"].(string)
	if rig.member == "" || rig.binding == "" {
		t.Fatalf("fixture managed spawn omitted binding/member: %v", result)
	}
	r.awaitActivity(rig.member, "idle")
	return rig
}
func (g *retryRig) ready() {
	g.r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var s struct {
			Plugin struct {
				ServiceID    string `json:"service_id"`
				Availability string `json:"service_availability"`
			}
		}
		decode(g.r.t, g.r.must("plugin", "status", "teamup.session-manager", "--json"), &s)
		if s.Plugin.ServiceID != "" {
			handle := g.r.operator()
			wire := g.r.api("GET", "/v1/services/"+s.Plugin.ServiceID, nil, handle)
			service, _ := wire["service"].(map[string]any)
			if service["availability"] == "ready" {
				g.service = s.Plugin.ServiceID
				return
			}
		}
		if time.Now().After(deadline) {
			g.r.t.Fatal("fixture manager not ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
func (g *retryRig) invoke(method string, args map[string]any) map[string]any {
	g.r.t.Helper()
	g.serial++
	body, _ := json.Marshal(args)
	out := g.r.must("service", "invoke", g.service, method, "--input", string(body), "--idempotency-key", fmt.Sprintf("at188-retry-%d", g.serial), "--yes", "--json")
	var v struct {
		Command struct {
			State  string
			Result map[string]any
		}
	}
	decode(g.r.t, out, &v)
	if v.Command.State != "succeeded" {
		g.r.t.Fatalf("fixture service invocation did not succeed: %s", out)
	}
	return v.Command.Result
}

type retryObservation struct {
	Observed time.Time
	Retry    time.Time
	Delay    time.Duration
}

func (g *retryRig) waitFailure(after time.Time) retryObservation {
	g.r.t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	for {
		var page struct {
			Members []struct {
				ID       string
				Activity *struct {
					Status     string
					Historical bool
					Observed   *time.Time `json:"observed_at"`
					Reason     *struct {
						Code  string
						Retry *time.Time `json:"retry_at"`
					}
				}
			}
		}
		decode(g.r.t, g.r.must("chat", "members", "--json"), &page)
		for _, m := range page.Members {
			if m.ID == g.member && m.Activity != nil && m.Activity.Status == "unavailable" && !m.Activity.Historical && m.Activity.Observed != nil && m.Activity.Observed.After(after) && m.Activity.Reason != nil && m.Activity.Reason.Code == "turn_failed.temporary" && m.Activity.Reason.Retry != nil {
				return retryObservation{*m.Activity.Observed, *m.Activity.Reason.Retry, m.Activity.Reason.Retry.Sub(*m.Activity.Observed)}
			}
		}
		if time.Now().After(deadline) {
			g.r.t.Fatal("fixture controlled failed turn did not publish a new temporary failure/retry time")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (g *retryRig) assertRecoveryOnboardingThenFailedWake() {
	g.r.t.Helper()
	data, err := os.ReadFile(filepath.Join(g.r.root, "native-home", "ledger.ndjson"))
	if err != nil {
		g.r.t.Fatal(err)
	}
	resumed, completed := false, false
	var onboarding, wake string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event struct {
			Kind, Status string
			TurnID       string `json:"turn_id"`
			Correlation  string `json:"correlation_id"`
		}
		decode(g.r.t, line, &event)
		if event.Kind == "thread_resumed" {
			resumed = true
		}
		if !resumed {
			continue
		}
		if event.Kind == "turn_durable" {
			if strings.HasPrefix(event.Correlation, "teamup-onboarding:") {
				onboarding = event.TurnID
			} else if completed {
				wake = event.TurnID
			}
		}
		if event.Kind == "turn_completed" && event.TurnID == onboarding && event.Status == "completed" {
			completed = true
		}
		if completed && wake != "" && event.Kind == "turn_completed" && event.TurnID == wake && event.Status == "failed" {
			g.r.t.Log("real native ledger: resumed thread, completed recovery onboarding, then failed intended wake")
			return
		}
	}
	g.r.t.Fatal("FIXTURE: native ledger lacks completed recovery onboarding followed by intended failed wake")
}

func TestWakeRetryMinimumIgnoresSavedEditThenUsesRestartedSnapshot(t *testing.T) {
	g := startRetryRig(t, 10000, 60000, 3)
	g.r.set(map[string]any{"wake_retry_min_ms": 20000})
	g.r.send(g.member, "AT188 controlled failed turn", "urgent")
	old := g.waitFailure(time.Time{})
	if old.Delay != 10*time.Second {
		t.Fatalf("pending wake retry minimum applied before restart: %s", old.Delay)
	}
	g.r.restart()
	g.ready()
	g.r.awaitActivity(g.member, "idle")
	// The old in-process retry episode does not survive a connector restart.
	// After recovery onboarding, explicitly create the intended fresh failed
	// turn through the public service command, not an assumed replayed wake.
	g.invoke("worker.message", map[string]any{"binding_id": g.binding, "text": "AT188 minimum after restart", "idempotency_key": "at188-minimum-after-restart-1"})
	newer := g.waitFailure(old.Observed)
	g.assertRecoveryOnboardingThenFailedWake()
	if newer.Delay != 20*time.Second {
		t.Fatalf("restarted connector ignored new wake retry minimum: %s", newer.Delay)
	}
}

func TestWakeRetryMaximumIgnoresSavedEditThenUsesRestartedSnapshot(t *testing.T) {
	g := startRetryRig(t, 60000, 60000, 4)
	g.r.set(map[string]any{"wake_retry_max_ms": 120000})
	g.r.send(g.member, "AT188 first controlled failure", "urgent")
	first := g.waitFailure(time.Time{})
	if first.Delay != time.Minute {
		t.Fatalf("fixture first delay: %s", first.Delay)
	}
	// A public direct worker input starts another controlled failed turn without
	// sleeping through a minute-long retry. Only the native endpoint is fake.
	g.invoke("worker.message", map[string]any{"binding_id": g.binding, "text": "AT188 second controlled failure", "idempotency_key": "at188-manual-failure-2"})
	second := g.waitFailure(first.Observed)
	if second.Delay != time.Minute {
		t.Fatalf("pending maximum applied to second failed turn before restart: %s", second.Delay)
	}
	g.r.restart()
	g.ready()
	g.r.awaitActivity(g.member, "idle")
	g.invoke("worker.message", map[string]any{"binding_id": g.binding, "text": "AT188 first maximum failure after restart", "idempotency_key": "at188-maximum-after-restart-1"})
	reset := g.waitFailure(second.Observed)
	g.assertRecoveryOnboardingThenFailedWake()
	if reset.Delay != time.Minute {
		t.Fatalf("new generation did not reset its failure ordinal: %s", reset.Delay)
	}
	g.invoke("worker.message", map[string]any{"binding_id": g.binding, "text": "AT188 failure after restart", "idempotency_key": "at188-manual-failure-3"})
	newer := g.waitFailure(reset.Observed)
	if newer.Delay != 2*time.Minute {
		t.Fatalf("new generation did not use restarted retry maximum: %s", newer.Delay)
	}
}
