package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	teamupantigravity "github.com/4piu/agent-teamup/internal/connectors/antigravity"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/opencodebootstrap"
)

func TestDiagnosticsReportsExactInstalledProfilesWithoutMutation(t *testing.T) {
	root := t.TempDir()
	initialized, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	configRoot := filepath.Join(t.TempDir(), "config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	configPath := filepath.Join(initialized.Root, ".teamup", "config", "settings.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"format_version":2,"on_demand":true}`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := filepath.Join(t.TempDir(), toolchain.ProgramName("teamup"))
	codexPath := filepath.Join(t.TempDir(), toolchain.ProgramName("codex"))
	codexPlan, err := codex.PlanBootstrap(root, manager, codexPath, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := codex.ApplyBootstrap(codexPlan); err != nil {
		t.Fatal(err)
	}
	claudePlan, err := claude.PlanBootstrap(root, manager, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := claude.ApplyBootstrap(claudePlan); err != nil {
		t.Fatal(err)
	}
	copilotPlan, err := copilot.PlanBootstrap(root, manager, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := copilot.ApplyBootstrap(root, copilotPlan); err != nil {
		t.Fatal(err)
	}
	opencodePlan, err := opencodebootstrap.PlanBootstrap(root, manager, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := opencodebootstrap.ApplyBootstrap(root, opencodePlan); err != nil {
		t.Fatal(err)
	}

	launcher := filepath.Join(t.TempDir(), toolchain.ProgramName("teamup"))
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", launcher)
	antigravityPlan, err := teamupantigravity.PlanInstall(root, home, launcher, initialized.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := teamupantigravity.ApplySetup(antigravityPlan); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "harness-invoked")
	fakeBin := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "copilot"} {
		script := "#!/bin/sh\nprintf invoked > " + marker + "\n"
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(root)
	before := snapshotTrees(t, root)

	code, stdout, stderr := invoke(t, []string{"check", "--json"}, nil)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	var report diagnosticsReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode diagnostics: %v; output=%q", err, stdout)
	}
	// Evidence is presented as native routes, not the removed method catalog.
	for _, legacy := range []string{`"methods"`, `"method_id"`, `"contract_version"`} {
		if strings.Contains(stdout, legacy) {
			t.Fatalf("diagnostics JSON still contains legacy key %s: %s", legacy, stdout)
		}
	}
	if !strings.Contains(stdout, `"native_routes":[{"route":`) {
		t.Fatalf("diagnostics JSON lacks native_routes[].route: %s", stdout)
	}
	if report.SchemaVersion != 1 || report.Operation != "diagnostics" || report.Outcome != "succeeded" ||
		!report.Project.Detected || report.Project.ProjectID != initialized.Binding.ProjectID {
		t.Fatalf("report header = %#v", report)
	}
	if len(report.Connectors) != 5 || report.Connectors[0].AdapterID != teamupantigravity.ByocAdapterID ||
		report.Connectors[1].AdapterID != claude.AdapterID ||
		report.Connectors[2].AdapterID != codex.AdapterID || report.Connectors[3].AdapterID != copilot.AdapterID ||
		report.Connectors[4].AdapterID != teamupopencode.AdapterID {
		t.Fatalf("connector order = %#v", report.Connectors)
	}
	for _, connector := range report.Connectors {
		expectedRoutes := 0
		if connector.AdapterID == claude.AdapterID {
			expectedRoutes = 0
		}
		expectedStatus := "passing"
		if connector.AdapterID == codex.AdapterID {
			expectedStatus = "own-session landing verified (P4b-own); managed route staged to P6-2a"
		}
		if connector.AdapterID == copilot.AdapterID {
			expectedRoutes = 1
			expectedStatus = "enqueue receipt verified on Copilot 1.0.105 (probes C and E)"
			if connector.Surface != "foreground root sessions; mail is queued with session.send" {
				t.Fatalf("Copilot surface = %q", connector.Surface)
			}
		}
		if connector.AdapterID == claude.AdapterID {
			expectedStatus = "landing verified (P4a-2, P6-1)"
		}
		if connector.AdapterID == teamupopencode.AdapterID {
			expectedRoutes, expectedStatus = 0, "own-session landing verified (P4d-own); managed route staged to P6-3"
		}
		if connector.AdapterID == teamupantigravity.ByocAdapterID {
			expectedRoutes, expectedStatus = 2, "probe verified (AT-345)"
			if connector.PermissionRule == nil || !connector.PermissionRule.Present ||
				connector.PermissionRule.File != teamupantigravity.UserSettingsPath(home) {
				t.Fatalf("Antigravity permission rule = %#v", connector.PermissionRule)
			}
		}
		if connector.InstallState != "installed" ||
			connector.EvidenceStatus != expectedStatus || len(connector.NativeRoutes) != expectedRoutes {
			t.Fatalf("connector evidence = %#v", connector)
		}
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("diagnostics executed a harness: %v", err)
	}
	if after := snapshotTrees(t, root); !reflect.DeepEqual(after, before) {
		t.Fatalf("diagnostics mutated inspected trees\nbefore=%#v\nafter=%#v", before, after)
	}

	code, human, stderr := invoke(t, []string{"check"}, nil)
	if code != ExitOK || stderr != "" {
		t.Fatalf("human exit=%d stderr=%q", code, stderr)
	}
	for _, expected := range []string{
		"Teamup diagnostics (schema 1)", "Project: " + initialized.Binding.ProjectID,
		"teamup.claude/1: install installed",
		"Claude Code 2.1.288 on linux/amd64",
		"teamup.codex/1: install installed",
		"Codex CLI 0.153.4 on linux/amd64",
		"teamup.copilot/1: install installed",
		"GitHub Copilot CLI 1.0.86 on linux/amd64", "Native route: copilot/enqueue —",
		"teamup.opencode/1: install installed",
		"OpenCode 2.0.22 on linux/amd64", "persistent root-session project plugin",
		"teamup.antigravity/1: install installed",
		"Antigravity 1.5.19 on linux/amd64",
		"Native route: tmux — A Teamup hook saw the batch header in the prompt Antigravity started.",
		"Native route: hooks — A Teamup hook saw Antigravity run the injected mail.",
		"  Permission rule: mcp(teamup/*) in " + teamupantigravity.UserSettingsPath(home),
	} {
		if !strings.Contains(human, expected) {
			t.Fatalf("human output missing %q: %q", expected, human)
		}
	}
	if strings.Contains(human, "Method:") || strings.Contains(human, " v1 —") {
		t.Fatalf("human output still uses method-catalog wording: %q", human)
	}
	if strings.Contains(human, root) || strings.Contains(human, configRoot) {
		t.Fatalf("human output exposed a local path: %q", human)
	}
}

func TestDiagnosticsOutsideProjectIsRedactedAndCreatesNothing(t *testing.T) {
	secret := "diagnostic-secret-do-not-print"
	root, err := os.MkdirTemp("", secret+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	configRoot := filepath.Join(root, "absent-config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Chdir(root)

	code, stdout, stderr := invoke(t, []string{"check", "--json"}, nil)
	if code != ExitNotFoundConflict || stderr != "teamup: diagnostics: no valid Teamup project was detected\n" {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	var report diagnosticsReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	if report.Outcome != "failed" || report.Project.Detected || len(report.Connectors) != 5 {
		t.Fatalf("outside-project report = %#v", report)
	}
	for _, connector := range report.Connectors {
		if connector.InstallState != "unknown" {
			t.Fatalf("outside-project connector = %#v", connector)
		}
	}
	if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) {
		t.Fatalf("diagnostics exposed sentinel: stdout=%q stderr=%q", stdout, stderr)
	}
	if _, err := os.Lstat(configRoot); !os.IsNotExist(err) {
		t.Fatalf("diagnostics created XDG state: %v", err)
	}
}

func TestDiagnosticsDoesNotReadMalformedRuntimeConfig(t *testing.T) {
	root := t.TempDir()
	initialized, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	configRoot := filepath.Join(t.TempDir(), "config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configPath := filepath.Join(initialized.Root, ".teamup", "config", "settings.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := "authorization-secret-do-not-print"
	if err := os.WriteFile(configPath, []byte(`{"format_version":2,"on_demand":true,"`+secret+`":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	code, stdout, stderr := invoke(t, []string{"check", "--json"}, nil)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	var report diagnosticsReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Project.Detected {
		t.Fatalf("project omitted: %#v", report.Project)
	}
	if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) || strings.Contains(stdout, configRoot) {
		t.Fatalf("diagnostics leaked malformed input: stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestDiagnosticsUsageAndWriteFailure(t *testing.T) {
	code, stdout, stderr := invoke(t, []string{"check", "--bad"}, nil)
	if code != ExitUsage || stdout != "" || stderr != "teamup: usage: teamup check [--json]\n" {
		t.Fatalf("bad args exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var errorsOut strings.Builder
	code = Run([]string{"check", "--json"}, nil, failingWriter{}, &errorsOut)
	if code != ExitFailure || errorsOut.String() != "teamup: diagnostics: could not write output\n" {
		t.Fatalf("write failure exit=%d stderr=%q", code, errorsOut.String())
	}
}

type treeEntry struct {
	Mode    os.FileMode
	Size    int64
	ModTime int64
	Digest  [sha256.Size]byte
}

func snapshotTrees(t *testing.T, roots ...string) map[string]treeEntry {
	t.Helper()
	result := make(map[string]treeEntry)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if runtime.GOOS == "windows" && entry.IsDir() {
				// A parent directory's index can cache the previous time for
				// a child. Read the child's own metadata through its handle.
				dir, err := os.Open(path)
				if err != nil {
					return err
				}
				info, err = dir.Stat()
				closeErr := dir.Close()
				if err != nil {
					return err
				}
				if closeErr != nil {
					return closeErr
				}
			}
			value := treeEntry{Mode: info.Mode(), Size: info.Size(), ModTime: info.ModTime().UnixNano()}
			if info.Mode().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				value.Digest = sha256.Sum256(data)
			}
			result[path] = value
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}

func TestDiagnosticsAntigravityStatesAndRuleLine(t *testing.T) {
	root := t.TempDir()
	initialized, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", "")
	t.Setenv("PATH", t.TempDir()) // no launcher on PATH: the setup points to `teamup`
	t.Chdir(root)
	ruleLine := func() (string, string) {
		_, human, _ := invoke(t, []string{"check"}, nil)
		for _, line := range strings.Split(human, "\n") {
			if strings.Contains(line, "Permission rule:") {
				return line, human
			}
		}
		t.Fatalf("no rule line: %q", human)
		return "", ""
	}
	line, human := ruleLine()
	if line != "  Permission rule: missing from "+teamupantigravity.UserSettingsPath(home) || !strings.Contains(human, "teamup.antigravity/1: install not_installed") {
		t.Fatalf("not installed: %q", human)
	}
	plan, err := teamupantigravity.PlanInstall(root, home, "teamup", initialized.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := teamupantigravity.ApplySetup(plan); err != nil {
		t.Fatal(err)
	}
	line, human = ruleLine()
	if line != "  Permission rule: mcp(teamup/*) in "+teamupantigravity.UserSettingsPath(home) || !strings.Contains(human, "teamup.antigravity/1: install installed") {
		t.Fatalf("installed: %q", human)
	}
	if err := os.WriteFile(teamupantigravity.UserSettingsPath(home), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line, human = ruleLine()
	if !strings.HasPrefix(line, "  Permission rule: missing from ") || !strings.Contains(human, "teamup.antigravity/1: install invalid") {
		t.Fatalf("rule removed: %q", human)
	}
}
