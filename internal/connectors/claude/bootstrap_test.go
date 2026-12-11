package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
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
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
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
	repeat, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	commandPath := filepath.Join(root, ".claude", "commands", joinCommandFile)
	if command, err := os.ReadFile(commandPath); err != nil || string(command) != joinCommandContent {
		t.Fatalf("/teamup-join command = %q, %v", command, err)
	}
	if !bytes.Contains(settings, []byte(`"'`+connectortest.NativeFixturePath("/opt/teamup/bin/teamup")+`' connector claude session-context"`)) {
		t.Fatalf("session-context hook missing: %s", settings)
	}
	if len(repeat.Changes) != 3 {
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
	if bytes.Contains(removedSettings, []byte("session-context")) {
		t.Fatalf("session-context hook left behind: %s", removedSettings)
	}
	if _, err := os.Stat(commandPath); !os.IsNotExist(err) {
		t.Fatalf("/teamup-join command left behind: %v", err)
	}
	if InspectBootstrap(root) != InstallNotInstalled {
		t.Fatalf("uninstalled state = %s", InspectBootstrap(root))
	}
}

func TestBootstrapRejectsForeignOrUnsafeTeamupEntry(t *testing.T) {
	for name, content := range map[string]string{
		"foreign": `{"mcpServers":{"teamup":{"command":"foreign"}}}`,
		"foreign-environment": `{"mcpServers":{"teamup":{"type":"stdio","command":connectortest.NativeFixturePath("/opt/teamup/bin/teamup"),` +
			`"args":["connector","claude","mcp"],"env":{"TEAMUP_CLAUDE_CONNECTOR":"byoc-v1","FOREIGN_SETTING":"1"}}}}`,
		"malformed": `{not-json`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000"); err == nil {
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
	if _, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000"); err == nil {
		t.Fatal("symlinked bootstrap unexpectedly accepted")
	}
	unsafeRoot := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(unsafeRoot, ".claude")); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(unsafeRoot, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000"); err != nil {
		t.Fatalf("symlinked Claude settings directory refused: %v", err)
	}
}

