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

// real Claude Code, Copilot and OpenCode, no
// prompt. Within 30 s of a worker running, its report carries the windows
// (OpenCode: three slots; Copilot: premium requests) and Claude's context, and
// no app records a model turn. Native sessions the run created are removed.

type usageWindowsDoc struct {
	Worker *struct {
		State  string `json:"state"`
		Limits []struct {
			BucketID    string   `json:"bucket_id"`
			Slot        string   `json:"slot"`
			Kind        string   `json:"kind"`
			UsedPercent *float64 `json:"used_percent"`
			ResetsAt    *string  `json:"resets_at"`
			Source      string   `json:"source"`
			Historical  bool     `json:"historical"`
		} `json:"limits"`
		Context *struct {
			UsedTokens   int `json:"used_tokens"`
			WindowTokens int `json:"window_tokens"`
		} `json:"context"`
	} `json:"worker"`
}

func usageWindowsModels(h *managedRealHost, adapter string) []string {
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
			if a.Adapter != adapter {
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

// usageWindowsSessions lists native session files of Claude Code and Copilot that name
// the scratch project folder and were written since start.
func usageWindowsSessions(t *testing.T, home, project string, start time.Time) (paths []string) {
	t.Helper()
	for _, root := range []string{filepath.Join(home, ".claude/projects"), filepath.Join(home, ".copilot/session-state")} {
		_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || info.ModTime().Before(start) || info.Size() > 8<<20 {
				return nil
			}
			if raw, e := os.ReadFile(p); e == nil && strings.Contains(string(raw), project) {
				paths = append(paths, p)
			}
			return nil
		})
	}
	return paths
}

