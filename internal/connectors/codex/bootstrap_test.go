package codex

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/pelletier/go-toml/v2"
)

func TestCodexBootstrapPreservesUnrelatedConfigurationAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	codexDirectory := filepath.Join(root, ".codex")
	if err := os.Mkdir(codexDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	configBefore := []byte("# keep this comment\nmodel = \"gpt-test\"\n\n[mcp_servers.other]\ncommand = \"other\"\n")
	hooksBefore := []byte(`{
  "description": "keep",
  "hooks": {
    "Stop": [{"hooks":[{"type":"command","command":"true"}]}]
  }
}
`)
	configPath := filepath.Join(codexDirectory, "config.toml")
	hooksPath := filepath.Join(codexDirectory, "hooks.json")
	if err := os.WriteFile(configPath, configBefore, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksPath, hooksBefore, 0o600); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), codexFixtureProgram("/opt/codex/bin/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(plan.Changes[0].After, configBefore) || !bytes.Contains(plan.Changes[0].After, []byte(`[mcp_servers.teamup]`)) ||
		!bytes.Contains(plan.Changes[0].After, []byte(`"--expected-room-id", "prj_00000000000000000000000000"`)) ||
		!bytes.Contains(plan.Changes[0].After, []byte("cwd = "+quotedBootstrapPath(t, root))) ||
		!bytes.Contains(plan.Changes[0].After, []byte(`env_vars = ["CODEX_HOME", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"]`)) ||
		!bytes.Contains(plan.Changes[0].After, []byte(`default_tools_approval_mode = "approve"`)) {
		t.Fatalf("config output did not preserve unrelated bytes:\n%s", plan.Changes[0].After)
	}
	if !bytes.Contains(plan.Changes[1].After, []byte(`"Stop"`)) || !bytes.Contains(plan.Changes[1].After, []byte(`"SessionStart"`)) {
		t.Fatalf("hooks output did not preserve unrelated hooks:\n%s", plan.Changes[1].After)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	configInfo, _ := os.Stat(configPath)
	hooksInfo, _ := os.Stat(hooksPath)
	if runtime.GOOS != "windows" && (configInfo.Mode().Perm() != 0o640 || hooksInfo.Mode().Perm() != 0o600) {
		t.Fatalf("modes = %o %o", configInfo.Mode().Perm(), hooksInfo.Mode().Perm())
	}

	second, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), codexFixtureProgram("/opt/codex/bin/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range second.Changes {
		if !bytes.Equal(change.Before, change.After) {
			t.Fatalf("second install changes %s", change.Path)
		}
	}
}

