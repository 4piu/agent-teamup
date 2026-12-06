package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

func settingsStatusLine(t *testing.T, data []byte) map[string]any {
	t.Helper()
	document, err := decodeJSONObject(data)
	if err != nil {
		t.Fatal(err)
	}
	object, _ := document["statusLine"].(map[string]any)
	return object
}

// Commands that need quoting survive the round trip; lookalikes are foreign.
func TestStatusLineCommandRoundTrip(t *testing.T) {
	for _, test := range []struct{ executable, inner string }{
		{"teamup", ""},
		{connectortest.NativeFixturePath("/opt/team up/teamup"), ""},
		{connectortest.NativeFixturePath("/usr/bin/teamup"), "~/.claude/status.sh"},
		{connectortest.NativeFixturePath("/it's/teamup"), `printf '%s\n' "it's"; echo "$(date)"`},
		{"teamup", "line one\nline two"},
	} {
		command := statusLineCommand(test.executable, test.inner)
		executable, inner, owned := parseStatusLineCommand(command)
		if !owned || executable != test.executable || inner != test.inner {
			t.Fatalf("%q parsed as %q %q %v", command, executable, inner, owned)
		}
	}
	for _, foreign := range []string{
		"", "teamup", "teamup connector claude status-line ", "teamup connector claude status-line --then ''",
		"relative/teamup connector claude status-line", "'relative' connector claude status-line",
		"teamup connector claude status-line; rm -rf x", "teamup connector claude status-line --then 'a' 'b'",
		"echo teamup connector claude status-line", "~/.claude/status.sh",
	} {
		if _, _, owned := parseStatusLineCommand(foreign); owned {
			t.Fatalf("%q was treated as owned", foreign)
		}
	}
}

func TestBootstrapInstallsAndRemovesTheStatusLine(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	installed, err := renderClaudeSettings(nil, true, connectortest.NativeFixturePath("/usr/bin/teamup"))
	if err != nil {
		t.Fatal(err)
	}
	if object := settingsStatusLine(t, installed); object["type"] != "command" || object["command"] != statusLineCommand(connectortest.NativeFixturePath("/usr/bin/teamup"), "") || len(object) != 2 {
		t.Fatalf("installed statusLine = %v", object)
	}
	moved, err := renderClaudeSettings(installed, true, connectortest.NativeFixturePath("/opt/teamup"))
	if err != nil {
		t.Fatal(err)
	}
	if object := settingsStatusLine(t, moved); object["command"] != statusLineCommand(connectortest.NativeFixturePath("/opt/teamup"), "") {
		t.Fatalf("rewritten statusLine = %v", object)
	}
	removed, err := renderClaudeSettings(moved, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if settingsStatusLine(t, removed) != nil {
		t.Fatalf("statusLine left after uninstall: %s", removed)
	}
}

// A project's own status line is wrapped with its keys kept, and uninstall
// restores it exactly, also after the executable moved.
func TestBootstrapWrapsAndRestoresAProjectStatusLine(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	original := "printf '%s' \"it's\"\necho two"
	before, _ := json.MarshalIndent(map[string]any{
		"statusLine": map[string]any{"type": "command", "command": original, "padding": 2, "refreshInterval": 5},
		"other":      true,
	}, "", "  ")
	before = append(before, '\n')
	installed, err := renderClaudeSettings(before, true, connectortest.NativeFixturePath("/usr/bin/teamup"))
	if err != nil {
		t.Fatal(err)
	}
	object := settingsStatusLine(t, installed)
	if object["command"] != statusLineCommand(connectortest.NativeFixturePath("/usr/bin/teamup"), original) || object["padding"] != json.Number("2") || object["refreshInterval"] != json.Number("5") {
		t.Fatalf("wrapped statusLine = %v", object)
	}
	again, _ := renderClaudeSettings(installed, true, connectortest.NativeFixturePath("/usr/bin/teamup"))
	if string(again) != string(installed) {
		t.Fatal("reinstall changed an installed wrapper")
	}
	moved, _ := renderClaudeSettings(installed, true, connectortest.NativeFixturePath("/opt/teamup"))
	removed, err := renderClaudeSettings(moved, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if object := settingsStatusLine(t, removed); object["command"] != original || object["padding"] != json.Number("2") || object["refreshInterval"] != json.Number("5") {
		t.Fatalf("restored statusLine = %v", object)
	}
	if strings.Contains(string(removed), "status-line") {
		t.Fatalf("wrapper left after uninstall: %s", removed)
	}
}

// A new project wrapper keeps the user-scope object's display keys.
func TestBootstrapCopiesUserScopeDisplayKeys(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	settings := `{"statusLine":{"type":"command","command":"~/clock.sh","padding":1,"refreshInterval":1,"hideVimModeIndicator":true}}`
	if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	installed, err := renderClaudeSettings(nil, true, "teamup")
	if err != nil {
		t.Fatal(err)
	}
	object := settingsStatusLine(t, installed)
	if object["command"] != "teamup connector claude status-line" || object["refreshInterval"] != json.Number("1") ||
		object["padding"] != json.Number("1") || object["hideVimModeIndicator"] != true {
		t.Fatalf("installed statusLine = %v", object)
	}
	if strings.Contains(string(installed), "clock.sh") {
		t.Fatal("the user's command was copied instead of looked up")
	}
}

func TestBootstrapWarnsAboutALocalStatusLine(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/usr/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.local.json"), []byte(`{"statusLine":{"type":"command","command":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err = PlanBootstrap(root, connectortest.NativeFixturePath("/usr/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "settings.local.json") {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
}

// Copied display keys are project settings from then on: a reinstall keeps
// the project's values even after the user-scope ones change.
func TestBootstrapReinstallKeepsProjectDisplayKeys(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	write := func(interval int) {
		settings := `{"statusLine":{"type":"command","command":"~/clock.sh","refreshInterval":` + strconv.Itoa(interval) + `}}`
		if err := os.WriteFile(filepath.Join(profile, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(1)
	installed, err := renderClaudeSettings(nil, true, "teamup")
	if err != nil {
		t.Fatal(err)
	}
	write(5)
	again, err := renderClaudeSettings(installed, true, "teamup")
	if err != nil {
		t.Fatal(err)
	}
	if object := settingsStatusLine(t, again); object["refreshInterval"] != json.Number("1") {
		t.Fatalf("reinstall changed the project's display keys: %v", object)
	}
}
