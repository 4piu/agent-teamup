//go:build acceptance && p6one

package followup

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AT-334 A-2 runs the real room and host against the shared fake app.
// Only app-version and startfail control records change; no product is patched.
func TestAT334A2AppUpdate(t *testing.T) {
	h := newP6RealHostConfigured(t, map[string]any{"recovery_warning_ms": 5000})
	if err := os.WriteFile(filepath.Join(h.records, "app-version"), []byte("1.0"), 0600); err != nil {
		t.Fatal(err)
	}
	c := h.llStart("at334-version")
	h.f.must("worker", "stop", c.MemberID, "--json")
	h.waitState(c.MemberID, "stopped", 20*time.Second)
	if err := os.WriteFile(filepath.Join(h.records, "app-version"), []byte("1.1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.records, "startfail-"+c.MemberID+".json"), []byte("1000"), 0600); err != nil {
		t.Fatal(err)
	}
	// Record every live.worker event so a warning cannot be missed between polls.
	stream := h.f.openLedger(h.owner, -1)
	h.f.must("worker", "start", c.MemberID, "--json")
	wantWarning := "Claude Code was updated from 1.0 to 1.1. Teamup can't start it yet. Still trying."
	wantFinal := "Claude Code was updated from 1.0 to 1.1, and Teamup can't start it since. Update Teamup, or go back to Claude Code 1.0. The details are in the host's log."
	var last llWorker
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		last = h.llWorker(c.MemberID)
		if last.State == "needs_you" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	text := stream.text()
	_ = os.WriteFile(filepath.Join(h.f.root, "at334-events.txt"), []byte(text), 0600)
	logs := readLogs(filepath.Join(h.f.teamup(), "logs", "plugins"))
	_ = os.WriteFile(filepath.Join(h.f.root, "at334-host-log.txt"), []byte(logs), 0600)
	if !strings.Contains(text, wantWarning) {
		t.Errorf("AV-2: live warning missing %q", wantWarning)
	}
	if last.State != "needs_you" || last.Reason == nil || *last.Reason != wantFinal {
		t.Errorf("AV-3: want needs_you with %q; got %+v", wantFinal, last)
	}
	prefix := "worker " + c.MemberID + ": start failed: recoverable: "
	if !strings.Contains(logs, prefix) {
		t.Errorf("LG-1: host log missing %q", prefix)
	}
	// No retry after needs_you; compare fake app's launch records, not a badge.
	if last.State == "needs_you" {
		before := len(h.launches())
		time.Sleep(3 * time.Second)
		if after := len(h.launches()); after != before {
			t.Errorf("AV-3: launch continued %d -> %d", before, after)
		}
	}
	t.Logf("member=%s last=%+v scratch=%s", c.MemberID, last, h.f.root)
}

// at334OpenCode makes a private app home because this scenario changes settings.
// Credentials are copied by SQLite backup, never printed; no model turn is sent.
// The source app and every live room are untouched.
func at334OpenCode(t *testing.T) (*p6RealHost, string) {
	t.Helper()
	f := newFixture(t)
	nativeHome := filepath.Join(f.root, "native-home")
	t.Cleanup(func() {
		_, _, _ = f.run("server", "down", "--force")
		if err := os.RemoveAll(nativeHome); err != nil {
			t.Errorf("cleanup private native home: %v", err)
		}
	})
	cmd := exec.Command("python3", "-c", `import sqlite3,pathlib,sys
p=pathlib.Path(sys.argv[1])/'.local/share/opencode';p.mkdir(parents=True,mode=0o700)
s=sqlite3.connect('file:/home/foo/.local/share/opencode/opencode.db?mode=ro',uri=True)
d=sqlite3.connect(p/'opencode.db');s.backup(d);d.close();s.close()
(p/'opencode.db').chmod(0o600)
`, nativeHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture private native backup: %v %s", err, out)
	}
	// Every app-specific location is scratch-owned. The wrapper only sets paths;
	// all native API answers remain real.
	wrapper := filepath.Join(f.root, "opencode-relay")
	relay, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/at334/native.py"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, relay, 0700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]string{"home": nativeHome})
	if err := os.WriteFile(filepath.Join(f.root, "native-config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "offline"), []byte("network namespace always"), 0600); err != nil {
		t.Fatal(err)
	}
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"opencode_binary": wrapper, "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "recovery_warning_ms": 5000})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	f.writeCfg("templates.json", `{"at334-oc":{"adapter":"opencode-service","sandbox":"danger-full-access"}}`)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &p6RealHost{f: f, owner: f.operator()}
	var chosen string
	f.waitFor(60*time.Second, func() bool {
		var hosts struct {
			Hosts []struct {
				ID     string `json:"host_id"`
				Report struct {
					Adapters []struct {
						Adapter string `json:"adapter"`
						Models  []struct {
							Model   string   `json:"model"`
							Efforts []string `json:"efforts"`
						} `json:"models"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		r := f.do("GET", "/v1/hosts", h.owner, nil)
		if json.Unmarshal(r.Body, &hosts) != nil || len(hosts.Hosts) != 1 {
			return false
		}
		h.hostID = hosts.Hosts[0].ID
		for _, a := range hosts.Hosts[0].Report.Adapters {
			if a.Adapter == "opencode-service" {
				for _, m := range a.Models {
					if strings.HasPrefix(m.Model, "opencode/") && len(m.Efforts) == 0 {
						chosen = m.Model
						return true
					}
				}
			}
		}
		return false
	}, "real OpenCode's enabled catalog in private home")
	return h, chosen
}

// A-1 fixture state represents a persisted worker from before the update:
// real session created on a listed model, stopped, stored pair set to the
// now-absent provider. This edits only the stopped scratch host's worker row.
func TestAT334A1MissingModel(t *testing.T) {
	h, listed := at334OpenCode(t)
	res := h.f.do("POST", "/v1/workers", h.owner, map[string]any{"kind": "create", "idempotency_key": "at334-create", "args": map[string]any{"host": h.hostID, "template": "at334-oc", "folder": h.f.project, "model": listed, "effort": nil, "display_name": "at334-opencode", "description": "", "autocompact": "auto"}})
	var c p6Created
	res.decode(t, &c)
	if res.Status != 201 || c.MemberID == "" {
		t.Fatalf("fixture create: %d %s", res.Status, res.Body)
	}
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 60*time.Second); cmd.State != "done" {
		t.Fatalf("fixture create: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 60*time.Second)
	if os.Getenv("AT334_DRY_RUN") == "1" {
		t.Logf("dry run: real host and network-isolated OpenCode running; member=%s listed=%s scratch=%s", c.MemberID, listed, h.f.root)
		return
	}
	h.f.must("worker", "stop", c.MemberID, "--json")
	h.waitState(c.MemberID, "stopped", 30*time.Second)
	h.f.down()
	files := sqliteFiles(filepath.Join(h.f.teamup(), "data", "host"))
	if len(files) != 1 {
		t.Fatalf("fixture host store: %v", files)
	}
	db, err := sql.Open("sqlite", files[0])
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("UPDATE workers SET model=?,effort=NULL WHERE member_id=?", "opencode-go/glm-5.3", c.MemberID)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	h.f.up()
	h.owner = h.f.operator()
	h.f.waitFor(30*time.Second, func() bool { return h.llWorker(c.MemberID).State == "stopped" }, "host reattached stopped worker")
	h.f.must("worker", "start", c.MemberID, "--json")
	want := "OpenCode no longer offers the model opencode-go/glm-5.3. Change the model, then press Start."
	var last llWorker
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		last = h.llWorker(c.MemberID)
		if last.State == "needs_you" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if last.State != "needs_you" || last.Reason == nil || *last.Reason != want {
		t.Fatalf("MU-1: want needs_you %q; got %+v", want, last)
	}
	// Apply a real listed pair without waking; Start then uses the row's pair.
	beforeRepair, err := os.ReadFile(filepath.Join(h.f.root, "native.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	at334RepairPage(t, h, c.MemberID, listed)
	if w := h.llWorker(c.MemberID); w.State != "needs_you" {
		t.Fatalf("MC-2: model change woke worker: %+v", w)
	}
	h.f.must("worker", "start", c.MemberID, "--json")
	h.f.waitFor(60*time.Second, func() bool { return h.llWorker(c.MemberID).idle() }, "MC-2 restarted running idle")
	if w := h.worker(c.MemberID); w.Model == nil || *w.Model != listed {
		t.Fatalf("MC-2 row model: %+v", w)
	}

	native, err := os.ReadFile(filepath.Join(h.f.root, "native.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(native), `"kind": "prompt"`) {
		t.Fatal("model-free oracle: native prompt was sent")
	}
	var matched bool
	for _, line := range strings.Split(string(native[len(beforeRepair):]), "\n") {
		var event struct {
			Kind  string `json:"kind"`
			Model struct {
				ID       string `json:"id"`
				Provider string `json:"providerID"`
			} `json:"model"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Kind == "session" && event.Model.Provider+"/"+event.Model.ID == listed {
			matched = true
		}
	}
	if !matched {
		t.Fatal("MC-2: real GET /api/session/<id> never reported repaired native model")
	}
	t.Logf("member=%s listed=%s scratch=%s; no mail or native prompt sent", c.MemberID, listed, h.f.root)
}
