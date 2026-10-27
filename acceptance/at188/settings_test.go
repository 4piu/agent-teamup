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
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// These are frozen field names, not values read from product defaults at test time.
// roomFields is the integer room-value set after P2: the 26 values the base
// carried, minus the nine settings the contract removes (D13).
var roomFields = strings.Fields(`wake_retry_min_ms wake_retry_max_ms idle_timeout_ms max_message_bytes max_tool_result_bytes wake_inbox_bytes max_attachment_bytes max_message_attachments excerpt_bytes normal_delay_ms low_delay_ms amend_ms max_amendments service_change_rate_per_s service_change_burst event_batch_window_ms reply_grace_ms`)

// removedFields are the nine keys P2 D13 removes; none may appear anywhere.
var removedFields = strings.Fields(`watch_inline_observation_ms watch_decision_deadline_ms jobs_running_per_owner jobs_running_per_room notice_budget_per_owner job_retention_hours recovery_backoff_min_ms recovery_backoff_max_ms operation_queue_capacity`)

// startOnly are the keys P2 D8 says apply only at the next start.
var startOnly = map[string]bool{"idle_timeout_ms": true, "event_batch_window_ms": true, "on_demand": true}

// settingsKeys is the exact key set of settings.json and `config show`: every
// integer room value, dormant_probe_interval_ms (until P3), and the five
// special keys.
var settingsKeys = append(append([]string{}, roomFields...), "dormant_probe_interval_ms", "format_version", "on_demand", "agents_after_server_restart", "allow_dismissed_rejoin", "display_name")

var revisionPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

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
func (r *room) configDir() string  { return filepath.Join(r.path, ".teamup/config") }
func (r *room) configPath() string { return filepath.Join(r.configDir(), "settings.json") }
func (r *room) projectID() string {
	r.t.Helper()
	b, e := os.ReadFile(filepath.Join(r.path, ".teamup/project.json"))
	if e != nil {
		r.t.Fatal(e)
	}
	var p struct {
		ID string `json:"project_id"`
	}
	decode(r.t, string(b), &p)
	if p.ID == "" {
		r.t.Fatal("FIXTURE: missing scratch project ID")
	}
	return p.ID
}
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

// set edits settings.json by hand, as a person would: no reload, no route.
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

// reload runs `config reload` and returns its output.
func (r *room) reload() string { r.t.Helper(); return r.must("config", "reload") }
func (r *room) restart()       { r.t.Helper(); r.must("server", "down"); r.must("server", "up", "-d") }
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

// effective is the running snapshot a connector receives at bootstrap.
type effective struct {
	Revision string
	Values   map[string]int64
}
type entry struct {
	Key       string
	Saved     any
	Running   any
	Default   any
	StartOnly bool `json:"start_only"`
	Pending   bool `json:"applies_at_next_start"`
}
type inspection struct {
	Running       bool
	Configuration struct {
		Revision string
		Entries  []entry
	}
}

func (i inspection) entry(key string) entry {
	for _, e := range i.Configuration.Entries {
		if e.Key == key {
			return e
		}
	}
	return entry{Key: "<missing " + key + ">"}
}

// values returns the running integer room values; empty when the room is stopped.
func (i inspection) values() map[string]int64 {
	out := map[string]int64{}
	for _, key := range roomFields {
		if v, ok := i.entry(key).Running.(float64); ok {
			out[key] = int64(v)
		}
	}
	return out
}

