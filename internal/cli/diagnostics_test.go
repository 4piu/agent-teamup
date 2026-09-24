package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func TestDiagnosticsReportsExactInstalledProfilesWithoutMutation(t *testing.T) {
	root := t.TempDir()
	initialized, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	configRoot := filepath.Join(t.TempDir(), "config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configPath, err := localruntime.ProjectConfigPath(initialized.Root, initialized.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"format_version":1,"on_demand":true,"agent_adapters":[{"adapter_id":"%s","adapter_version":"%s","subject_namespace":"%s"},{"adapter_id":"%s","adapter_version":"%s","subject_namespace":"%s"},{"adapter_id":"%s","adapter_version":"%s","subject_namespace":"%s"},{"adapter_id":"%s","adapter_version":"%s","subject_namespace":"%s"}]}`,
		claude.AdapterID, claude.AdapterVersion, claude.SubjectNamespace,
		codex.AdapterID, codex.AdapterVersion, codex.SubjectNamespace,
		copilot.AdapterID, copilot.AdapterVersion, copilot.SubjectNamespace,
		teamupopencode.AdapterID, teamupopencode.AdapterVersion, teamupopencode.SubjectNamespace)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	codexPlan, err := codex.PlanBootstrap(root, "/opt/teamup/bin/teamup", "/opt/codex/bin/codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := codex.ApplyBootstrap(codexPlan); err != nil {
		t.Fatal(err)
	}
	claudePlan, err := claude.PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if err := claude.ApplyBootstrap(claudePlan); err != nil {
		t.Fatal(err)
	}
	copilotPlan, err := copilot.PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if err := copilot.ApplyBootstrap(root, copilotPlan); err != nil {
		t.Fatal(err)
	}
	opencodePlan, err := teamupopencode.PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if err := teamupopencode.ApplyBootstrap(root, opencodePlan); err != nil {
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
		expectedMethods := 1
		if connector.AdapterID == claude.AdapterID {
			expectedMethods = 3
		}
		if connector.AdapterID == teamupopencode.AdapterID {
			expectedMethods = 3
		}
		if connector.InstallState != "installed" || connector.AuthorizationState != "authorized" ||
			connector.EvidenceStatus != "passing" || len(connector.Methods) != expectedMethods {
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
		"teamup.claude/1: install installed; authorization authorized",
		"Claude Code 2.1.278 on linux/amd64", "claude/queue-message v1", "claude/session-message v1", "claude/compatibility-submit v1",
		"teamup.codex/1: install installed; authorization authorized",
		"Codex CLI 0.153.4 on linux/amd64", "codex/queue-message v1",
		"teamup.copilot/1: install installed; authorization authorized",
		"GitHub Copilot CLI 1.0.86 on linux/amd64", "copilot/enqueue-message v1",
		"teamup.opencode/1: install installed; authorization authorized",
		"OpenCode 2.0.10 on linux/amd64", "persistent root-session project plugin",
		"opencode/queue-message v1", "opencode/steer-message v1", "opencode/interrupt-and-steer v1",
	} {
		if !strings.Contains(human, expected) {
			t.Fatalf("human output missing %q: %q", expected, human)
		}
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
		if connector.InstallState != "unknown" || connector.AuthorizationState != "unknown" {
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

func TestDiagnosticsCollapsesMalformedAuthorizationWithoutLeakingIt(t *testing.T) {
	root := t.TempDir()
	initialized, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	configRoot := filepath.Join(t.TempDir(), "config")
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	configPath, err := localruntime.ProjectConfigPath(initialized.Root, initialized.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := "authorization-secret-do-not-print"
	if err := os.WriteFile(configPath, []byte(`{"format_version":1,"on_demand":true,"`+secret+`":true}`), 0o600); err != nil {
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
	for _, connector := range report.Connectors {
		if connector.AuthorizationState != "unknown" {
			t.Fatalf("malformed authorization = %#v", connector)
		}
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
