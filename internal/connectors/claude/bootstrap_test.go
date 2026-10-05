package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBootstrapPreservesForeignMCPServersAndIsReversible(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".mcp.json")
	original := []byte("{\n  \"other\": \"keep\",\n  \"mcpServers\": {\n    \"foreign\": {\"type\": \"http\", \"url\": \"https://example.test/mcp\"}\n  }\n}\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"other":"keep","hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range [][]byte{[]byte(`"other": "keep"`), []byte(`"foreign"`), []byte(`"TEAMUP_CLAUDE_CONNECTOR": "byoc-v1"`), []byte(`"TEAMUP_EXPECTED_ROOM_ID": "prj_00000000000000000000000000"`), []byte(`"connector"`)} {
		if !bytes.Contains(installed, expected) {
			t.Fatalf("installed config missing %s:\n%s", expected, installed)
		}
	}
	settings, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Contains(settings, []byte(`"tool": "session_check"`)) ||
		!bytes.Contains(settings, []byte(`"tool": "session_event"`)) || !bytes.Contains(settings, []byte(`"UserPromptSubmit"`)) ||
		!bytes.Contains(settings, []byte(`"prompt": "${prompt}"`)) || !bytes.Contains(settings, []byte(`"StopFailure"`)) || !bytes.Contains(settings, []byte(`"Stop"`)) {
		t.Fatalf("installed settings = %s, %v", settings, err)
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("install state = %s", InspectBootstrap(root))
	}
	repeat, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if len(repeat.Changes) != 2 {
		t.Fatalf("repeat changes = %d", len(repeat.Changes))
	}
	for _, change := range repeat.Changes {
		if !bytes.Equal(change.Before, change.After) {
			t.Fatalf("repeat install was not byte-idempotent for %s", change.Path)
		}
	}
	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(uninstall); err != nil {
		t.Fatal(err)
	}
	removed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(removed, []byte(`"teamup"`)) || bytes.Contains(removed, []byte(expectedRoomEnvironment)) || !bytes.Contains(removed, []byte(`"foreign"`)) || !bytes.Contains(removed, []byte(`"other": "keep"`)) {
		t.Fatalf("uninstalled config = %s", removed)
	}
	removedSettings, err := os.ReadFile(settingsPath)
	if err != nil || bytes.Contains(removedSettings, []byte("session_check")) || bytes.Contains(removedSettings, []byte("session_event")) ||
		!bytes.Contains(removedSettings, []byte(`"Stop"`)) || !bytes.Contains(removedSettings, []byte(`"other": "keep"`)) {
		t.Fatalf("uninstalled settings = %s, %v", removedSettings, err)
	}
	if InspectBootstrap(root) != InstallNotInstalled {
		t.Fatalf("uninstalled state = %s", InspectBootstrap(root))
	}
}

func TestBootstrapCompatibilityChoiceIsExplicitAndPreserved(t *testing.T) {
	root := t.TempDir()
	enabled := true
	plan, err := PlanBootstrapWithOptions(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000", BootstrapOptions{CompatibilitySubmit: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".mcp.json")
	first, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(first, []byte(`"TEAMUP_CLAUDE_COMPATIBILITY_SUBMIT": "1"`)) {
		t.Fatalf("enabled config = %s, %v", first, err)
	}
	repeat, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeat.Changes[0].Before, repeat.Changes[0].After) {
		t.Fatal("ordinary reinstall did not preserve the explicit compatibility choice")
	}
	disabled := false
	plan, err = PlanBootstrapWithOptions(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000", BootstrapOptions{CompatibilitySubmit: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	last, err := os.ReadFile(path)
	if err != nil || bytes.Contains(last, []byte(compatibilityEnvironment)) || InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("disabled config = %s, err=%v state=%s", last, err, InspectBootstrap(root))
	}
}

func TestBootstrapMigratesOwnedPromptHookForCompatibilityReceipt(t *testing.T) {
	root := t.TempDir()
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".claude", "settings.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	document, err := decodeJSONObject(data)
	if err != nil {
		t.Fatal(err)
	}
	hooks := document["hooks"].(map[string]any)
	hooks["UserPromptSubmit"] = []any{claudeSessionEventHook("user_prompt_submit", false, false)}
	legacy, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(legacy, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallInvalid {
		t.Fatalf("legacy receipt hook state = %s", state)
	}
	repair, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(repair); err != nil {
		t.Fatal(err)
	}
	repaired, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(repaired, []byte(`"prompt": "${prompt}"`)) || InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("repaired hook = %s, err=%v state=%s", repaired, err, InspectBootstrap(root))
	}
}