// digest is the bootstrap snapshot's self-check: its revision hashes exactly
// its own values. P2 does not change the snapshot (the config-folder revision
// shown by `config show` is a different 12-hex content digest, D4).
func digest(v map[string]int64) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// snapshotRevision is the revision a connector bootstrap carries for the
// room's running values.
func snapshotRevision(i inspection) string { return digest(i.values()) }
func checkValues(t *testing.T, v map[string]int64, rev string) {
	t.Helper()
	if len(v) != len(roomFields) {
		t.Fatalf("expected exactly %d room fields: %v", len(roomFields), v)
	}
	for _, k := range roomFields {
		if _, ok := v[k]; !ok {
			t.Fatalf("missing room field %s", k)
		}
	}
	for _, k := range removedFields {
		if _, ok := v[k]; ok {
			t.Fatalf("removed field %s is still carried", k)
		}
	}
	if rev != digest(v) {
		t.Fatalf("revision does not hash exact room values: %s != %s", rev, digest(v))
	}
}

// checkKeys asserts the exact settings key set and that no removed key is listed.
func checkKeys(t *testing.T, i inspection) {
	t.Helper()
	got := map[string]bool{}
	for _, e := range i.Configuration.Entries {
		if got[e.Key] {
			t.Fatalf("duplicate key %s", e.Key)
		}
		got[e.Key] = true
	}
	for _, k := range settingsKeys {
		if !got[k] {
			t.Fatalf("missing settings key %s", k)
		}
		delete(got, k)
	}
	for k := range got {
		t.Fatalf("unexpected settings key %s", k)
	}
	for _, k := range removedFields {
		if i.entry(k).Key == k {
			t.Fatalf("removed key %s is listed", k)
		}
	}
	if !revisionPattern.MatchString(i.Configuration.Revision) {
		t.Fatalf("revision is not 12 hex characters: %q", i.Configuration.Revision)
	}
}
func (r *room) inspect() inspection {
	r.t.Helper()
	var s inspection
	decode(r.t, r.must("config", "show", "--json"), &s)
	checkKeys(r.t, s)
	return s
}

type caller func(string, map[string]any) string

func (r *room) startCodex(join bool) caller {
	t := r.t
	const id = "18800001-0000-4000-8000-000000000001"
	home := filepath.Join(r.root, "codex")
	roll := filepath.Join(home, "sessions/2026/10/23/rollout-2026-10-23T00-00-00-"+id+".jsonl")
	writeFixture(t, roll, []byte(fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"source\":\"exec\"}}\n", id)), 0600)
	fake := filepath.Join(r.root, "native-codex")
	writeFixture(t, fake, []byte("#!/bin/sh\nprintf 'Queued message controlled-%s for thread %s.\\n' \"$$\" \"$3\"\n"), 0700)
	roomID := r.projectID()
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
	if join {
		containsAll(t, call("join", map[string]any{"idempotency_key": "at188-codex"}), "joined_ready")
		call("status", map[string]any{})
	}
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
		return r.startCodex(true)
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
			if route == "claude" {
				r.claudeHost.awaitRestartReadiness()
			}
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
	if !initial.Running || len(initial.values()) != len(roomFields) {
		t.Fatalf("initial state: %+v", initial)
	}
	var route struct {
		Revision string
		Entries  []entry
	}
	encoded, _ := json.Marshal(r.api("GET", "/v1/config", nil, r.operator()))
	decode(t, string(encoded), &route)
	if !reflect.DeepEqual(route.Entries, initial.Configuration.Entries) || route.Revision != initial.Configuration.Revision {
		t.Fatal("CLI and authenticated configuration route disagree")
	}
	original := r.config()
	for _, key := range roomFields {
		t.Run(key, func(t *testing.T) {
			child := *r
			child.t = t
			v := int64(initial.entry(key).Running.(float64)) + 1
			child.set(map[string]any{key: v})
			// A hand edit that was not reloaded applies to nothing.
			if s := child.inspect(); !reflect.DeepEqual(s.values(), initial.values()) {
				t.Fatalf("unreloaded edit of %s changed running values: %+v", key, s.values())
			}
			if out := child.reload(); !strings.Contains(out, "Applied configuration") || !strings.Contains(out, key) {
				t.Fatalf("reload did not report %s: %s", key, out)
			}
			s := child.inspect()
			got := s.entry(key)
			if startOnly[key] {
				if got.Saved != float64(v) || got.Running != initial.entry(key).Running || !got.Pending || !got.StartOnly {
					t.Fatalf("start-only %s: saved/running disagreement lost: %+v", key, got)
				}
			} else if got.Running != float64(v) || got.Pending {
				t.Fatalf("live %s was not applied by reload: %+v", key, got)
			}
			child.set(original)
			child.reload()
		})
	}
	r.set(map[string]any{"excerpt_bytes": 128, "max_tool_result_bytes": 32768})
	r.reload()
	applied := r.inspect()
	r.restart()
	restarted := r.inspect()
	if restarted.Configuration.Revision != applied.Configuration.Revision || !reflect.DeepEqual(restarted.values(), applied.values()) {
		t.Fatalf("restart did not keep the complete reloaded snapshot: %+v vs %+v", applied, restarted)
	}
	for _, e := range restarted.Configuration.Entries {
		if e.Pending {
			t.Fatalf("saved and running differ after restart: %+v", e)
		}
	}
}

