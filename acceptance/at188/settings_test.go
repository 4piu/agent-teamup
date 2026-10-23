//go:build acceptance

package at188

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These are frozen field names, not values read from product defaults at test time.
var roomFields = strings.Fields(`watch_inline_observation_ms watch_decision_deadline_ms jobs_running_per_owner jobs_running_per_room notice_budget_per_owner job_retention_hours recovery_backoff_min_ms recovery_backoff_max_ms wake_retry_min_ms wake_retry_max_ms operation_queue_capacity idle_timeout_ms max_message_bytes max_tool_result_bytes max_attachment_bytes max_message_attachments excerpt_bytes normal_delay_ms low_delay_ms amend_ms max_amendments service_change_rate_per_s service_change_burst event_batch_window_ms`)

func requiredBuild(t *testing.T, key string) string {
	t.Helper()
	p := os.Getenv(key)
	if !filepath.IsAbs(p) {
		t.Fatalf("%s must name an exact absolute build", key)
	}
	if _, e := os.Stat(p); e != nil {
		t.Fatal(e)
	}
	return p
}
func writeFixture(t *testing.T, p string, b []byte, mode os.FileMode) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, b, mode); e != nil {
		t.Fatal(e)
	}
}
func (r *room) configPath() string { return filepath.Join(r.path, ".teamup/config.json") }
func (r *room) config() map[string]any {
	r.t.Helper()
	b, e := os.ReadFile(r.configPath())
	if e != nil {
		r.t.Fatal(e)
	}
	var v map[string]any
	decode(r.t, string(b), &v)
	return v
}
func (r *room) set(changes map[string]any) {
	r.t.Helper()
	v := r.config()
	for k, x := range changes {
		v[k] = x
	}
	b, e := json.Marshal(v)
	if e != nil {
		r.t.Fatal(e)
	}
	writeFixture(r.t, r.configPath(), b, 0600)
}
func (r *room) restart() { r.t.Helper(); r.must("server", "down"); r.must("server", "up", "-d") }
func containsAll(t *testing.T, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Fatalf("missing %q in %s", p, s)
		}
	}
}
func (r *room) awaitActivity(member, want string) {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var p struct {
			Members []struct {
				ID, Presence string
				Activity     *struct {
					Status     string
					Historical bool
				}
			}
		}
		decode(r.t, r.must("chat", "members", "--json"), &p)
		for _, m := range p.Members {
			if m.ID == member && m.Presence == "online" && m.Activity != nil && m.Activity.Status == want && !m.Activity.Historical {
				return
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("member did not become %s", want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type effective struct {
	Revision string
	Values   map[string]int64
}
type saved struct {
	State      string
	Revision   *string
	RoomValues map[string]int64 `json:"room_values"`
	Lifecycle  map[string]any
	Error      *string
}
type inspection struct {
	Server        string
	Effective     *effective
	Saved         saved
	RestartNeeded *bool `json:"restart_needed"`
}

func digest(v map[string]int64) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func checkValues(t *testing.T, v map[string]int64, rev string) {
	t.Helper()
	if len(v) != 24 {
		t.Fatalf("expected exactly 24 room fields: %v", v)
	}
	for _, k := range roomFields {
		if _, ok := v[k]; !ok {
			t.Fatalf("missing room field %s", k)
		}
	}
	if rev != digest(v) {
		t.Fatalf("revision does not hash exact room values: %s != %s", rev, digest(v))
	}
}
func (r *room) inspect() inspection {
	r.t.Helper()
	var s inspection
	decode(r.t, r.must("settings", "--json"), &s)
	if s.Effective != nil {
		checkValues(r.t, s.Effective.Values, s.Effective.Revision)
	}
	if s.Saved.Revision != nil {
		checkValues(r.t, s.Saved.RoomValues, *s.Saved.Revision)
	}
	return s
}

type caller func(string, map[string]any) string

func (r *room) codex() caller {
	t := r.t
	const id = "18800001-0000-4000-8000-000000000001"
	home := filepath.Join(r.root, "codex")
	roll := filepath.Join(home, "sessions/2026/10/23/rollout-2026-10-23T00-00-00-"+id+".jsonl")
	writeFixture(t, roll, []byte(fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"source\":\"exec\"}}\n", id)), 0600)
	fake := filepath.Join(r.root, "native-codex")
	writeFixture(t, fake, []byte("#!/bin/sh\nprintf 'Queued message controlled-%s for thread %s.\\n' \"$$\" \"$3\"\n"), 0700)
	roomID, _ := r.status()
	cmd := exec.Command(r.executable(), "connector", "codex", "mcp", "--codex-bin", fake, "--expected-room-id", roomID)
	cmd.Dir = r.path
	cmd.Env = append(append([]string{}, r.env...), "CODEX_HOME="+home)
	log, e := os.Create(filepath.Join(r.root, "codex.stderr"))
	if e != nil {
		t.Fatal(e)
	}
	cmd.Stderr = log
	t.Cleanup(func() { _ = log.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, e := mcp.NewClient(&mcp.Implementation{Name: "at188-native-host", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	call := func(name string, args map[string]any) string {
		t.Helper()
		ctx, c := context.WithTimeout(context.Background(), 20*time.Second)
		defer c()
		v, e := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": id}, Arguments: args})
		if e != nil {
			t.Fatal(e)
		}
		var parts []string
		for _, p := range v.Content {
			if p, ok := p.(*mcp.TextContent); ok {
				parts = append(parts, p.Text)
			}
		}
		text := strings.Join(parts, "\n")
		if v.IsError {
			t.Fatalf("tool %s: %s", name, text)
		}
		return text
	}
	call("attach", map[string]any{"native_subject": id, "source": "startup"})
	containsAll(t, call("join", map[string]any{"idempotency_key": "at188-codex"}), "joined_ready")
	call("status", map[string]any{})
	return call
}
func (r *room) connector(route string) caller {
	r.t.Helper()
	switch route {
	case "claude":
		h := r.join("18800002-0000-4000-8000-000000000002", true)
		return func(name string, args map[string]any) string {
			copy := make(map[string]any, len(args)+1)
			for k, v := range args {
				copy[k] = v
			}
			copy["session_id"] = h.id
			return h.call(name, copy)
		}
	case "codex":
		return r.codex()
	default:
		id := "ses_1880123456789abcdefghijkl"
		if route == "copilot" {
			id = "18800003-0000-4000-8000-000000000003"
		}
		h := r.startWrapper(route, id)
		containsAll(r.t, h.request("join", map[string]any{"idempotency_key": "at188-wrapper"}), "joined_ready")
		h.request("status", map[string]any{})
		return h.request
	}
}
func (r *room) onlyMember() string {
	r.t.Helper()
	var p struct{ Members []struct{ ID, Kind string } }
	decode(r.t, r.must("chat", "members", "--json"), &p)
	var ids []string
	for _, m := range p.Members {
		if m.Kind == "agent" {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) != 1 {
		r.t.Fatalf("expected one agent, got %v", ids)
	}
	return ids[0]
}

// First fail-before target: proves a real, already-existing connector changes
// behavior on saved-file edits, rather than merely proving a CLI is absent.
func TestExistingConnectorKeepsEffectiveBudgetUntilRestart(t *testing.T) {
	for _, route := range []string{"claude", "codex", "opencode", "copilot"} {
		t.Run(route, func(t *testing.T) {
			r := newRoom(t)
			call := r.connector(route)
			member := r.onlyMember()
			var ids []string
			for i := 0; i < 30; i++ {
				ids = append(ids, r.send(member, fmt.Sprintf("AT188_DURABLE_%02d_%s", i, strings.Repeat("x", 700)), "low"))
				time.Sleep(time.Second) // Keep deterministic seeding below ordinary create admission limits.
			}
			before := call("inbox", map[string]any{"limit": 100, "after_sequence": 0})
			if len(before) <= 8192 {
				t.Fatalf("FIXTURE: inbox must exceed proposed saved budget before edit; got %d bytes: %s", len(before), before)
			}
			t.Logf("real %s connector baseline rendered %d bytes; durable items=%d", route, len(before), len(ids))
			r.set(map[string]any{"max_tool_result_bytes": 8192})
			after := call("inbox", map[string]any{"limit": 100, "after_sequence": 0})
			if len(after) <= 8192 {
				t.Fatalf("SAVED_SETTING_APPLIED_EARLY: same running %s connector shrank from %d to %d bytes before server restart; effective budget must remain 65536", route, len(before), len(after))
			}
			r.restart()
			afterRestart := call("inbox", map[string]any{"limit": 100, "after_sequence": 0})
			if len(afterRestart) > 8192 {
				t.Fatalf("new generation did not apply budget: %d", len(afterRestart))
			}
			// Durable admissions and acknowledgments survive a lower rendering budget.
			for _, id := range ids {
				if state := r.state(id, member); state.State == "acknowledged" {
					t.Fatalf("restart acknowledged %s", id)
				}
			}
			call("acknowledge", map[string]any{"ids": ids})
			for _, id := range ids {
				if s := r.state(id, member); s.State != "acknowledged" {
					t.Fatalf("durable acknowledgment missing: %+v", s)
				}
			}
		})
	}
}

func TestInspectionCarriesAllFieldsWithoutApplyingSavedEdits(t *testing.T) {
	r := newRoom(t)
	initial := r.inspect()
	if initial.Server != "running" || initial.Effective == nil || initial.RestartNeeded == nil || *initial.RestartNeeded {
		t.Fatalf("initial state: %+v", initial)
	}
	original := r.config()
	for _, key := range roomFields {
		t.Run(key, func(t *testing.T) {
			child := *r
			child.t = t
			v := initial.Effective.Values[key] + 1
			child.set(map[string]any{key: v})
			s := child.inspect()
			if !reflect.DeepEqual(s.Effective, initial.Effective) || s.Saved.RoomValues[key] != v || s.RestartNeeded == nil || !*s.RestartNeeded {
				t.Fatalf("saved/effective disagreement for %s: %+v", key, s)
			}
			child.set(original)
		})
	}
	r.set(map[string]any{"excerpt_bytes": 128, "max_tool_result_bytes": 32768})
	pending := r.inspect()
	r.restart()
	applied := r.inspect()
	if applied.Effective.Revision != *pending.Saved.Revision || applied.RestartNeeded == nil || *applied.RestartNeeded {
		t.Fatalf("restart did not apply complete snapshot: %+v", applied)
	}
}

func TestDurableAdmissionAndLimitsAcrossRestart(t *testing.T) {
	r := newRoom(t)
	r.set(map[string]any{"max_message_bytes": 4096})
	r.restart()
	call := r.connector("claude")
	member := r.onlyMember()
	handle := r.operator()
	oldLimits := r.api("GET", "/v1/project/limits", nil, handle)
	if len(oldLimits) != 3 || oldLimits["max_message_bytes"] != float64(4096) {
		t.Fatalf("limits shape/values: %v", oldLimits)
	}
	body := "AT188_ADMITTED_BEFORE_RESTART_" + strings.Repeat("z", 1900)
	first := r.send(member, body, "low")
	r.set(map[string]any{"max_message_bytes": 1024, "max_attachment_bytes": 4096, "max_message_attachments": 2, "max_tool_result_bytes": 8192})
	if !reflect.DeepEqual(oldLimits, r.api("GET", "/v1/project/limits", nil, handle)) {
		t.Fatal("saved limit edits applied early")
	}
	second := r.send(member, body, "low")
	r.restart()
	handle = r.operator()
	newLimits := r.api("GET", "/v1/project/limits", nil, handle)
	if len(newLimits) != 3 || newLimits["max_message_bytes"] != float64(1024) || newLimits["max_attachment_bytes"] != float64(4096) || newLimits["max_message_attachments"] != float64(2) {
		t.Fatalf("new limits not applied together: %v", newLimits)
	}
	if out, e := r.run("chat", "send", "--channel", r.channel(), "--to", member, "--text", body, "--priority", "low", "--json"); e == nil || strings.TrimSpace(out) == "" {
		t.Fatalf("new admission did not visibly reject large body: %v %s", e, out)
	}
	page := call("inbox", map[string]any{"limit": 100, "after_sequence": 0})
	containsAll(t, page, first, second, "AT188_ADMITTED_BEFORE_RESTART_")
	if len(page) > 8192 {
		t.Fatalf("durable work ignored new rendering budget: %d", len(page))
	}
	call("acknowledge", map[string]any{"ids": []string{first, second}})
	for _, id := range []string{first, second} {
		if s := r.state(id, member); s.State != "acknowledged" {
			t.Fatalf("durable item could not be acknowledged after lower admission bound: %+v", s)
		}
	}
}

func TestReadDuringRestartHasSafeGenerationOutcome(t *testing.T) {
	r := newRoom(t)
	h := r.join("18800004-0000-4000-8000-000000000004", true)
	for i := 0; i < 30; i++ {
		r.send(h.member, fmt.Sprintf("AT188_RETRY_%02d_%s", i, strings.Repeat("r", 700)), "low")
		time.Sleep(time.Second)
	}
	before := h.inbox()
	if len(before) <= 8192 {
		t.Fatalf("FIXTURE: need an old-generation page above new budget; got %d", len(before))
	}
	r.set(map[string]any{"max_tool_result_bytes": 8192})
	var status struct{ PID int }
	decode(t, r.must("server", "status", "--json"), &status)
	if status.PID <= 1 {
		t.Fatalf("FIXTURE: missing server PID: %+v", status)
	}
	if e := syscall.Kill(status.PID, syscall.SIGSTOP); e != nil {
		t.Fatal(e)
	}
	resumeNeeded := true
	defer func() {
		if resumeNeeded {
			_ = syscall.Kill(status.PID, syscall.SIGCONT)
		}
	}()
	type outcome struct {
		result *mcp.CallToolResult
		err    error
	}
	finished := make(chan outcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		result, e := h.session.CallTool(ctx, &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{"session_id": h.id, "limit": 100, "after_sequence": 0}})
		finished <- outcome{result, e}
	}()
	time.Sleep(250 * time.Millisecond) // old server cannot serve the queued request while stopped
	if e := syscall.Kill(status.PID, syscall.SIGKILL); e != nil {
		t.Fatal(e)
	}
	resumeNeeded = false
	r.must("server", "up", "-d")
	select {
	case out := <-finished:
		if out.err == nil && out.result != nil && !out.result.IsError {
			for _, part := range out.result.Content {
				if part, ok := part.(*mcp.TextContent); ok && len(part.Text) > 8192 {
					t.Fatalf("retried operation rendered with old generation budget: %d", len(part.Text))
				}
			}
		} else {
			t.Logf("in-flight read failed visibly under existing transport rules: %v %+v", out.err, out.result)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("in-flight read never resolved after scratch restart")
	}
	after := h.inbox()
	if len(after) > 8192 {
		t.Fatalf("recovered connector returned stale generation budget: %d", len(after))
	}
}

func TestInvalidMissingAndUnreadableSavedFiles(t *testing.T) {
	for _, kind := range []string{"invalid", "unreadable", "missing"} {
		t.Run(kind, func(t *testing.T) {
			r := newRoom(t)
			call := r.connector("claude")
			initial := r.inspect()
			original, e := os.ReadFile(r.configPath())
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { writeFixture(t, r.configPath(), original, 0600) })
			switch kind {
			case "invalid":
				writeFixture(t, r.configPath(), []byte(`{"format_version":1,"max_message_bytes":0}`), 0600)
			case "unreadable":
				if e := os.Chmod(r.configPath(), 0000); e != nil {
					t.Fatal(e)
				}
			case "missing":
				if e := os.Remove(r.configPath()); e != nil {
					t.Fatal(e)
				}
			}
			s := r.inspect()
			if s.Saved.State != kind || !reflect.DeepEqual(initial.Effective, s.Effective) || s.RestartNeeded == nil || !*s.RestartNeeded {
				t.Fatalf("bad saved state affected running state: %+v", s)
			}
			if kind == "missing" {
				if s.Saved.Revision == nil || len(s.Saved.RoomValues) != 24 {
					t.Fatal("missing config must resolve/display defaults")
				}
			} else if s.Saved.Revision != nil || s.Saved.RoomValues != nil || s.Saved.Error == nil {
				t.Fatalf("partially filled invalid snapshot: %+v", s)
			}
			call("inbox", map[string]any{})
			r.must("chat", "channels", "--json")
			r.must("server", "down")
			_, err := r.run("server", "up", "-d")
			if kind == "missing" {
				if err != nil {
					t.Fatalf("missing config start must use defaults: %v", err)
				}
			} else if err == nil {
				t.Fatal("invalid/unreadable config unexpectedly started server")
			}
			writeFixture(t, r.configPath(), original, 0600)
			r.must("server", "up", "-d")
			call("inbox", map[string]any{})
		})
	}
}

func TestConcurrentCLISettersAndLifecycleOwnership(t *testing.T) {
	r := newRoom(t)
	initial := r.inspect()
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, args := range [][]string{{"server", "idle-timeout", "25s"}, {"server", "probe-interval", "500ms"}} {
		args := args
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e := r.run(args...)
			if e == nil && !strings.Contains(out, "Saved.") {
				e = fmt.Errorf("setter response %q", out)
			}
			results <- e
		}()
	}
	wg.Wait()
	close(results)
	for e := range results {
		if e != nil {
			t.Fatal(e)
		}
	}
	cfg := r.config()
	if cfg["idle_timeout_ms"] != float64(25000) || cfg["dormant_probe_interval_ms"] != float64(500) {
		t.Fatalf("concurrent update lost: %v", cfg)
	}
	s := r.inspect()
	if !reflect.DeepEqual(s.Effective, initial.Effective) {
		t.Fatal("setter changed effective room settings")
	}
	for _, args := range [][]string{{"server", "on-demand", "off"}, {"server", "agents-after-restart", "off"}} {
		r.must(args...)
	}
	if r.inspect().Effective.Revision != initial.Effective.Revision {
		t.Fatal("lifecycle fields entered room revision")
	}
	r.must("server", "down")
	stopped := r.inspect()
	if stopped.Server != "not_running" || stopped.Effective != nil || stopped.RestartNeeded != nil {
		t.Fatalf("offline settings fabricated effective state: %+v", stopped)
	}
	r.must("server", "up", "-d")
	if r.inspect().Effective.Values["idle_timeout_ms"] != 25000 {
		t.Fatal("idle setting did not apply at start")
	}
}

func TestUnavailableRunningServerNeverFallsBackToSaved(t *testing.T) {
	r := newRoom(t)
	r.inspect()
	var s struct{ PID int }
	decode(t, r.must("server", "status", "--json"), &s)
	if s.PID <= 1 {
		t.Fatalf("FIXTURE: no server PID: %+v", s)
	}
	if e := syscall.Kill(s.PID, syscall.SIGSTOP); e != nil {
		t.Fatal(e)
	}
	defer syscall.Kill(s.PID, syscall.SIGCONT)
	out, e := r.run("settings", "--json")
	if e == nil {
		t.Fatalf("unreachable server falsely succeeded: %s", out)
	}
	var unknown map[string]any
	decode(t, out, &unknown)
	if unknown["server"] != "unknown" || len(unknown) != 2 || unknown["error"] == nil {
		t.Fatalf("unreachable inspection fell back/filled values: %s", out)
	}
}
