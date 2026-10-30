package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/project"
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
	configPath := filepath.Join(initialized.Root, ".teamup", "config", "settings.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"format_version":2,"on_demand":true}`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	codexPlan, err := codex.PlanBootstrap(root, "/opt/teamup/bin/teamup", "/opt/codex/bin/codex", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := codex.ApplyBootstrap(codexPlan); err != nil {
		t.Fatal(err)
	}
	claudePlan, err := claude.PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := claude.ApplyBootstrap(claudePlan); err != nil {
		t.Fatal(err)
	}
	copilotPlan, err := copilot.PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := copilot.ApplyBootstrap(root, copilotPlan); err != nil {
		t.Fatal(err)
	}
	opencodePlan, err := opencodebootstrap.PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := opencodebootstrap.ApplyBootstrap(root, opencodePlan); err != nil {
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

	code, stdout, stderr := invoke(t, []string{"diagnostics", "--json"}, nil)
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
	if len(report.Connectors) != 4 || report.Connectors[0].AdapterID != claude.AdapterID ||
		report.Connectors[1].AdapterID != codex.AdapterID || report.Connectors[2].AdapterID != copilot.AdapterID ||
		report.Connectors[3].AdapterID != teamupopencode.AdapterID {
		t.Fatalf("connector order = %#v", report.Connectors)
	}
	for _, connector := range report.Connectors {
		expectedRoutes := 1
		if connector.AdapterID == claude.AdapterID {
			expectedRoutes = 3
		}
		expectedStatus := "passing"
		if connector.AdapterID == codex.AdapterID {
			expectedStatus = "historical native profile only; mailbox wake-up not live-verified"
		}
		if connector.AdapterID == copilot.AdapterID {
			expectedStatus = "enqueue receipt verified on Copilot 1.0.105 (probes C and E)"
			if connector.Surface != "foreground root sessions; mail is queued with session.send" {
				t.Fatalf("Copilot surface = %q", connector.Surface)
			}
		}
		if connector.AdapterID == claude.AdapterID {
			expectedStatus = "unit-tested wake routes; hook unread context observed live (no live wake-up run)"
		}
		if connector.AdapterID == teamupopencode.AdapterID {
			expectedRoutes, expectedStatus = 2, "source-verified (model-free; no live wake-up run)"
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

	code, human, stderr := invoke(t, []string{"diagnostics"}, nil)
	if code != ExitOK || stderr != "" {
		t.Fatalf("human exit=%d stderr=%q", code, stderr)
	}
	for _, expected := range []string{
		"Teamup diagnostics (schema 1)", "Project: " + initialized.Binding.ProjectID,
		"teamup.claude/1: install installed",
		"Claude Code 2.1.288 on linux/amd64", "Native route: claude/compatibility-submit —", "Native route: claude/queue-message —", "Native route: claude/session-message —",
		"teamup.codex/1: install installed",
		"Codex CLI 0.153.4 on linux/amd64", "Native route: codex/queue-wake —",
		"teamup.copilot/1: install installed",
		"GitHub Copilot CLI 1.0.86 on linux/amd64", "Native route: copilot/enqueue —",
		"teamup.opencode/1: install installed",
		"OpenCode 2.0.22 on linux/amd64", "persistent root-session project plugin",
		"Native route: opencode/queue-wake —", "Native route: opencode/steer-wake —",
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

	code, stdout, stderr := invoke(t, []string{"diagnostics", "--json"}, nil)
	if code != ExitNotFoundConflict || stderr != "teamup: diagnostics: no valid Teamup project was detected\n" {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	var report diagnosticsReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	if report.Outcome != "failed" || report.Project.Detected || len(report.Connectors) != 4 {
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

	code, stdout, stderr := invoke(t, []string{"diagnostics", "--json"}, nil)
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
	code, stdout, stderr := invoke(t, []string{"diagnostics", "--bad"}, nil)
	if code != ExitUsage || stdout != "" || stderr != "teamup: usage: teamup diagnostics [--json]\n" {
		t.Fatalf("bad args exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var errorsOut strings.Builder
	code = Run([]string{"diagnostics", "--json"}, nil, failingWriter{}, &errorsOut)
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