func TestBootstrapCarriesExactEffectiveSnapshot(t *testing.T) {
	r := newRoom(t)
	serial := 0
	bootstrap := func() effective {
		// Each inspection models a new independently enrolled conversation, not
		// a competing bootstrap of an already-current shipping connector.
		serial++
		subject := fmt.Sprintf("18800005-0000-4000-8000-%012d", serial)
		body := map[string]any{"adapter_id": "teamup.claude", "adapter_version": "1", "subject_namespace": "claude", "subject_value": subject, "display_name": "Snapshot fixture", "description": "Independent bootstrap snapshot fixture"}
		join := make(map[string]any, len(body)+1)
		for key, value := range body {
			join[key] = value
		}
		join["idempotency_key"] = fmt.Sprintf("at188-snapshot-%d", serial)
		if enrolled := r.api("POST", "/v1/sessions/agent:join", join, ""); enrolled["outcome"] != "enrolled" {
			t.Fatalf("FIXTURE: independent snapshot subject not enrolled: %v", enrolled)
		}
		wire := r.api("POST", "/v1/sessions/agent", body, "")
		value, ok := wire["settings"]
		if !ok {
			t.Fatalf("bootstrap has no settings snapshot: %v", wire)
		}
		b, _ := json.Marshal(value)
		var s effective
		decode(t, string(b), &s)
		checkValues(t, s.Values, s.Revision)
		return s
	}
	initial := r.inspect()
	first := bootstrap()
	if !reflect.DeepEqual(first.Values, initial.values()) || first.Revision != snapshotRevision(initial) {
		t.Fatal("bootstrap settings differ from the running configuration")
	}
	// An unreloaded hand edit reaches no new connector.
	r.set(map[string]any{"excerpt_bytes": 128, "max_tool_result_bytes": 32768, "idle_timeout_ms": first.Values["idle_timeout_ms"] + 1000})
	if got := bootstrap(); !reflect.DeepEqual(got, first) {
		t.Fatal("new connector bootstrap applied an unreloaded edit")
	}
	// A reload applies the live keys at once; the start-only key stays old.
	r.reload()
	live := bootstrap()
	if live.Values["excerpt_bytes"] != 128 || live.Values["max_tool_result_bytes"] != 32768 || live.Revision == first.Revision ||
		live.Values["idle_timeout_ms"] != first.Values["idle_timeout_ms"] {
		t.Fatalf("bootstrap after reload is not the live-keys-only snapshot: %+v", live)
	}
	r.restart()
	newer := bootstrap()
	if newer.Values["idle_timeout_ms"] != first.Values["idle_timeout_ms"]+1000 || newer.Values["excerpt_bytes"] != 128 {
		t.Fatal("new bootstrap did not atomically replace settings after restart")
	}
}

