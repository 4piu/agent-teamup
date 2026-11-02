//go:build acceptance && p6one

package followup

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These deferred S4 cases use the real room and host, with model-free native
// adapters. Explicitly unavailable other apps keep the fixture isolated from
// the owner's signed-in native applications.
func integrationS4Host(t *testing.T, policy string) *p6RealHost {
	t.Helper()
	return newP6RealHostConfigured(t, map[string]any{
		"restart_policy":  map[string]any{"default": policy},
		"codex_binary":    "/nonexistent/teamup-integration-codex",
		"copilot_binary":  "/nonexistent/teamup-integration-copilot",
		"opencode_binary": "/nonexistent/teamup-integration-opencode",
	})
}

func integrationS4DB(t *testing.T, f *fixture) *sql.DB {
	t.Helper()
	dsn := (&url.URL{Scheme: "file", Path: filepath.Join(f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// FUC-5b / R-36 D-36 and P6 R-32: a room-start policy is applied before
// restarting a previously running worker. FUC-5f / R-35: graceful room stop
// closes that actual host session as server_stop, without counting intent.
func TestIntegrationFUC5RestartPolicyAndServerStop(t *testing.T) {
	for _, policy := range []string{"off", "on", "last_state"} {
		t.Run(policy, func(t *testing.T) {
			h := integrationS4Host(t, policy)
			c := h.create("s4-restart", "sonnet", "medium")
			if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
				t.Fatalf("create: %+v", cmd)
			}
			h.waitState(c.MemberID, "running", 30*time.Second)
			first := h.launches()[0]
			conversation, ok := argValue(first.Args, "--session-id")
			if !ok {
				t.Fatal("precondition: first managed launch has a conversation")
			}
			db := integrationS4DB(t, h.f)
			var session string
			if err := db.QueryRow("SELECT session_id FROM plugin_service_current_sessions WHERE service_id=?", h.hostID).Scan(&session); err != nil {
				t.Fatal(err)
			}
			intent := func() int {
				var n int
				if err := db.QueryRow("SELECT count(*) FROM plugin_service_sessions WHERE service_id=? AND close_code IN ('operator_stop','plugin_disabled')", h.hostID).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := intent()
			h.f.down()
			var code string
			if err := db.QueryRow("SELECT close_code FROM plugin_service_sessions WHERE session_id=?", session).Scan(&code); err != nil || code != "server_stop" {
				t.Fatalf("closed session: code=%q err=%v, want server_stop", code, err)
			}
			if after := intent(); after != before {
				t.Fatalf("server_stop counted intent: %d -> %d", before, after)
			}
			h.f.up()
			h.owner = h.f.operator()
			want := "running"
			if policy == "off" {
				want = "stopped"
			}
			h.waitState(c.MemberID, want, 40*time.Second)
			// Require a new host session as well as the worker report; the room
			// can retain a worker's last report from before shutdown.
			h.f.waitFor(40*time.Second, func() bool {
				var fresh string
				return db.QueryRow("SELECT session_id FROM plugin_service_current_sessions WHERE service_id=?", h.hostID).Scan(&fresh) == nil && fresh != session
			}, "new host session after room restart")
			if policy != "off" {
				h.f.waitFor(40*time.Second, func() bool { return len(h.launches()) >= 2 }, "worker restarted after room start")
				all := h.launches()
				if resumed, _ := argValue(all[len(all)-1].Args, "--resume"); resumed != conversation {
					t.Fatalf("restart resumes %q, want %q", resumed, conversation)
				}
			}
			h.waitState(c.MemberID, want, 40*time.Second)
			if after := intent(); after != before {
				t.Fatalf("room restart counted intent: %d -> %d", before, after)
			}
			t.Logf("policy=%s worker=%s old_session=%s close=server_stop intentional_count=%d unchanged", policy, want, session, before)
		})
	}
}

func integrationS4HostPID(t *testing.T, f *fixture) int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var found []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", e.Name(), "exe"))
		if err == nil && strings.HasPrefix(exe, f.root+string(os.PathSeparator)) && filepath.Base(exe) == "teamup-session-manager" {
			found = append(found, pid)
		}
	}
	if len(found) != 1 {
		t.Fatalf("fixture precondition: exactly one owned host process under %s, got %v", f.root, found)
	}
	return found[0]
}

// FUC-5h: plugin supervision still recovers an unexpectedly killed host
// regardless of its room-start policy. This is recovery, not server_start.
func TestIntegrationFUC5hPluginSupervision(t *testing.T) {
	for _, policy := range []string{"off", "on", "last_state"} {
		t.Run(policy, func(t *testing.T) {
			h := integrationS4Host(t, policy)
			c := h.create("s4-supervised", "sonnet", "medium")
			if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
				t.Fatalf("create: %+v", cmd)
			}
			h.waitState(c.MemberID, "running", 30*time.Second)
			first := h.launches()[0]
			conversation, ok := argValue(first.Args, "--session-id")
			if !ok {
				t.Fatal("precondition: initial native conversation")
			}
			pid := integrationS4HostPID(t, h.f)
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			h.f.waitFor(60*time.Second, func() bool { return len(h.launches()) >= 2 }, "supervisor restarts the host and its worker")
			h.waitState(c.MemberID, "running", 30*time.Second)
			if fresh := integrationS4HostPID(t, h.f); fresh == pid {
				t.Fatal("supervision must create a new host process")
			}
			all := h.launches()
			if resumed, _ := argValue(all[len(all)-1].Args, "--resume"); resumed != conversation {
				t.Fatalf("supervision resumes %q, want %q", resumed, conversation)
			}
			t.Logf("policy=%s owned host pid=%d killed; worker recovered on same conversation", policy, pid)
		})
	}
}

// FUC-6g / R-40: removing the installed host leaves its templates unused;
// existing worker settings remain in the host's records.
func TestIntegrationFUC6gUninstallPreservesWorkerSettings(t *testing.T) {
	h := integrationS4Host(t, "last_state")
	c := h.create("s4-retained", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("create: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	path := filepath.Join(h.f.teamup(), "data", "host", h.hostID+".sqlite3")
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settings := func() string {
		var model, effort, template string
		if err := db.QueryRow("SELECT model,effort,template_json FROM workers WHERE member_id=?", c.MemberID).Scan(&model, &effort, &template); err != nil {
			t.Fatal(err)
		}
		return model + "\n" + effort + "\n" + template
	}
	before := settings()
	h.f.must("plugin", "disable", sessionManagerID, "--yes", "--json")
	h.f.must("plugin", "remove", sessionManagerID, "--json")
	if out, code := h.f.reload(); code != 0 || !strings.Contains(out, "templates.json: not used (no installed host declares it).") {
		t.Fatalf("reload after uninstall: %d %s", code, out)
	}
	if got := h.f.configTemplates(); got != "null" && got != "{}" {
		t.Fatalf("uninstalled host templates still applied: %s", got)
	}
	if after := settings(); after != before {
		t.Fatalf("uninstall changed stored worker settings: before %q after %q", before, after)
	}
}

// FUC-5g / R-35: SIGKILL performs no graceful service-session close. A new
// room can then start, applying the configured host policy on server_start.
func TestIntegrationFUC5gKilledRoom(t *testing.T) {
	for _, policy := range []string{"off", "on", "last_state"} {
		t.Run(policy, func(t *testing.T) {
			h := integrationS4Host(t, policy)
			c := h.create("s4-killed-room", "sonnet", "medium")
			if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
				t.Fatalf("create: %+v", cmd)
			}
			h.waitState(c.MemberID, "running", 30*time.Second)
			db := integrationS4DB(t, h.f)
			var session string
			if err := db.QueryRow("SELECT session_id FROM plugin_service_current_sessions WHERE service_id=?", h.hostID).Scan(&session); err != nil {
				t.Fatal(err)
			}
			var runtime struct {
				PID int `json:"pid"`
			}
			if err := json.Unmarshal([]byte(h.f.must("server", "status", "--json")), &runtime); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(runtime.PID), "exe"))
			if err != nil || runtime.PID <= 0 || exe != h.f.selectedCore() {
				t.Fatalf("fixture precondition: pid=%d exe=%q err=%v is not this scratch room's selected core", runtime.PID, exe, err)
			}
			if err := syscall.Kill(runtime.PID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			var status string
			var closeCode sql.NullString
			if err := db.QueryRow("SELECT status,close_code FROM plugin_service_sessions WHERE session_id=?", session).Scan(&status, &closeCode); err != nil || status != "active" || closeCode.Valid {
				t.Fatalf("killed room closed session: status=%q close=%+v err=%v", status, closeCode, err)
			}
			h.f.up()
			h.owner = h.f.operator()
			h.f.waitFor(60*time.Second, func() bool {
				var fresh string
				return db.QueryRow("SELECT session_id FROM plugin_service_current_sessions WHERE service_id=?", h.hostID).Scan(&fresh) == nil && fresh != session
			}, "new service session after killed room starts")
			want := "running"
			if policy == "off" {
				want = "stopped"
			} else {
				h.f.waitFor(40*time.Second, func() bool { return len(h.launches()) >= 2 }, "worker restarts after killed room starts")
			}
			h.waitState(c.MemberID, want, 40*time.Second)
			t.Logf("policy=%s killed owned core pid=%d; old session stayed active before restart; worker=%s", policy, runtime.PID, want)
		})
	}
}

// FUC-6e / R-38..R-43: after replacing the host, its newly installed schema
// decides validation on the next reload. The old app list cannot remain.
func TestIntegrationFUC6eDifferentHostSchema(t *testing.T) {
	h := integrationS4Host(t, "last_state")
	if out, code := h.f.reload(); code != 0 {
		t.Fatalf("original template is valid: %d %s", code, out)
	}
	h.f.must("plugin", "disable", sessionManagerID, "--yes", "--json")
	h.f.must("plugin", "remove", sessionManagerID, "--json")
	h.f.installChangeServiceWith("manifest-schema.json")
	if out, code := h.f.reload(); code == 0 || !strings.Contains(out, "Nothing applied.") || !strings.Contains(out, "templates.json: /claude-worker/adapter:") {
		t.Fatalf("new host must reject the previous host's adapter under its own schema: %d %s", code, out)
	}
	h.f.writeCfg("templates.json", `{"fixture-worker":{"adapter":"fixture-app"}}`)
	if out, code := h.f.reload(); code != 0 {
		t.Fatalf("new host's own template must apply: %d %s", code, out)
	}
	if got := h.f.configTemplates(); !strings.Contains(got, "fixture-app") || strings.Contains(got, "claude-stream-json") {
		t.Fatalf("new host's published templates: %s", got)
	}
}

// FUC-6b / R-38: a valid template edit is visible after reload, and the next
// Create uses its model while the existing worker retains its committed pair.
// P6 Create takes an explicit model; read the published template as its client
// does rather than assuming a retired implicit-default request format.
func TestIntegrationFUC6bTemplateReloadThenCreate(t *testing.T) {
	h := integrationS4Host(t, "last_state")
	old := h.create("s4-existing", "sonnet", "medium")
	if cmd := h.waitCommand(old.MemberID, old.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("first create: %+v", cmd)
	}
	h.waitState(old.MemberID, "running", 30*time.Second)
	h.f.writeCfg("templates.json", `{"claude-worker":{"adapter":"claude-stream-json","model":"haiku","reasoning_effort":null}}`)
	if out, code := h.f.reload(); code != 0 {
		t.Fatalf("valid reload: %d %s", code, out)
	}
	var templates map[string]struct {
		Model  string `json:"model"`
		Effort any    `json:"reasoning_effort"`
	}
	if err := json.Unmarshal([]byte(h.f.configTemplates()), &templates); err != nil {
		t.Fatal(err)
	}
	chosen := templates["claude-worker"]
	if chosen.Model != "haiku" || chosen.Effort != nil {
		t.Fatalf("published changed template: %+v", chosen)
	}
	fresh := h.create("s4-new", chosen.Model, chosen.Effort)
	if cmd := h.waitCommand(fresh.MemberID, fresh.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("second create: %+v", cmd)
	}
	h.waitState(fresh.MemberID, "running", 30*time.Second)
	for id, want := range map[string]string{old.MemberID: "sonnet", fresh.MemberID: "haiku"} {
		w := h.worker(id)
		if w.Model == nil || *w.Model != want || (id == old.MemberID && (w.Effort == nil || *w.Effort != "medium")) || (id == fresh.MemberID && w.Effort != nil) {
			t.Errorf("worker %s: %+v, want model %s with the model-supported effort", id, w, want)
		}
	}
	if got := h.f.do(http.MethodGet, "/v1/hosts", h.owner, nil); got.Status != http.StatusOK {
		t.Fatalf("host remains connected: %d %s", got.Status, got.Body)
	}
}