func TestBootstrapRejectsConflictingSessionCheckHook(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"SessionStart":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"session_check","input":{}},{"type":"command","command":"other"}]}]}}`
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000"); err == nil {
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
	settings := `{"hooks":{"Stop":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"session_event","input":{}},{"type":"command","command":"other"}]}]}}`
	if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000"); err == nil {
		t.Fatal("conflicting session-event hook unexpectedly accepted")
	}
	if InspectBootstrap(root) != InstallInvalid {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
}

func TestBootstrapCanReplaceOwnedExecutablePath(t *testing.T) {
	root := t.TempDir()
	first, err := PlanBootstrap(root, connectortest.NativeFixturePath("/old/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(first); err != nil {
		t.Fatal(err)
	}
	second, err := PlanBootstrap(root, connectortest.NativeFixturePath("/new/teamup"), "prj_00000000000000000000000000")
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
	if bytes.Contains(data, []byte(connectortest.NativeFixturePath("/old/teamup"))) || !bytes.Contains(data, []byte(connectortest.NativeFixturePath("/new/teamup"))) {
		t.Fatalf("updated config = %s", data)
	}
}

func TestBootstrapRejectsProjectLocalCoreLauncher(t *testing.T) {
	root := t.TempDir()
	core := filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
	if _, err := PlanBootstrap(root, core, "prj_00000000000000000000000000"); err == nil {
		t.Fatal("project-local core accepted as connector launcher")
	}
}

func TestBootstrapTreatsLegacyPartialHookSetAsRepairableInvalid(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	mcp, err := renderMCPConfig(nil, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000", true)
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
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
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
	mcp, err := renderMCPConfig(nil, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000", true)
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
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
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
	// The repair adds only the command-hook-only events (subagent and
	// compaction), never removes or renames one.
	wantEvents := len(before.Hooks)
	for _, event := range commandHookEvents {
		if _, present := before.Hooks[event]; !present {
			wantEvents++
		}
	}
	if len(after.Hooks) != wantEvents {
		t.Fatalf("hook events changed: before=%d after=%d want=%d", len(before.Hooks), len(after.Hooks), wantEvents)
	}
	for event, groups := range before.Hooks {
		want := groups
		if slices.Contains(commandHookEvents, event) {
			ownedJSON, _ := json.Marshal(sessionContextGroup(sessionContextCommand(connectortest.NativeFixturePath("/opt/teamup/bin/teamup"))))
			var decoded any
			_ = json.Unmarshal(ownedJSON, &decoded)
			want = append(append([]any{}, groups...), decoded)
		}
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

func TestSessionContextHookFollowsTheExecutableAndKeepsUserFiles(t *testing.T) {
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	commandPath := filepath.Join(root, ".claude", "commands", joinCommandFile)
	if err := os.MkdirAll(filepath.Dir(commandPath), 0o755); err != nil {
		t.Fatal(err)
	}
	userCommand := []byte("my own teamup-join\n")
	if err := os.WriteFile(commandPath, userCommand, 0o644); err != nil {
		t.Fatal(err)
	}
	userHook := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo mine"}]}]}}`
	if err := os.WriteFile(settingsPath, []byte(userHook+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, executable := range []string{connectortest.NativeFixturePath("/opt/a b/teamup"), connectortest.NativeFixturePath("/opt/it's/teamup"), "teamup"} {
		plan, err := PlanBootstrap(root, executable, "prj_00000000000000000000000000")
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyBootstrap(plan); err != nil {
			t.Fatal(err)
		}
		settings, _ := os.ReadFile(settingsPath)
		if bytes.Count(settings, []byte("connector claude session-context")) != len(commandHookEvents) || !bytes.Contains(settings, []byte("echo mine")) {
			t.Fatalf("executable %q: settings = %s", executable, settings)
		}
		var document struct {
			Hooks map[string][]any `json:"hooks"`
		}
		decoder := json.NewDecoder(bytes.NewReader(settings))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, group := range document.Hooks["SessionStart"] {
			if isSessionContextGroup(group) {
				found = true
				command := group.(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"]
				if command != sessionContextCommand(executable) {
					t.Fatalf("command = %q, want %q", command, sessionContextCommand(executable))
				}
			}
		}
		if !found {
			t.Fatalf("executable %q: owned hook not recognized", executable)
		}
		if got, _ := os.ReadFile(commandPath); !bytes.Equal(got, userCommand) {
			t.Fatalf("user /teamup-join overwritten: %q", got)
		}
	}
	if sessionContextCommand(connectortest.NativeFixturePath("/opt/it's/teamup")) != `'`+connectortest.NativeFixturePath(`/opt/it'\''s/teamup`)+`' connector claude session-context` {
		t.Fatalf("quoting = %s", sessionContextCommand(connectortest.NativeFixturePath("/opt/it's/teamup")))
	}
	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(uninstall); err != nil {
		t.Fatal(err)
	}
	settings, _ := os.ReadFile(settingsPath)
	if bytes.Contains(settings, []byte("session-context")) || !bytes.Contains(settings, []byte("echo mine")) {
		t.Fatalf("uninstalled settings = %s", settings)
	}
	if got, err := os.ReadFile(commandPath); err != nil || !bytes.Equal(got, userCommand) {
		t.Fatalf("user /teamup-join removed: %q %v", got, err)
	}
}

func TestSessionContextOwnershipIsStrict(t *testing.T) {
	for _, executable := range []string{"teamup", connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), connectortest.NativeFixturePath("/opt/a b/teamup"), connectortest.NativeFixturePath("/opt/it's/teamup")} {
		if !ownedSessionContextCommand(sessionContextCommand(executable)) {
			t.Errorf("own command for %q not recognized", executable)
		}
	}
	for _, foreign := range []string{
		`printf '%s\n' connector claude session-context`,
		`echo connector claude session-context`,
		`'relative/teamup' connector claude session-context`,
		`'/opt/teamup' ; rm -rf ~ ; ' connector claude session-context`,
		`connectortest.NativeFixturePath("/opt/teamup/bin/teamup") connector claude session-context`,
		`/opt/teamup/bin/teamup connector claude session-context`,
		`'/opt/teamup/bin/teamup' connector claude session-context --extra`,
	} {
		if ownedSessionContextCommand(foreign) {
			t.Errorf("foreign command claimed: %s", foreign)
		}
	}
}

func TestLookalikeSessionContextHookIsPreserved(t *testing.T) {
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"printf '%s\\n' connector claude session-context","timeout":10}]}]}}`
	if err := os.WriteFile(settingsPath, []byte(foreign+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, plan := range []func() (BootstrapPlan, error){
		func() (BootstrapPlan, error) {
			return PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
		},
		func() (BootstrapPlan, error) { return PlanUnbootstrap(root) },
	} {
		p, err := plan()
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyBootstrap(p); err != nil {
			t.Fatal(err)
		}
		settings, _ := os.ReadFile(settingsPath)
		if !bytes.Contains(settings, []byte(`printf '%s\\n' connector claude session-context`)) {
			t.Fatalf("lookalike foreign hook was overwritten or removed: %s", settings)
		}
	}
}

func TestBootstrapDeleteIsRolledBack(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "teamup-join.md")
	if err := os.WriteFile(victim, []byte(joinCommandContent), 0o644); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	plan := BootstrapPlan{Changes: []BootstrapChange{
		{Path: victim, Before: []byte(joinCommandContent), Existed: true, Mode: 0o644, Delete: true},
		{Path: filepath.Join(blocker, "child.json"), After: []byte("{}\n"), Mode: 0o644},
	}}
	if err := ApplyBootstrap(plan); err == nil {
		t.Fatal("a failing plan succeeded")
	}
	if restored, err := os.ReadFile(victim); err != nil || string(restored) != joinCommandContent {
		t.Fatalf("deleted file not restored by rollback: %q, %v", restored, err)
	}
}

func TestBootstrapUpdatesSymlinkedConfigThroughItsLink(t *testing.T) {
	root := t.TempDir()
	dotfiles := t.TempDir()
	target := filepath.Join(dotfiles, "mcp.json")
	if err := os.WriteFile(target, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, ".mcp.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v, %v", info, err)
	}
	data, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(data), "teamup") {
		t.Fatalf("the linked file was not updated: %q, %v", data, err)
	}
}

func TestBootstrapNeverReplacesALinkWhoseTargetVanished(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(target, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, ".mcp.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err == nil || !strings.Contains(err.Error(), "leads nowhere") {
		t.Fatalf("apply over a vanished link target = %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v, %v", info, err)
	}
}