func TestBootstrapRejectsForeignOrUnsafeTeamupEntry(t *testing.T) {
	for name, content := range map[string]string{
		"foreign": `{"mcpServers":{"teamup":{"command":"foreign"}}}`,
		"foreign-environment": `{"mcpServers":{"teamup":{"type":"stdio","command":"/opt/teamup/bin/teamup",` +
			`"args":["connector","claude","mcp"],"env":{"TEAMUP_CLAUDE_CONNECTOR":"byoc-v1","FOREIGN_SETTING":"1"}}}}`,
		"malformed": `{not-json`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000"); err == nil {
				t.Fatal("unsafe bootstrap unexpectedly accepted")
			}
			if InspectBootstrap(root) != InstallInvalid {
				t.Fatalf("state = %s", InspectBootstrap(root))
			}
		})
	}
	root := t.TempDir()
	path := filepath.Join(root, ".mcp.json")
	if err := os.Symlink(filepath.Join(t.TempDir(), "target"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("symlinked bootstrap unexpectedly accepted")
	}
	unsafeRoot := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(unsafeRoot, ".claude")); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(unsafeRoot, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("symlinked Claude settings directory unexpectedly accepted")
	}
}

func TestBootstrapRejectsConflictingSessionCheckHook(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"SessionStart":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"session_check","input":{}}]}]}}`
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("conflicting session-check hook unexpectedly accepted")
	}
	if InspectBootstrap(root) != InstallInvalid {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
}

func TestBootstrapRejectsConflictingSessionEventHook(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"Stop":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"session_event","input":{}}]}]}}`
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("conflicting session-event hook unexpectedly accepted")
	}
	if InspectBootstrap(root) != InstallInvalid {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
}

func TestBootstrapCanReplaceOwnedExecutablePath(t *testing.T) {
	root := t.TempDir()
	first, err := PlanBootstrap(root, "/old/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(first); err != nil {
		t.Fatal(err)
	}
	second, err := PlanBootstrap(root, "/new/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(second); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, ".mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("/old/teamup")) || !bytes.Contains(data, []byte("/new/teamup")) {
		t.Fatalf("updated config = %s", data)
	}
}

func TestBootstrapRejectsProjectLocalCoreLauncher(t *testing.T) {
	root := t.TempDir()
	core := filepath.Join(root, ".teamup", "bin", "teamup-core")
	if _, err := PlanBootstrap(root, core, "prj_00000000000000000000000000"); err == nil {
		t.Fatal("project-local core accepted as connector launcher")
	}
}

func TestBootstrapTreatsLegacyPartialHookSetAsRepairableInvalid(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	mcp, err := renderMCPConfig(nil, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"), mcp, 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{"hooks": map[string]any{"SessionStart": []any{claudeSessionCheckHook()}}}
	data, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallInvalid {
		t.Fatalf("legacy partial state = %s", state)
	}
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallInstalled {
		t.Fatalf("repaired state = %s", state)
	}
}

// An install made before PreToolUse was owned has every other Teamup hook. It
// must read as repairable, and repair must add only the missing group while
// keeping a user's own PreToolUse hook and every other entry unchanged.
func TestBootstrapRepairsInstallMissingPreToolUseHook(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	mcp, err := renderMCPConfig(nil, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"), mcp, 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "/usr/local/bin/audit-tool"}}}
	hooks := map[string]any{"PreToolUse": []any{foreign}}
	for _, specification := range claudeHookSpecifications() {
		if specification.event != "PreToolUse" {
			hooks[specification.event] = []any{specification.group}
		}
	}
	data, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.WriteFile(settingsPath, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallInvalid {
		t.Fatalf("install without PreToolUse state = %s", state)
	}
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallInstalled {
		t.Fatalf("repaired state = %s", state)
	}
	repaired, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var before, after struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if json.Unmarshal(data, &before) != nil || json.Unmarshal(repaired, &after) != nil {
		t.Fatalf("decode settings: %s", repaired)
	}
	if len(after.Hooks) != len(before.Hooks) {
		t.Fatalf("hook events changed: before=%d after=%d", len(before.Hooks), len(after.Hooks))
	}
	for event, groups := range before.Hooks {
		want := groups
		if event == "PreToolUse" {
			var owned any
			for _, specification := range claudeHookSpecifications() {
				if specification.event == "PreToolUse" {
					owned = specification.group
				}
			}
			ownedJSON, _ := json.Marshal(owned)
			var decoded any
			_ = json.Unmarshal(ownedJSON, &decoded)
			want = append(append([]any{}, groups...), decoded)
		}
		got, _ := json.Marshal(after.Hooks[event])
		expected, _ := json.Marshal(want)
		if !bytes.Equal(got, expected) {
			t.Fatalf("%s hooks = %s, want %s", event, got, expected)
		}
	}
}
