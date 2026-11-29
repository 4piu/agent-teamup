//go:build acceptance && p6one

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

// at346Models returns OpenCode's listed models from the real host report.
func at346Models(h *p6RealHost) []string {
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
		return nil
	}
	var out []string
	for _, host := range hosts.Hosts {
		for _, a := range host.Report.Adapters {
			if a.Adapter != "opencode-service" {
				continue
			}
			for _, m := range a.Models {
				e := ""
				if len(m.Efforts) > 0 {
					e = ":" + m.Efforts[0]
				}
				out = append(out, m.Model+e)
			}
		}
	}
	return out
}

func at346Count(t *testing.T, root, kind string) int {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(root, "native.jsonl"))
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		var e struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Kind == kind {
			n++
		}
	}
	return n
}

// at346Room starts a scratch room whose OpenCode runs on a private copy of the
// owner's app database, and returns once the host reports a first OpenCode model list.
func at346Room(t *testing.T) (*p6RealHost, *fixture, string, []string) {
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
d=sqlite3.connect(p/'opencode.db');s.backup(d);s.close();d.close()
(p/'opencode.db').chmod(0o600)
`, nativeHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture private native backup: %v %s", err, out)
	}
	wrapper := filepath.Join(f.root, "opencode-relay")
	relay, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/at346/native.py"))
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
	f.writeCfg("templates.json", `{"at346-oc":{"adapter":"opencode-service","sandbox":"danger-full-access"}}`)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "0", "fetch_interval_ms", "2000"))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &p6RealHost{f: f, owner: f.operator()}
	var models []string
	f.waitFor(60*time.Second, func() bool {
		var hosts struct {
			Hosts []struct {
				ID string `json:"host_id"`
			} `json:"hosts"`
		}
		r := f.do("GET", "/v1/hosts", h.owner, nil)
		if json.Unmarshal(r.Body, &hosts) != nil || len(hosts.Hosts) != 1 {
			return false
		}
		h.hostID = hosts.Hosts[0].ID
		models = at346Models(h)
		return len(models) > 0
	}, "real OpenCode's catalog in the private home")
	return h, f, nativeHome, models
}

// A-1 (OQ-2, OQ-3): the real route; prompts reach the real app.
func TestAT346A1ModelRefused(t *testing.T) {
	h, f, _, models := at346Room(t)
	// Models come as "provider/model" or "provider/model:effort". The refused
	// model is a pay-as-you-go one (the report's glm-5.3 by default); the repair
	// target is an OpenCode Go model when listed, else a free listed model.
	refused, repaired := os.Getenv("AT346_MODEL"), ""
	for _, m := range models {
		if refused == "" && strings.HasPrefix(m, "opencode/glm-5.3:") {
			refused = m
		}
		if repaired == "" && strings.HasPrefix(m, "opencode-go/") {
			repaired = m
		}
	}
	for _, m := range models {
		if repaired == "" && strings.HasPrefix(m, "opencode/") && strings.Contains(m, "-free") && !strings.Contains(m, ":") {
			repaired = m
		}
	}
	if refused == "" || repaired == "" {
		t.Fatalf("fixture: no refusable or repair model listed in %v", models)
	}
	refused, refusedEffort := at346Split(refused)
	repaired, repairedEffort := at346Split(repaired)
	if repairedEffort != nil {
		t.Fatalf("fixture: repair model %s needs an effort the page repair does not set", repaired)
	}

	res := f.do("POST", "/v1/workers", h.owner, map[string]any{"kind": "create", "idempotency_key": "at346-create", "args": map[string]any{"host": h.hostID, "template": "at346-oc", "folder": f.project, "model": refused, "effort": refusedEffort, "display_name": "at334-opencode", "description": "", "autocompact": "auto"}})
	var c p6Created
	res.decode(t, &c)
	if res.Status != 201 || c.MemberID == "" {
		t.Fatalf("fixture create: %d %s", res.Status, res.Body)
	}
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 60*time.Second); cmd.State != "done" {
		t.Fatalf("fixture create: %+v", cmd)
	}
	f.waitFor(60*time.Second, func() bool { return h.llWorker(c.MemberID).idle() }, "worker running and idle before the message")

	// A-1a: one message; the real app refuses the turn.
	m := f.post(f.sender(), f.channelID(f.operator()), c.MemberID, "at346: reply with the single word ok.", nil)
	var last llWorker
	f.waitFor(90*time.Second, func() bool {
		last = h.llWorker(c.MemberID)
		return last.State == "needs_you" || last.State == "limited"
	}, "the refused turn ends the worker's wait")
	prefix := "OpenCode refused the model " + refused + ": "
	const suffix = " Change the model, then press Start."
	if last.State != "needs_you" || last.Reason == nil {
		t.Fatalf("OQ-2: want needs_you with a reason; got %+v", last)
	}
	reason := *last.Reason
	if !strings.HasPrefix(reason, prefix) || !strings.HasSuffix(reason, suffix) {
		t.Fatalf("OQ-2: reason framing: %q", reason)
	}
	msg := strings.TrimSuffix(strings.TrimPrefix(reason, prefix), suffix)
	if !strings.Contains(msg, "Insufficient balance") || len([]rune(msg)) > 501 || !strings.ContainsAny(msg[len(msg)-1:], ".!?") && !strings.HasSuffix(msg, "…") {
		t.Errorf("OQ-2: message %q", msg)
	}

	// A-1b, A-1c: no relaunch, no second prompt, mail unseen.
	launches, prompts := at346Count(t, f.root, "launch"), at346Count(t, f.root, "prompt")
	time.Sleep(20 * time.Second)
	if l, p := at346Count(t, f.root, "launch"), at346Count(t, f.root, "prompt"); l != launches || p != prompts {
		t.Errorf("OQ-2: launches %d->%d prompts %d->%d after the refusal", launches, l, prompts, p)
	}
	if w := h.llWorker(c.MemberID); w.State != "needs_you" {
		t.Errorf("OQ-2: state drifted to %+v", w)
	}
	if at346Seen(f, m.ID, c.MemberID) {
		t.Error("OQ-2: refused mail was marked seen")
	}

	// A-1d: Start with the same model ends the same way.
	before := at346Count(t, f.root, "launch")
	f.must("worker", "start", c.MemberID, "--json")
	f.waitFor(60*time.Second, func() bool { return at346Count(t, f.root, "launch") > before }, "Start launches OpenCode again")
	f.waitFor(90*time.Second, func() bool { w := h.llWorker(c.MemberID); return w.State == "needs_you" || w.State == "limited" }, "second refusal")
	if w := h.llWorker(c.MemberID); w.State != "needs_you" || w.Reason == nil || *w.Reason != reason {
		t.Errorf("OQ-3: same-model Start: want same reason %q; got %+v", reason, w)
	}
	if at346Seen(f, m.ID, c.MemberID) {
		t.Error("OQ-3: mail seen after refused Start")
	}

	// A-1e: change to an OpenCode Go model, then Start.
	at334RepairPage(t, h, c.MemberID, refused, repaired, reason)
	if w := h.llWorker(c.MemberID); w.State != "needs_you" {
		t.Fatalf("OQ-3: model change woke worker: %+v", w)
	}
	f.must("worker", "start", c.MemberID, "--json")
	f.waitFor(90*time.Second, func() bool { return h.llWorker(c.MemberID).idle() }, "running idle on the Go model")
	f.waitFor(90*time.Second, func() bool { return at346Seen(f, m.ID, c.MemberID) }, "mail lands on the Go model")
	if w := h.worker(c.MemberID); w.Model == nil || *w.Model != repaired {
		t.Errorf("OQ-3: row model %+v want %s", w.Model, repaired)
	}
	t.Logf("member=%s refused=%s repaired=%s prompts=%d scratch=%s", c.MemberID, refused, repaired, at346Count(t, f.root, "prompt"), f.root)
}

func at346Seen(f *fixture, id, member string) bool {
	f.t.Helper()
	var shown struct {
		ReadState []struct {
			Member string  `json:"member_id"`
			Seen   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	res := f.do("GET", "/v1/messages/"+id, f.operator(), nil)
	if res.Status != 200 {
		return false
	}
	res.decode(f.t, &shown)
	for _, rs := range shown.ReadState {
		if rs.Member == member && rs.Seen != nil {
			return true
		}
	}
	return false
}

// at346Split cuts "provider/model:effort"; the effort is nil when absent.
func at346Split(v string) (string, any) {
	if m, e, ok := strings.Cut(v, ":"); ok {
		return m, e
	}
	return v, nil
}

// A-2 (MC-1): Add agent for OpenCode right after the session manager starts must
// list every opencode-go/ model that `opencode models` lists on the same machine.
// No model turn is sent. The list is read from the host's report, which is what
// the Add agent dialog offers; the first non-empty report is the one that counts.
func TestAT346A2CompleteModelList(t *testing.T) {
	h, _, _, first := at346Room(t)
	// Plain `opencode models` on the same machine and account (read-only list; a
	// private home cannot run it because the owner's managed service holds its port).
	cmd := exec.Command("/usr/bin/opencode", "models")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture: opencode models: %v", err)
	}
	var want []string
	for _, line := range strings.Split(string(out), "\n") {
		if m := strings.TrimSpace(line); strings.HasPrefix(m, "opencode-go/") {
			want = append(want, m)
		}
	}
	if len(want) == 0 {
		t.Fatal("fixture: the owner's account lists no opencode-go/ models; A-2 cannot run")
	}
	listed := func(models []string) map[string]bool {
		set := map[string]bool{}
		for _, m := range models {
			set[strings.SplitN(m, ":", 2)[0]] = true
		}
		return set
	}
	missing := func(models []string) (out []string) {
		set := listed(models)
		for _, m := range want {
			if !set[m] {
				out = append(out, m)
			}
		}
		return out
	}
	if m := missing(first); len(m) > 0 {
		t.Errorf("MC-1: first OpenCode model list lacks %d of %d opencode-go/ models, e.g. %v", len(m), len(want), m[:min(3, len(m))])
	}
	// A later read must not differ from the answer the dialog got.
	time.Sleep(5 * time.Second)
	if m := missing(at346Models(h)); len(m) > 0 {
		t.Errorf("MC-1: the model list five seconds later still lacks %d opencode-go/ models", len(m))
	}
	t.Logf("opencode models lists %d opencode-go/ models; first report listed %d models", len(want), len(first))
}
