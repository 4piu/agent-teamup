package processfacts

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// A helper is recognised by its exact executable, in either proxy mode, with or without a baseline; an argv0 that
// merely names Teamup and a row whose executable cannot be read are never helpers.
func TestHelpersAreClassifiedByExactExecutable(t *testing.T) {
	binding := "bnd_0123456789abcdefghijklmnop"
	work := "/work/a"
	const manager, core = "/opt/teamup/teamup-session-manager", "/work/a/.teamup/programs/core/teamup-core"
	reader := fixtureReader{boot: time.Now().Add(-time.Hour).UTC(), rows: []rawProcess{
		{pid: 10, ppid: 1, start: 100, argv: "harness", cwd: work, environ: env(binding)},
		{pid: 11, ppid: 10, start: 110, argv: "teamup-session-manager proxy", exe: manager, cwd: work},
		{pid: 12, ppid: 10, start: 120, argv: "teamup-session-manager proxy-claude", exe: manager, cwd: work},
		{pid: 13, ppid: 10, start: 130, argv: "teamup-core mcp", exe: core, cwd: work},
		{pid: 14, ppid: 10, start: 140, argv: "teamup-session-manager proxy", exe: "/tmp/evil/node", cwd: work},
		{pid: 15, ppid: 10, start: 150, argv: "teamup-session-manager proxy", exe: "", cwd: work},
		{pid: 16, ppid: 10, start: 160, argv: "sleep 100", exe: "/usr/bin/sleep", cwd: work},
	}}
	target := []Target{{BindingID: binding, Workspace: work, Adapter: "claude", Version: "none", Root: nativeprocess.Identity{PID: 10, StartTicks: 100}}}
	for name, baselines := range map[string]Baselines{"no baseline": nil, "with baseline": {BaselineKey("claude", "none"): {Version: "none"}}} {
		t.Run(name, func(t *testing.T) {
			got, err := Scanner{Reader: reader, Baselines: baselines, HelperExecutables: []string{manager, core}}.Scan(target)
			if err != nil {
				t.Fatal(err)
			}
			class := map[int]string{}
			for _, row := range got[binding].Rows {
				class[row.PID] = row.Class
			}
			for pid, want := range map[int]string{11: "helper", 12: "helper", 13: "helper", 14: "", 15: "", 16: ""} {
				if want == "" {
					if class[pid] == "helper" {
						t.Fatalf("pid %d was classified as a helper", pid)
					}
				} else if class[pid] != want {
					t.Fatalf("pid %d class = %q, want %q", pid, class[pid], want)
				}
			}
			if baselines == nil && (class[15] != "unclassified" || class[14] != "unclassified") {
				t.Fatalf("non-helpers without a baseline: %v", class)
			}
			if got[binding].Totals.Helpers != 3 {
				t.Fatalf("helpers = %d", got[binding].Totals.Helpers)
			}
		})
	}
}

func TestCanonicalExecutableFollowsLinks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if got, err := CanonicalExecutable(link); err != nil || got != real {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := CanonicalExecutable(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing executable resolved")
	}
}

// A process whose argv matches a baseline helper rule exactly, and whose parent matches too, is still not a helper
// when it names a Teamup program but is not one by executable; a harness's own helper rule keeps working.
func TestAMatchingBaselineRuleNeverMakesATeamupHelper(t *testing.T) {
	binding := "bnd_0123456789abcdefghijklmnop"
	baseline := Baseline{Adapter: "claude", Version: "none", ModelFree: true, Helpers: []Rule{
		{Argv: "<id> proxy"}, {Argv: "<id> proxy-claude", ParentArgv: "harness"}, {Argv: "/usr/local/bin/teamup-core proxy"}, {Argv: "copilot-helper --acp"}}}
	reader := fixtureReader{boot: time.Now().Add(-time.Hour).UTC(), rows: []rawProcess{
		{pid: 10, ppid: 1, start: 100, argv: "harness", cwd: "/work", environ: env(binding)},
		{pid: 11, ppid: 10, start: 110, argv: "teamup-session-manager proxy", exe: "/tmp/evil/node", cwd: "/work"},
		{pid: 12, ppid: 10, start: 120, argv: "teamup-session-manager proxy-claude", exe: "/tmp/evil/node", cwd: "/work"},
		{pid: 13, ppid: 10, start: 130, argv: "/usr/local/bin/teamup-core proxy", exe: "/tmp/evil/node", cwd: "/work"},
		{pid: 14, ppid: 10, start: 140, argv: "copilot-helper --acp", exe: "/opt/copilot", cwd: "/work"}}}
	target := []Target{{BindingID: binding, Workspace: "/work", Adapter: "claude", Version: "none", Root: nativeprocess.Identity{PID: 10, StartTicks: 100}}}
	// The rules are written in their normalized form, so they really match these rows by baseline alone.
	for _, row := range reader.rows[1:4] {
		if !helperMatch(row, map[int]rawProcess{10: reader.rows[0]}, baseline, "", "/work") {
			t.Fatalf("pid %d does not match a baseline rule: the fixture is not adversarial", row.pid)
		}
	}
	got, err := Scanner{Reader: reader, Baselines: Baselines{BaselineKey("claude", "none"): baseline}, HelperExecutables: []string{"/opt/teamup/teamup-session-manager"}}.Scan(target)
	if err != nil {
		t.Fatal(err)
	}
	class := map[int]string{}
	for _, row := range got[binding].Rows {
		class[row.PID] = row.Class
	}
	if class[11] == "helper" || class[12] == "helper" || class[13] == "helper" || class[14] != "helper" {
		t.Fatalf("classes = %v", class)
	}
}