func TestPassiveInspectionDoesNotStartOrKeepServerAlive(t *testing.T) {
	r := newRoom(t)
	r.set(map[string]any{"idle_timeout_ms": 10000})
	r.must("server", "down")
	r.env = append(r.env, "TEAMUP_TEST_IDLE_GRACE=100ms")
	r.must("config", "set", "on_demand", "true")
	var startup struct {
		ManualHold *bool `json:"manual_hold"`
		OnDemand   *bool `json:"on_demand"`
	}
	decode(t, r.must("server", "ensure", "--json"), &startup)
	if startup.ManualHold == nil || startup.OnDemand == nil || *startup.ManualHold || !*startup.OnDemand {
		t.Fatalf("FIXTURE: passive-idle server is not eligible to drain: %+v", startup)
	}
	if s := r.inspect(); !s.Running || s.values()["idle_timeout_ms"] != 10000 {
		t.Fatalf("FIXTURE: passive-idle server lacks exact running 10s timeout: %+v", s)
	}
	before := configTree(t, r.configDir())
	deadline := time.Now().Add(16 * time.Second)
	stopped := false
	for time.Now().Before(deadline) {
		out, e := r.run("config", "show", "--json")
		if e == nil {
			var s inspection
			decode(t, out, &s)
			if !s.Running {
				stopped = true
				break
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
	if !stopped {
		t.Fatal("passive configuration inspection kept server alive past its running idle timeout")
	}
	for i := 0; i < 3; i++ {
		s := r.inspect()
		if s.Running || len(s.values()) != 0 {
			t.Fatalf("passive offline read started/fabricated a running server: %+v", s)
		}
	}
	if after := configTree(t, r.configDir()); after != before {
		t.Fatalf("inspection wrote the configuration folder:\nbefore=%s\nafter=%s", before, after)
	}
}

// configTree renders every file under dir as name, mode and bytes.
func configTree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	e := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(&b, "%s %v %q\n", rel, info.Mode(), data)
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	return b.String()
}

func TestConnectorsCanStartBeforeServerWithoutInventingSettings(t *testing.T) {
	for _, route := range []string{"claude", "codex", "opencode", "copilot"} {
		t.Run(route, func(t *testing.T) {
			r := newRoom(t)
			r.must("config", "set", "on_demand", "false")
			r.must("server", "down")
			var call caller
			switch route {
			case "claude":
				h := r.startClaude("18800006-0000-4000-8000-000000000006")
				// Baseline framework type validation precedes the typed router handler;
				// numeric zero is an accepted omitted/default limit, not this oracle.
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				result, e := h.session.CallTool(ctx, &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{"session_id": h.id, "limit": "not-an-integer"}})
				cancel()
				if e != nil || result == nil || !result.IsError {
					t.Fatalf("framework type validation did not visibly refuse invalid limit before attach: %v %+v", e, result)
				}
				var parts []string
				for _, part := range result.Content {
					if part, ok := part.(*mcp.TextContent); ok {
						parts = append(parts, part.Text)
					}
				}
				text := strings.ToLower(strings.Join(parts, "\n"))
				if !strings.Contains(text, "limit") || (!strings.Contains(text, "type") && !strings.Contains(text, "integer")) || strings.Contains(text, "attach") || strings.Contains(text, "on-demand") || strings.Contains(text, "disconnected") {
					t.Fatalf("invalid structural limit did not produce framework type validation: %s", text)
				}
				call = func(name string, args map[string]any) string {
					copy := map[string]any{"session_id": h.id}
					for k, v := range args {
						copy[k] = v
					}
					return h.call(name, copy)
				}
			case "codex":
				call = r.startCodex(false)
			default:
				id := "ses_1880123456789abcdefghijkl"
				if route == "copilot" {
					id = "18800007-0000-4000-8000-000000000007"
				}
				h := r.startWrapper(route, id)
				call = h.request
			}
			if s := r.inspect(); s.Running || len(s.values()) != 0 {
				t.Fatalf("connector startup invented running settings or started room: %+v", s)
			}
			r.set(map[string]any{"max_tool_result_bytes": 8192, "excerpt_bytes": 64})
			r.must("server", "up", "-d")
			containsAll(t, call("join", map[string]any{"idempotency_key": "at188-first-server"}), "joined_ready")
			call("inbox", map[string]any{"limit": 100})
			s := r.inspect()
			if s.values()["max_tool_result_bytes"] != 8192 || s.values()["excerpt_bytes"] != 64 {
				t.Fatal("first attach missed server's running values")
			}
		})
	}
}

func TestDurableAdmissionAndLimitsAcrossRestart(t *testing.T) {
	r := newRoom(t)
	r.set(map[string]any{"max_message_bytes": 4096})
	r.restart()
	call := r.connector("claude")
	member := r.onlyMember()
	limits := func() map[string]int64 {
		v := r.inspect().values()
		return map[string]int64{"max_message_bytes": v["max_message_bytes"], "max_attachment_bytes": v["max_attachment_bytes"], "max_message_attachments": v["max_message_attachments"]}
	}
	oldLimits := limits()
	if oldLimits["max_message_bytes"] != 4096 {
		t.Fatalf("limits shape/values: %v", oldLimits)
	}
	body := "AT188_ADMITTED_BEFORE_RESTART_" + strings.Repeat("z", 1900)
	first := r.send(member, body, "low")
	// Keep the original 8192-byte rendering oracle while satisfying the
	// existing receipt-capacity requirement (1024-byte text, one attachment).
	r.set(map[string]any{"max_message_bytes": 1024, "max_attachment_bytes": 4096, "max_message_attachments": 1, "max_tool_result_bytes": 8192})
	if !reflect.DeepEqual(oldLimits, limits()) {
		t.Fatal("unreloaded limit edits applied early")
	}
	second := r.send(member, body, "low")
	r.restart()
	newLimits := limits()
	if newLimits["max_message_bytes"] != 1024 || newLimits["max_attachment_bytes"] != 4096 || newLimits["max_message_attachments"] != 1 {
		t.Fatalf("new limits not applied together: %v", newLimits)
	}
	if out, e := r.run("chat", "send", "--channel", r.channel(), "--to", member, "--text", body, "--priority", "low", "--json"); e == nil || strings.TrimSpace(out) == "" {
		t.Fatalf("new admission did not visibly reject large body: %v %s", e, out)
	}
	r.claudeHost.awaitRestartReadiness()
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
	h.awaitRestartReadiness()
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
			t.Cleanup(func() { _ = os.Chmod(r.configPath(), 0600); writeFixture(t, r.configPath(), original, 0600) })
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
			// The running room keeps its values until a reload applies the file.
			if s := r.inspect(); !s.Running || !reflect.DeepEqual(initial.values(), s.values()) {
				t.Fatalf("bad saved file affected running values: %+v", s)
			}
			out, err := r.run("config", "reload")
			if kind == "missing" {
				// A missing file means defaults; they load whole or not at all.
				if err != nil || !strings.Contains(out, "Applied configuration") {
					t.Fatalf("missing settings.json must load defaults: %v %s", err, out)
				}
				if s := r.inspect(); s.entry("normal_delay_ms").Running != s.entry("normal_delay_ms").Default {
					t.Fatalf("missing file did not resolve to defaults: %+v", s.entry("normal_delay_ms"))
				}
			} else {
				if err == nil || !strings.Contains(out, "Nothing applied.") || !strings.Contains(out, "settings.json: ") {
					t.Fatalf("bad %s file: reload must refuse with a <file>: <key>: <reason> line: %v %s", kind, err, out)
				}
				if s := r.inspect(); !reflect.DeepEqual(initial.values(), s.values()) || s.Configuration.Revision != initial.Configuration.Revision {
					t.Fatalf("refused reload changed running state: %+v", s)
				}
			}
			call("inbox", map[string]any{})
			r.must("chat", "channels", "--json")
			r.must("server", "down")
			_, err = r.run("server", "up", "-d")
			if kind == "missing" {
				if err != nil {
					t.Fatalf("missing config start must use defaults: %v", err)
				}
			} else if err == nil {
				t.Fatal("invalid/unreadable config unexpectedly started server")
			}
			_ = os.Chmod(r.configPath(), 0600)
			writeFixture(t, r.configPath(), original, 0600)
			if kind == "missing" {
				r.must("server", "down")
			}
			r.must("server", "up", "-d")
			r.claudeHost.awaitRestartReadiness()
			call("inbox", map[string]any{})
		})
	}
}