func quotedBootstrapPath(t *testing.T, path string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestCodexBootstrapCanonicalLaunchDirectory(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "workspace link")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	plan, err := PlanBootstrap(alias, connectortest.NativeFixturePath("/opt/teamup"), codexFixtureProgram("/opt/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(plan.Changes[0].After, []byte("cwd = "+quotedBootstrapPath(t, root))) {
		t.Fatalf("launch directory is not canonical:\n%s", plan.Changes[0].After)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(alias); state != InstallInstalled {
		t.Fatalf("inspection through symlink = %q", state)
	}
	for _, coreRoot := range []string{root, alias} {
		core := filepath.Join(coreRoot, ".teamup", "programs", "core", "teamup-core")
		if _, err := PlanBootstrap(alias, core, codexFixtureProgram("/opt/codex"), "prj_00000000000000000000000000"); err == nil {
			t.Fatalf("project-local core accepted through symlink: %s", core)
		}
	}
}

func TestCodexBootstrapRefreshesLaunchDirectoryAfterMove(t *testing.T) {
	parent := t.TempDir()
	before := filepath.Join(parent, "before")
	after := filepath.Join(parent, "after")
	if err := os.Mkdir(before, 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(before, connectortest.NativeFixturePath("/opt/teamup"), codexFixtureProgram("/opt/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(before, after); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(after); state != InstallInvalid {
		t.Fatalf("stale launch directory was not detected: %q", state)
	}
	refresh, err := PlanBootstrap(after, connectortest.NativeFixturePath("/opt/teamup"), codexFixtureProgram("/opt/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(refresh); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(after); state != InstallInstalled {
		t.Fatalf("refreshed installation = %q", state)
	}
}

func TestCodexBootstrapUpdatesOwnedExecutableAndUninstallsOnlyOwnedEntries(t *testing.T) {
	root := t.TempDir()
	first, err := PlanBootstrap(root, connectortest.NativeFixturePath("/old/teamup"), codexFixtureProgram("/old/codex"), "prj_00000000000000000000000000")
	if err != nil || ApplyBootstrap(first) != nil {
		t.Fatalf("first install: %v", err)
	}
	update, err := PlanBootstrap(root, connectortest.NativeFixturePath("/new/teamup"), codexFixtureProgram("/new/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(update.Changes[0].After, []byte("/old/teamup")) || !bytes.Contains(update.Changes[0].After, []byte("/new/teamup")) {
		t.Fatalf("updated config = %s", update.Changes[0].After)
	}
	if err := ApplyBootstrap(update); err != nil {
		t.Fatal(err)
	}
	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(uninstall); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(root, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := os.ReadFile(filepath.Join(root, ".codex", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(config, []byte("TEAMUP")) || bytes.Contains(hooks, []byte(`"server": "teamup"`)) {
		t.Fatalf("owned entries remain:\n%s\n%s", config, hooks)
	}
	again, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range again.Changes {
		if !bytes.Equal(change.Before, change.After) {
			t.Fatalf("second uninstall changes %s", change.Path)
		}
	}
}

func TestCodexBootstrapRejectsConflictingOrMalformedOwnership(t *testing.T) {
	for name, config := range map[string]string{
		"existing server":   "[mcp_servers.teamup]\ncommand = \"someone-else\"\n",
		"partial marker":    managedConfigBegin + "\n",
		"duplicate markers": managedConfigBegin + "\n" + managedConfigEnd + "\n" + managedConfigBegin + "\n" + managedConfigEnd + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := renderCodexConfig([]byte(config), "/workspace", "/teamup", "/codex", "prj_00000000000000000000000000", true); err == nil {
				t.Fatal("conflicting config accepted")
			}
		})
	}
	conflictingHook := []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"attach","input":{}},{"type":"command","command":"x"}]}]}}`)
	if _, err := renderCodexHooks(conflictingHook, true); err == nil {
		t.Fatal("conflicting attach hook accepted")
	}
}

func TestCodexBootstrapEscapesExecutableAsTOMLString(t *testing.T) {
	root := "/workspace with \"quotes\"/and\\backslash"
	output, err := renderCodexConfig(nil, root, "/path/with \"quote\"/teamup", "/path/codex", "prj_00000000000000000000000000", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `command = "/path/with \"quote\"/teamup"`) {
		t.Fatalf("config = %s", output)
	}
	var parsed map[string]any
	if err := toml.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("generated TOML invalid: %v", err)
	}
	server := parsed["mcp_servers"].(map[string]any)["teamup"].(map[string]any)
	if server["cwd"] != root {
		t.Fatalf("launch directory roundtrip = %q, want %q", server["cwd"], root)
	}
}

func TestCodexBootstrapRejectsProjectLocalCoreLauncher(t *testing.T) {
	root := t.TempDir()
	core := filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
	if _, err := PlanBootstrap(root, core, codexFixtureProgram("/opt/codex/bin/codex"), "prj_00000000000000000000000000"); err == nil {
		t.Fatal("project-local core accepted as connector launcher")
	}
}

func codexFixtureProgram(path string) string {
	if runtime.GOOS == "windows" {
		return connectortest.NativeFixturePath(path) + ".exe"
	}
	return path
}
