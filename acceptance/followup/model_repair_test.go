//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runs the real room and host against the shared fake app.
// Only app-version and startfail control records change; no product is patched.
func TestModelRepairAppUpdate(t *testing.T) {
	h := newConfiguredManagedRealHost(t, map[string]any{"recovery_warning_ms": 5000})
	if err := os.WriteFile(filepath.Join(h.records, "app-version"), []byte("1.0"), 0600); err != nil {
		t.Fatal(err)
	}
	c := h.llStart("model-repair-version")
	h.f.must("agent", "stop", c.MemberID, "--json")
	h.waitState(c.MemberID, "stopped", 20*time.Second)
	if err := os.WriteFile(filepath.Join(h.records, "app-version"), []byte("1.1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.records, "startfail-"+c.MemberID+".json"), []byte("1000"), 0600); err != nil {
		t.Fatal(err)
	}
	// Record every live.worker event so a warning cannot be missed between polls.
	stream := h.f.openLedger(h.owner, -1)
	h.f.must("agent", "start", c.MemberID, "--json")
	wantWarning := "Claude Code was updated from 1.0 to 1.1. Teamup can't start it yet. Still trying."
	wantFinal := "Claude Code was updated from 1.0 to 1.1, and Teamup can't start it since. Update Teamup, or go back to 1.0. The details are in the host's log."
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
	_ = os.WriteFile(filepath.Join(h.f.root, "model-repair-events.txt"), []byte(text), 0600)
	logs := readLogs(filepath.Join(h.f.teamup(), "logs", "plugins"))
	_ = os.WriteFile(filepath.Join(h.f.root, "model-repair-host-log.txt"), []byte(logs), 0600)
	if !strings.Contains(text, wantWarning) {
		t.Errorf("live warning missing %q", wantWarning)
	}
	if last.State != "needs_you" || last.Reason == nil || *last.Reason != wantFinal {
		t.Errorf("want needs_you with %q; got %+v", wantFinal, last)
	}
	prefix := "worker " + c.MemberID + ": start failed: recoverable: "
	if !strings.Contains(logs, prefix) {
		t.Errorf("host log missing %q", prefix)
	}
	// No retry after needs_you; compare fake app's launch records, not a badge.
	if last.State == "needs_you" {
		before := len(h.launches())
		time.Sleep(3 * time.Second)
		if after := len(h.launches()); after != before {
			t.Errorf("launch continued %d -> %d", before, after)
		}
	}
	t.Logf("member=%s last=%+v scratch=%s", c.MemberID, last, h.f.root)
}

// modelRepairOpenCode makes a private app home because this scenario changes settings.
// Credentials are copied by SQLite backup, never printed; no model turn is sent.
// The source app and every live room are untouched.
func modelRepairOpenCode(t *testing.T) (*managedRealHost, string, *string) {
	t.Helper()
	f := newFixture(t)
	nativeHome := filepath.Join(f.root, "native-home")
	t.Cleanup(func() {
		_, _, _ = f.run("stop", "--force")
		if raw, err := os.ReadFile(filepath.Join(f.root, "native.jsonl")); err == nil && strings.Contains(string(raw), `"kind": "prompt"`) {
			t.Error("model-free oracle: a native prompt was attempted and blocked")
		}
		if err := os.RemoveAll(nativeHome); err != nil {
			t.Errorf("cleanup private native home: %v", err)
		}
	})
	cmd := exec.Command("python3", "-c", `import sqlite3,pathlib,sys
p=pathlib.Path(sys.argv[1])/'.local/share/opencode';p.mkdir(parents=True,mode=0o700)
s=sqlite3.connect('file:/home/foo/.local/share/opencode/opencode.db?mode=ro',uri=True)
d=sqlite3.connect(p/'opencode.db');s.backup(d);s.close()
d.execute("INSERT INTO credential(id,integration_id,label,value,active,time_created,time_updated) VALUES (?,?,?,?,?,?,?)", ('cred_model_repairfixture','anthropic','model-repair model-free fixture','{"type":"key","key":"sk-ant-model-repair-model-free-only"}',1,1,1))
d.commit();d.close()
(p/'opencode.db').chmod(0o600)
`, nativeHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture private native backup: %v %s", err, out)
	}
	// Every app-specific location is scratch-owned. The wrapper only sets paths;
	// all native API answers remain real.
	wrapper := filepath.Join(f.root, "opencode-relay")
	relay, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/model-repair/native.py"))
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
	f.must("connector", "opencode", "install")
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"opencode_binary": wrapper, "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "recovery_warning_ms": 5000})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	f.writeCfg("templates.json", `{"model-repair-oc":{"adapter":"opencode-service","sandbox":"danger-full-access"}}`)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &managedRealHost{f: f, owner: f.operator()}
	var chosen string
	var chosenEffort *string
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
					if strings.HasPrefix(m.Model, "anthropic/") {
						chosen = m.Model
						if len(m.Efforts) > 0 {
							e := m.Efforts[0]
							chosenEffort = &e
						}
						return true
					}
				}
			}
		}
		return false
	}, "real OpenCode's enabled catalog in private home")
	return h, chosen, chosenEffort
}

