package codex

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "/opt/codex/bin/codex", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(plan.Changes[0].After, configBefore) || !bytes.Contains(plan.Changes[0].After, []byte(`[mcp_servers.teamup]`)) ||
		!bytes.Contains(plan.Changes[0].After, []byte(`"--expected-room-id", "prj_00000000000000000000000000"`)) ||
		!bytes.Contains(plan.Changes[0].After, []byte(`cwd = "."`)) ||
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
	if configInfo.Mode().Perm() != 0o640 || hooksInfo.Mode().Perm() != 0o600 {
		t.Fatalf("modes = %o %o", configInfo.Mode().Perm(), hooksInfo.Mode().Perm())
	}

	second, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "/opt/codex/bin/codex", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range second.Changes {
		if !bytes.Equal(change.Before, change.After) {
			t.Fatalf("second install changes %s", change.Path)
		}
	}
}

func TestCodexBootstrapUpdatesOwnedExecutableAndUninstallsOnlyOwnedEntries(t *testing.T) {
	root := t.TempDir()
	first, err := PlanBootstrap(root, "/old/teamup", "/old/codex", "prj_00000000000000000000000000")
	if err != nil || ApplyBootstrap(first) != nil {
		t.Fatalf("first install: %v", err)
	}
	update, err := PlanBootstrap(root, "/new/teamup", "/new/codex", "prj_00000000000000000000000000")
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
			if _, err := renderCodexConfig([]byte(config), "/teamup", "/codex", "prj_00000000000000000000000000", true); err == nil {
				t.Fatal("conflicting config accepted")
			}
		})
	}
	conflictingHook := []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"attach","input":{}}]}]}}`)
	if _, err := renderCodexHooks(conflictingHook, true); err == nil {
		t.Fatal("conflicting attach hook accepted")
	}
}

func TestCodexBootstrapEscapesExecutableAsTOMLString(t *testing.T) {
	output, err := renderCodexConfig(nil, "/path/with \"quote\"/teamup", "/path/codex", "prj_00000000000000000000000000", true)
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
}

func TestCodexBootstrapRejectsProjectLocalCoreLauncher(t *testing.T) {
	root := t.TempDir()
	core := filepath.Join(root, ".teamup", "bin", "teamup-core")
	if _, err := PlanBootstrap(root, core, "/opt/codex/bin/codex", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("project-local core accepted as connector launcher")
	}
}