func TestUsageWindowsAndContext(t *testing.T) {
	start := time.Now().Add(-2 * time.Second)
	f := newFixture(t)
	nativeHome := filepath.Join(f.root, "native-home")
	t.Cleanup(func() {
		_, _, _ = f.run("stop", "--force")
		_ = os.RemoveAll(nativeHome)
	})
	// OpenCode runs against a private copy of the owner's app database (Go sign-in).
	cmd := exec.Command("python3", "-c", `import sqlite3,pathlib,sys
p=pathlib.Path(sys.argv[1])/'.local/share/opencode';p.mkdir(parents=True,mode=0o700)
s=sqlite3.connect('file:/home/foo/.local/share/opencode/opencode.db?mode=ro',uri=True)
d=sqlite3.connect(p/'opencode.db');s.backup(d);s.close();d.close()
(p/'opencode.db').chmod(0o600)
`, nativeHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture private native backup: %v %s", err, out)
	}
	relay, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/model-refusal/native.py"))
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(f.root, "opencode-relay")
	if err := os.WriteFile(wrapper, relay, 0700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]string{"home": nativeHome})
	if err := os.WriteFile(filepath.Join(f.root, "native-config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	// Claude Code and Copilot run from the same private home with copies of the
	// owner's sign-ins (standing permission, AGENTS §7); wrappers point each app at it.
	realHome, _ := os.UserHomeDir()
	copyPrivate := func(src, dst string) {
		raw, err := os.ReadFile(filepath.Join(realHome, src))
		if err != nil {
			t.Fatalf("fixture sign-in copy %s: %v", src, err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(nativeHome, dst)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nativeHome, dst), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	copyPrivate(".claude/.credentials.json", ".claude/.credentials.json")
	copyPrivate(".copilot/config.json", ".copilot/config.json")
	if err := os.WriteFile(filepath.Join(nativeHome, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	wrap := func(name, real string) string {
		p := filepath.Join(f.root, name)
		script := "#!/bin/sh\nunset XDG_CONFIG_HOME XDG_DATA_HOME XDG_STATE_HOME XDG_RUNTIME_DIR XDG_CACHE_HOME\nexport HOME=" + nativeHome + "\nexec " + real + " \"$@\"\n"
		if err := os.WriteFile(p, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	claudeBin := wrap("claude-private", "/usr/bin/claude")
	copilotBin := wrap("copilot-private", filepath.Join(realHome, ".bun/bin/copilot"))
	f.must("connector", "opencode", "install")
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"opencode_binary": wrapper, "claude_binary": claudeBin, "codex_binary": "/bin/false", "copilot_binary": copilotBin, "recovery_warning_ms": 5000})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	f.writeCfg("templates.json", `{"usage-windows-oc":{"adapter":"opencode-service","sandbox":"danger-full-access"},"usage-windows-cp":{"adapter":"copilot-acp","sandbox":"danger-full-access"},"usage-windows-cl":{"adapter":"claude-stream-json"}}`)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "0", "fetch_interval_ms", "2000"))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &managedRealHost{f: f, owner: f.operator()}
	var oc, cp, cl []string
	f.waitFor(90*time.Second, func() bool {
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
		oc, cp, cl = usageWindowsModels(h, "opencode-service"), usageWindowsModels(h, "copilot-acp"), usageWindowsModels(h, "claude-stream-json")
		return len(oc) > 0 && len(cp) > 0 && len(cl) > 0
	}, "the real catalogs of OpenCode, Copilot and Claude Code")

	// The owner's project root carries an untracked Copilot extension (.github/extensions/teamup);
	// the temporary quota process must not load it as a new room member or session.
	ext, err := os.ReadFile("/home/foo/Documents/Project/agent-teamup/.github/extensions/teamup/extension.mjs")
	if err != nil {
		t.Fatalf("fixture: the Teamup Copilot extension: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(f.project, ".github/extensions/teamup"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.project, ".github/extensions/teamup/extension.mjs"), ext, 0600); err != nil {
		t.Fatal(err)
	}
	memberIDs := func() map[string]bool {
		var doc struct {
			Members []struct {
				ID string `json:"id"`
			} `json:"members"`
		}
		f.do("GET", "/v1/snapshot", h.owner, nil).decode(t, &doc)
		ids := map[string]bool{}
		for _, m := range doc.Members {
			ids[m.ID] = true
		}
		return ids
	}
	baseline := memberIDs()
	if len(baseline) == 0 {
		t.Fatal("fixture: member list is empty")
	}

	pick := func(models []string, prefer string) (string, any) {
		for _, m := range models {
			if strings.Contains(m, prefer) {
				return modelRefusalSplit(m)
			}
		}
		return modelRefusalSplit(models[0])
	}
	type spec struct {
		name, template, prefer string
		models                 []string
	}
	members := map[string]string{}
	for _, s := range []spec{{"oc", "usage-windows-oc", "opencode-go/", oc}, {"cp", "usage-windows-cp", "", cp}, {"cl", "usage-windows-cl", "haiku", cl}} {
		model, effort := pick(s.models, s.prefer)
		res := f.do("POST", "/v1/workers", h.owner, map[string]any{"kind": "create", "idempotency_key": "usage-windows-" + s.name, "args": map[string]any{"host": h.hostID, "template": s.template, "folder": f.project, "model": model, "effort": effort, "display_name": "usage-windows-" + s.name, "description": "", "autocompact": "auto"}})
		var c managedCreated
		res.decode(t, &c)
		if res.Status != 201 || c.MemberID == "" {
			t.Fatalf("fixture create %s: %d %s", s.name, res.Status, res.Body)
		}
		if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 60*time.Second); cmd.State != "done" {
			t.Fatalf("fixture create %s: %+v", s.name, cmd)
		}
		members[s.name] = c.MemberID
		t.Logf("%s member=%s model=%s", s.name, c.MemberID, model)
	}

	doc := func(name string) usageWindowsDoc {
		var d usageWindowsDoc
		f.do("GET", "/v1/members/"+members[name], h.owner, nil).decode(t, &d)
		return d
	}
	for name, id := range members {
		f.waitFor(60*time.Second, func() bool { return h.llWorker(id).idle() }, name+" worker running and idle")
	}
	running := time.Now()
	deadline := running.Add(30 * time.Second)
	got := map[string]time.Duration{}
	var last = map[string]usageWindowsDoc{}
	for time.Now().Before(deadline) && len(got) < 3 {
		for name := range members {
			if _, ok := got[name]; ok {
				continue
			}
			d := doc(name)
			last[name] = d
			if d.Worker == nil {
				continue
			}
			switch name {
			case "oc":
				slots := map[string]bool{}
				for _, l := range d.Worker.Limits {
					if l.BucketID == "opencode-go" && l.UsedPercent != nil && l.ResetsAt != nil {
						slots[l.Slot] = true
					}
				}
				if slots["rolling"] && slots["weekly"] && slots["monthly"] {
					got[name] = time.Since(running)
				}
			case "cp":
				for _, l := range d.Worker.Limits {
					if l.BucketID == "copilot" && l.Slot == "premium_interactions" && l.UsedPercent != nil && l.ResetsAt != nil {
						got[name] = time.Since(running)
					}
				}
			case "cl":
				if c := d.Worker.Context; c != nil && c.UsedTokens > 0 && c.WindowTokens > 0 {
					got[name] = time.Since(running)
				}
			}
		}
		time.Sleep(time.Second)
	}
	for name := range members {
		raw, _ := json.Marshal(last[name].Worker)
		if at, ok := got[name]; ok {
			t.Logf("%s: report complete %.1fs after running·idle: %s", name, at.Seconds(), raw)
		} else {
			t.Errorf("%s report lacks its windows/context within 30 s of running·idle: %s", name, raw)
		}
	}

	// with the extension in the project root: no extra member, one Copilot session.
	after := memberIDs()
	for id := range after {
		if !baseline[id] && id != members["oc"] && id != members["cp"] && id != members["cl"] {
			t.Errorf("a quota read created an extra room member %s", id)
		}
	}
	if len(after) != len(baseline)+3 {
		t.Errorf("members: %d before, %d after; want exactly the three workers added", len(baseline), len(after))
	}
	var entries []os.DirEntry
	all, _ := os.ReadDir(filepath.Join(nativeHome, ".copilot/session-state"))
	for _, e := range all {
		if !strings.HasPrefix(e.Name(), ".") { // Copilot's own bookkeeping (.session-operation-locks) is no session
			entries = append(entries, e)
		}
	}
	if len(entries) != 1 {
		t.Errorf("Copilot session-state has %d entries; want exactly the worker's own", len(entries))
		for _, e := range entries {
			dir := filepath.Join(nativeHome, ".copilot/session-state", e.Name())
			files, _ := os.ReadDir(dir)
			var names []string
			for _, fi := range files {
				names = append(names, fi.Name())
			}
			ws, _ := os.ReadFile(filepath.Join(dir, "workspace.yaml"))
			ev, _ := os.ReadFile(filepath.Join(dir, "events.jsonl"))
			t.Logf("session-state/%s files=%v workspace=%q events_bytes=%d user_messages=%d", e.Name(), names, strings.ReplaceAll(string(ws), "\n", " | "), len(ev), strings.Count(string(ev), `"user.message"`))
			if keep := os.Getenv("USAGE_WINDOWS_EVIDENCE"); keep != "" {
				_ = os.MkdirAll(keep, 0700)
				_ = os.WriteFile(filepath.Join(keep, e.Name()+"-events.jsonl"), ev, 0600)
			}
		}
	}

	// No model turn in any app's record.
	if n := modelRefusalCount(t, f.root, "prompt"); n != 0 {
		t.Errorf("OpenCode saw %d prompt(s); want none", n)
	}
	for _, p := range usageWindowsSessions(t, nativeHome, f.project, start) {
		raw, _ := os.ReadFile(p)
		text := string(raw)
		// Copilot's own create  sends one turn, "Teamup created this
		// conversation. Reply with OK."; that single turn is not the quota read's.
		if n := strings.Count(text, `"user.message"`); strings.Contains(p, ".copilot/") && n == 1 && strings.Contains(text, "Teamup created this conversation. Reply with OK.") {
			t.Logf("native record %s: only Copilot's create turn", p)
			continue
		}
		for _, marker := range []string{`"type":"assistant"`, `"assistant.message"`, `"user.message"`, `"role":"assistant"`} {
			if strings.Contains(text, marker) {
				t.Errorf("native record %s holds a model turn (%s)", p, marker)
			}
		}
	}
	// Stop the workers, then remove the native sessions this run created.
	for _, id := range members {
		_, _, _ = f.run("agent", "stop", id, "--json")
	}
	time.Sleep(2 * time.Second)
	for _, p := range usageWindowsSessions(t, nativeHome, f.project, start) {
		t.Logf("removing native session file %s", p)
		if keep := os.Getenv("USAGE_WINDOWS_EVIDENCE"); keep != "" {
			if raw, err := os.ReadFile(p); err == nil {
				_ = os.MkdirAll(keep, 0700)
				_ = os.WriteFile(filepath.Join(keep, filepath.Base(filepath.Dir(p))+"-"+filepath.Base(p)), raw, 0600)
			}
		}
		dir := filepath.Dir(p)
		if strings.Contains(dir, ".copilot/session-state/") {
			_ = os.RemoveAll(dir)
		} else {
			_ = os.Remove(p)
		}
	}
}