// creates and stops a real worker on a synthetic native credential, then
// Disconnects that provider in the private app home. No host row is seeded.
func TestModelRepairMissingModel(t *testing.T) {
	h, listed, initialEffort := modelRepairOpenCode(t)
	res := h.f.do("POST", "/v1/workers", h.owner, map[string]any{"kind": "create", "idempotency_key": "model-repair-create", "args": map[string]any{"host": h.hostID, "template": "model-repair-oc", "folder": h.f.project, "model": listed, "effort": initialEffort, "display_name": "model-repair-opencode", "description": "", "autocompact": "auto"}})
	var c managedCreated
	res.decode(t, &c)
	if res.Status != 201 || c.MemberID == "" {
		t.Fatalf("fixture create: %d %s", res.Status, res.Body)
	}
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 60*time.Second); cmd.State != "done" {
		t.Fatalf("fixture create: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 60*time.Second)
	initial, err := os.ReadFile(filepath.Join(h.f.root, "native.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var sessionID string
	for _, line := range strings.Split(string(initial), "\n") {
		var e struct {
			Kind    string `json:"kind"`
			Session string `json:"session"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Kind == "session" && e.Session != "" {
			sessionID = e.Session
		}
	}
	if sessionID == "" {
		t.Fatal("fixture: real worker session was not recorded")
	}
	if os.Getenv("MODEL_REPAIR_DRY_RUN") == "1" {
		t.Logf("dry run: real host and OpenCode running without prompts; member=%s listed=%s scratch=%s", c.MemberID, listed, h.f.root)
		return
	}
	h.f.must("agent", "stop", c.MemberID, "--json")
	h.waitState(c.MemberID, "stopped", 30*time.Second)
	h.f.down()
	// Disconnect only the fixture's synthetic provider in the stopped private
	// native store. The owner's copied active provider remains available.
	cmd := exec.Command("python3", "-c", `import sqlite3,sys
s=sqlite3.connect(sys.argv[1]);s.execute("DELETE FROM credential WHERE id='cred_model_repairfixture'");s.commit();s.close()
`, filepath.Join(h.f.root, "native-home", ".local", "share", "opencode", "opencode.db"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("disconnect scratch provider: %v %s", err, out)
	}
	h.f.up()
	h.owner = h.f.operator()
	h.f.waitFor(30*time.Second, func() bool { return h.llWorker(c.MemberID).State == "stopped" }, "host reattached stopped worker")
	h.f.must("agent", "start", c.MemberID, "--json")
	want := "OpenCode no longer offers the model " + listed + ". Change the model, then press Start."
	var last llWorker
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		last = h.llWorker(c.MemberID)
		if last.State == "needs_you" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Prove the intended native precondition on the managed launch, rather than
	// misclassifying a fixture/configuration failure as fail-first proof.
	observations, err := os.ReadFile(filepath.Join(h.f.root, "native.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	managed := map[int]bool{}
	providerAbsent := false
	for _, line := range strings.Split(string(observations[len(initial):]), "\n") {
		var e struct {
			Kind        string   `json:"kind"`
			PID         int      `json:"pid"`
			MCP         []string `json:"configured_mcp"`
			Providers   []string `json:"enabled_providers"`
			Credentials int      `json:"active_credentials"`
			Models      int      `json:"enabled_models"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if e.Kind == "child" {
			for _, name := range e.MCP {
				if name == "teamup" {
					managed[e.PID] = true
				}
			}
		}
		if e.Kind == "catalog" && managed[e.PID] && e.Credentials > 0 && e.Models > 0 {
			found := false
			for _, provider := range e.Providers {
				if provider == "anthropic" {
					found = true
				}
			}
			if !found {
				providerAbsent = true
			}
		}
	}
	if !providerAbsent {
		t.Fatal("fixture: managed native catalog did not prove missing provider with another active credential")
	}
	if last.State != "needs_you" || last.Reason == nil || *last.Reason != want {
		t.Fatalf("want needs_you %q; got %+v", want, last)
	}
	// Select a different model from the remaining native provider.
	var repaired string
	h.f.waitFor(45*time.Second, func() bool {
		var hosts struct {
			Hosts []struct {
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
		r := h.f.do("GET", "/v1/hosts", h.owner, nil)
		if json.Unmarshal(r.Body, &hosts) != nil {
			return false
		}
		for _, host := range hosts.Hosts {
			for _, a := range host.Report.Adapters {
				if a.Adapter != "opencode-service" {
					continue
				}
				for _, m := range a.Models {
					if m.Model != listed && strings.HasPrefix(m.Model, "opencode/") && len(m.Efforts) == 0 {
						repaired = m.Model
						return true
					}
				}
			}
		}
		return false
	}, "a different native listed model for repair")
	// Apply a real listed pair without waking; Start then uses the row's pair.
	beforeRepair, err := os.ReadFile(filepath.Join(h.f.root, "native.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	modelRepairRepairPage(t, h, c.MemberID, listed, repaired, "OpenCode no longer offers the model "+listed+". Change the model, then press Start.")
	if w := h.llWorker(c.MemberID); w.State != "needs_you" {
		t.Fatalf("model change woke worker: %+v", w)
	}
	h.f.must("agent", "start", c.MemberID, "--json")
	h.f.waitFor(60*time.Second, func() bool { return h.llWorker(c.MemberID).idle() }, "restarted running idle")
	if w := h.worker(c.MemberID); w.Model == nil || *w.Model != repaired {
		t.Fatalf("row model: %+v", w)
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
			Kind    string `json:"kind"`
			Session string `json:"session"`
			Model   struct {
				ID       string `json:"id"`
				Provider string `json:"providerID"`
			} `json:"model"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Kind == "session" && event.Session == sessionID && event.Model.Provider+"/"+event.Model.ID == repaired {
			matched = true
		}
	}
	if !matched {
		t.Fatal("real GET /api/session/<id> never reported repaired native model")
	}
	t.Logf("member=%s listed=%s scratch=%s; no mail or native prompt sent", c.MemberID, listed, h.f.root)
}
