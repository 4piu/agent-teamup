package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

const testRoom = "prj_00000000000000000000000000"

func setupDirs(t *testing.T) (project, home string) {
	t.Helper()
	base := t.TempDir()
	project, home = filepath.Join(base, "project"), filepath.Join(base, "home")
	for _, dir := range []string{project, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return project, home
}

func installSetup(t *testing.T, project, home, launcher string) SetupPlan {
	t.Helper()
	plan, err := PlanInstall(project, home, launcher, testRoom)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplySetup(plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstallIntoEmptyWritesThreeFilesWithModes(t *testing.T) {
	project, home := setupDirs(t)
	launcher := connectortest.NativeFixturePath("/opt/teamup/bin/teamup")
	installSetup(t, project, home, launcher)
	for path, want := range map[string]os.FileMode{
		workspaceMCPPath(project): 0o644, workspaceHooksPath(project): 0o644, UserSettingsPath(home): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm() != want {
			t.Fatalf("%s mode = %v, %v; want %v", path, info, err, want)
		}
	}
	if info, _ := os.Stat(filepath.Dir(UserSettingsPath(home))); runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("settings folder mode = %v", info.Mode().Perm())
	}
	if info, _ := os.Stat(filepath.Join(project, ".agents")); runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Fatalf(".agents mode = %v", info.Mode().Perm())
	}
	mcp := readText(t, workspaceMCPPath(project))
	encodedLauncher, _ := json.Marshal(launcher)
	want := `{
  "mcpServers": {
    "teamup": {
      "command": ` + string(encodedLauncher) + `,
      "args": [
        "connector",
        "antigravity",
        "mcp"
      ],
      "env": {
        "TEAMUP_ANTIGRAVITY_CONNECTOR": "byoc-v1",
        "TEAMUP_EXPECTED_ROOM_ID": "` + testRoom + `"
      }
    }
  }
}
`
	if mcp != want {
		t.Fatalf("mcp_config.json:\n%s", mcp)
	}
	hooks := readText(t, workspaceHooksPath(project))
	if strings.Contains(hooks, "PreToolUse") {
		t.Fatal("PreToolUse must never be hooked")
	}
	for _, event := range hookEvents {
		if !strings.Contains(hooks, `"`+event+`"`) {
			t.Fatalf("missing %s in %s", event, hooks)
		}
	}
	hookCommand := "'" + launcher + "' connector antigravity hook"
	if runtime.GOOS == "windows" {
		hookCommand = `"` + launcher + `" connector antigravity hook`
	}
	encodedHook, _ := json.Marshal(hookCommand)
	if !strings.Contains(hooks, `"command": `+string(encodedHook)) ||
		!strings.Contains(hooks, `"matcher": "*"`) {
		t.Fatalf("hooks.json:\n%s", hooks)
	}
	if got := readText(t, UserSettingsPath(home)); got != "{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp(teamup/*)\"\n    ]\n  }\n}\n" {
		t.Fatalf("settings:\n%s", got)
	}
}

func TestSecondInstallChangesNothing(t *testing.T) {
	project, home := setupDirs(t)
	installSetup(t, project, home, "teamup")
	plan, err := PlanInstall(project, home, "teamup", testRoom)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range plan.Changes {
		if string(change.Before) != string(change.After) || change.Delete {
			t.Fatalf("second run changes %s", change.Path)
		}
	}
}

func TestInstallKeepsOtherEntriesAndOrderAndRewritesOlderShape(t *testing.T) {
	project, home := setupDirs(t)
	mustWrite(t, workspaceMCPPath(project), `{"zeta":1,"mcpServers":{"other":{"command":"x"},"teamup":{"command":"teamup","args":["connector","antigravity","mcp"],"env":{"TEAMUP_ANTIGRAVITY_CONNECTOR":"byoc-v1"},"disabled":true}},"alpha":[1,2]}`)
	mustWrite(t, workspaceHooksPath(project), `{"mine":{"Stop":[{"type":"command","command":"echo hi"}]},"teamup":{"Stop":[{"type":"command","command":"teamup connector antigravity hook","timeout":3}]}}`)
	mustWrite(t, UserSettingsPath(home), `{"b":1,"permissions":{"deny":["x"],"allow":["mcp(other/*)"]},"a":2}`)
	installSetup(t, project, home, connectortest.NativeFixturePath("/usr/local/bin/teamup"))
	mcp := readText(t, workspaceMCPPath(project))
	if strings.Index(mcp, `"zeta"`) > strings.Index(mcp, `"mcpServers"`) || strings.Index(mcp, `"mcpServers"`) > strings.Index(mcp, `"alpha"`) ||
		strings.Index(mcp, `"other"`) > strings.Index(mcp, `"teamup"`) {
		t.Fatalf("order not kept:\n%s", mcp)
	}
	if !strings.Contains(mcp, `"disabled": true`) || !strings.Contains(mcp, `"`+connectortest.NativeFixturePath("/usr/local/bin/teamup")+`"`) || !strings.Contains(mcp, testRoom) {
		t.Fatalf("older shape not rewritten:\n%s", mcp)
	}
	hooks := readText(t, workspaceHooksPath(project))
	if strings.Index(hooks, `"mine"`) > strings.Index(hooks, `"teamup"`) || !strings.Contains(hooks, "PostInvocation") {
		t.Fatalf("hooks:\n%s", hooks)
	}
	settings := readText(t, UserSettingsPath(home))
	if !strings.Contains(settings, `"mcp(other/*)",`) || !strings.Contains(settings, `"mcp(teamup/*)"`) || strings.Index(settings, `"b"`) > strings.Index(settings, `"permissions"`) {
		t.Fatalf("settings:\n%s", settings)
	}
}

func TestInstallRuleAlreadyPresentLeavesSettingsAlone(t *testing.T) {
	project, home := setupDirs(t)
	const text = "{ \"permissions\": {\"allow\": [\"mcp(teamup/*)\"]} }\n"
	mustWrite(t, UserSettingsPath(home), text)
	installSetup(t, project, home, "teamup")
	if got := readText(t, UserSettingsPath(home)); got != text {
		t.Fatalf("settings rewritten:\n%s", got)
	}
}

func TestInstallRefusals(t *testing.T) {
	cases := []struct {
		name, mcp, hooks, settings, want string
	}{
		{"foreign server", `{"mcpServers":{"teamup":{"command":"other"}}}`, "", "", "conflicting Teamup Antigravity server already exists in "},
		{"extra key", `{"mcpServers":{"teamup":{"command":"teamup","args":["connector","antigravity","mcp"],"env":{"TEAMUP_ANTIGRAVITY_CONNECTOR":"byoc-v1"},"cwd":"/"}}}`, "", "", "conflicting Teamup Antigravity server"},
		{"foreign hooks", "", `{"teamup":{"Stop":[{"type":"command","command":"echo hi"}]}}`, "", "conflicting Teamup Antigravity hooks already exist in "},
		{"mixed set", "", `{"teamup":{"Stop":[{"type":"command","command":"teamup connector antigravity hook"},{"type":"command","command":"echo"}]}}`, "", "conflicting Teamup Antigravity hooks"},
		{"mixed group", "", `{"teamup":{"PostToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"teamup connector antigravity hook"},{"type":"command","command":"echo"}]}]}}`, "", "conflicting Teamup Antigravity hooks"},
		{"not an object", `[]`, "", "", "must be an object"},
		{"servers type", `{"mcpServers":[]}`, "", "", "mcpServers must be a JSON object"},
		{"permissions type", "", "", `{"permissions":[]}`, "permissions must be a JSON object"},
		{"allow type", "", "", `{"permissions":{"allow":"x"}}`, "permissions.allow must be a JSON array"},
		{"invalid json", "", "{", "", "existing JSON is invalid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			project, home := setupDirs(t)
			if c.mcp != "" {
				mustWrite(t, workspaceMCPPath(project), c.mcp)
			}
			if c.hooks != "" || c.name == "invalid json" {
				mustWrite(t, workspaceHooksPath(project), c.hooks+map[bool]string{true: "{", false: ""}[c.name == "invalid json"])
			}
			if c.settings != "" {
				mustWrite(t, UserSettingsPath(home), c.settings)
			}
			_, err := PlanInstall(project, home, "teamup", testRoom)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestUninstallRemovesOwnedEntriesKeepsRuleAndPrintsNote(t *testing.T) {
	project, home := setupDirs(t)
	installSetup(t, project, home, connectortest.NativeFixturePath("/opt/teamup"))
	plan, err := PlanUninstall(project, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Notes) != 1 || plan.Notes[0] != "Kept mcp(teamup/*) in "+UserSettingsPath(home)+"; it covers every project's Teamup server." {
		t.Fatalf("notes = %q", plan.Notes)
	}
	if err := ApplySetup(plan); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{workspaceMCPPath(project), workspaceHooksPath(project)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists: %v", path, err)
		}
	}
	if !strings.Contains(readText(t, UserSettingsPath(home)), PermissionRule) {
		t.Fatal("the permission rule must stay")
	}
}

func TestUninstallKeepsOtherEntries(t *testing.T) {
	project, home := setupDirs(t)
	mustWrite(t, workspaceMCPPath(project), `{"mcpServers":{"mine":{"command":"x"}}}`)
	mustWrite(t, workspaceHooksPath(project), `{"mine":{"Stop":[]}}`)
	installSetup(t, project, home, "teamup")
	plan, err := PlanUninstall(project, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplySetup(plan); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, workspaceMCPPath(project)); got != "{\n  \"mcpServers\": {\n    \"mine\": {\n      \"command\": \"x\"\n    }\n  }\n}\n" {
		t.Fatalf("mcp:\n%s", got)
	}
	if got := readText(t, workspaceHooksPath(project)); strings.Contains(got, "teamup") || !strings.Contains(got, `"mine"`) {
		t.Fatalf("hooks:\n%s", got)
	}
}

func TestUninstallWithoutRuleOrFilesIsQuiet(t *testing.T) {
	project, home := setupDirs(t)
	plan, err := PlanUninstall(project, home)
	if err != nil || len(plan.Notes) != 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	for _, change := range plan.Changes {
		if change.Delete || string(change.Before) != string(change.After) {
			t.Fatalf("%s changes", change.Path)
		}
	}
}

func TestUninstallRefusesForeignEntries(t *testing.T) {
	project, home := setupDirs(t)
	mustWrite(t, workspaceMCPPath(project), `{"mcpServers":{"teamup":{"command":"other"}}}`)
	if _, err := PlanUninstall(project, home); err == nil || !strings.Contains(err.Error(), "conflicting Teamup Antigravity server") {
		t.Fatalf("error = %v", err)
	}
}

func TestInspectSetupStates(t *testing.T) {
	project, home := setupDirs(t)
	got := InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom)
	if got.State != InstallNotInstalled || got.RulePresent ||
		got.RuleLocationLine() != "  Permission rule: missing from "+UserSettingsPath(home) {
		t.Fatalf("empty = %+v", got)
	}
	installSetup(t, project, home, connectortest.NativeFixturePath("/opt/teamup"))
	got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom)
	if got.State != InstallInstalled || got.RuleLocationLine() != "  Permission rule: mcp(teamup/*) in "+UserSettingsPath(home) {
		t.Fatalf("installed = %+v", got)
	}
	// Rule removed: the workspace entries remain, so the setup is invalid.
	mustWrite(t, UserSettingsPath(home), `{}`)
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom); got.State != InstallInvalid || got.RulePresent {
		t.Fatalf("no rule = %+v", got)
	}
	installSetup(t, project, home, connectortest.NativeFixturePath("/opt/teamup"))
	// One entry only.
	mustWrite(t, workspaceHooksPath(project), `{}`)
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom); got.State != InstallInvalid {
		t.Fatalf("half = %+v", got)
	}
	// A hook set that was edited is invalid.
	installSetup(t, project, home, connectortest.NativeFixturePath("/opt/teamup"))
	mustWrite(t, workspaceHooksPath(project), strings.Replace(readText(t, workspaceHooksPath(project)), `"timeout": 10`, `"timeout": 99`, 1))
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom); got.State != InstallInvalid {
		t.Fatalf("edited = %+v", got)
	}
	// Another launcher or another project's room reads invalid (review finding 5).
	installSetup(t, project, home, connectortest.NativeFixturePath("/opt/teamup"))
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/usr/bin/teamup"), testRoom); got.State != InstallInvalid {
		t.Fatalf("stale launcher = %+v", got)
	}
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), "prj_11111111111111111111111111"); got.State != InstallInvalid {
		t.Fatalf("other room = %+v", got)
	}
	// A `disabled` value the person set does not make it invalid.
	mustWrite(t, workspaceMCPPath(project), strings.Replace(readText(t, workspaceMCPPath(project)), `"command"`, `"disabled": false,
      "command"`, 1))
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom); got.State != InstallInstalled {
		t.Fatalf("disabled kept = %+v", got)
	}
	// Plain uninstall: not installed, rule line follows the file.
	mustWrite(t, workspaceHooksPath(project), `{}`)
	mustWrite(t, workspaceMCPPath(project), `{}`)
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom); got.State != InstallNotInstalled || !got.RulePresent {
		t.Fatalf("uninstalled = %+v", got)
	}
	// Foreign entry.
	mustWrite(t, workspaceMCPPath(project), `{"mcpServers":{"teamup":{"command":"other"}}}`)
	if got = InspectSetup(project, home, connectortest.NativeFixturePath("/opt/teamup"), testRoom); got.State != InstallInvalid {
		t.Fatalf("foreign = %+v", got)
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Review finding 7: an entry with the marker but other args is not Teamup's.
func TestEntryWithOtherArgsIsForeign(t *testing.T) {
	project, home := setupDirs(t)
	mustWrite(t, workspaceMCPPath(project), `{"mcpServers":{"teamup":{"command":"teamup","args":["serve"],"env":{"TEAMUP_ANTIGRAVITY_CONNECTOR":"byoc-v1"}}}}`)
	if _, err := PlanInstall(project, home, "teamup", testRoom); err == nil || !strings.Contains(err.Error(), "conflicting Teamup Antigravity server already exists in ") {
		t.Fatalf("error = %v", err)
	}
	if got := InspectSetup(project, home, "teamup", testRoom); got.State != InstallInvalid {
		t.Fatalf("state = %+v", got)
	}
}