// Retired by P2: TestConcurrentCLISettersAndLifecycleOwnership asserted that
// `teamup server idle-timeout` and `probe-interval` setters lose no update and
// that lifecycle fields stay out of the room revision. The setters are gone
// (D9), the configuration revision covers every file by design (D4), and two
// writers on one revision are by design first-wins/second-stale (D6). Its
// no-lost-update intent is kept below; the stale-writer rule itself is C-8
// (acceptance/p2-config).
func TestConcurrentConfigSettersLoseNoAcceptedUpdate(t *testing.T) {
	r := newRoom(t)
	initial := r.inspect()
	type result struct {
		key, out string
		err      error
	}
	var wg sync.WaitGroup
	results := make(chan result, 2)
	for _, kv := range [][2]string{{"idle_timeout_ms", "25000"}, {"dormant_probe_interval_ms", "500"}} {
		kv := kv
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e := r.run("config", "set", kv[0], kv[1])
			results <- result{kv[0], out, e}
		}()
	}
	wg.Wait()
	close(results)
	want := map[string]float64{"idle_timeout_ms": 25000, "dormant_probe_interval_ms": 500}
	succeeded := 0
	for res := range results {
		switch {
		case res.err == nil && strings.Contains(res.out, "Saved configuration"):
			succeeded++
			if got := r.config()[res.key]; got != want[res.key] {
				t.Fatalf("accepted update to %s was lost: file has %v", res.key, got)
			}
		case strings.Contains(res.out, "The configuration changed. Reload it and try again."):
			// The second writer on a stale revision is refused, never silently lost.
			r.must("config", "set", res.key, fmt.Sprint(want[res.key]))
		default:
			t.Fatalf("setter for %s neither saved nor refused as stale: %v %s", res.key, res.err, res.out)
		}
	}
	if succeeded == 0 {
		t.Fatal("no concurrent writer was accepted")
	}
	cfg := r.config()
	if cfg["idle_timeout_ms"] != float64(25000) || cfg["dormant_probe_interval_ms"] != float64(500) {
		t.Fatalf("concurrent update lost: %v", cfg)
	}
	// Start-only: saved changes, running does not, until restart.
	s := r.inspect()
	if e := s.entry("idle_timeout_ms"); e.Saved != float64(25000) || e.Running != initial.entry("idle_timeout_ms").Running || !e.Pending {
		t.Fatalf("idle_timeout_ms saved/running disagreement lost: %+v", e)
	}
	for _, args := range [][]string{{"config", "set", "on_demand", "false"}, {"config", "set", "agents_after_server_restart", "off"}} {
		r.must(args...)
	}
	r.must("server", "down")
	stopped := r.inspect()
	if stopped.Running || len(stopped.values()) != 0 {
		t.Fatalf("offline configuration fabricated running state: %+v", stopped)
	}
	r.must("server", "up", "-d")
	if r.inspect().values()["idle_timeout_ms"] != 25000 {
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
	out, e := r.run("config", "show", "--json")
	if e == nil {
		t.Fatalf("unreachable server falsely succeeded: %s", out)
	}
	for _, leaked := range append([]string{"entries", "configuration"}, roomFields...) {
		if strings.Contains(out, leaked) {
			t.Fatalf("unreachable inspection fell back to saved values (%q): %s", leaked, out)
		}
	}
}
