package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// CR-1 (P8 R-23a): the owner's real settings from the older release, as
// captured from the live project: UserPromptSubmit, Stop and StopFailure
// carry agent_id/event/native_subject inputs and no prompt, and every command
// hook names the older release's executable path. Unrelated hooks and
// settings are added so "kept unchanged" is observable.
const crRoom = "prj_00000000000000000000000000"

var crNewExec = connectortest.NativeFixturePath("/new/release/bin/teamup")

// crOwnedHandlers is the test's own reading of "every handler is Teamup's".
func crOwnedHandlers(group any, teamup func(map[string]any) bool) (bool, bool) {
	handlers, _ := group.(map[string]any)["hooks"].([]any)
	for _, raw := range handlers {
		if !teamup(raw.(map[string]any)) {
			return false, false
		}
	}
	return len(handlers) > 0, false
}

func crTool(tool string) func(map[string]any) bool {
	return func(handler map[string]any) bool {
		return handler["type"] == "mcp_tool" && handler["server"] == "teamup" && handler["tool"] == tool
	}
}

func crSessionContext(handler map[string]any) bool {
	command, _ := handler["command"].(string)
	return handler["type"] == "command" && strings.HasSuffix(command, " connector claude session-context")
}

func crProject(t *testing.T, settings []byte) (root, path string) {
	t.Helper()
	root = t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(root, ".claude", "settings.json")
	if err := os.WriteFile(path, settings, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func crOwnerSettings(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "owner-settings-older-release.json"))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.ReplaceAll(data, []byte("/old/release/bin/teamup"), []byte(connectortest.NativeFixturePath("/old/release/bin/teamup")))
}

func crDecode(t *testing.T, data []byte) map[string]any {
	t.Helper()
	document, err := decodeJSONObject(data)
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func crSettingsAfter(t *testing.T, root string, plan BootstrapPlan) []byte {
	t.Helper()
	for _, change := range plan.Changes {
		if change.Path == filepath.Join(root, ".claude", "settings.json") {
			return change.After
		}
	}
	t.Fatal("plan has no settings change")
	return nil
}

func TestCR1RefreshesOlderReleaseHooksInPlace(t *testing.T) {
	root, path := crProject(t, crOwnerSettings(t))
	plan, err := PlanBootstrap(root, crNewExec, crRoom)
	if err != nil {
		t.Fatalf("owner shape refused: %v", err)
	}
	before, after := crDecode(t, crOwnerSettings(t)), crDecode(t, crSettingsAfter(t, root, plan))
	if !reflect.DeepEqual(before["permissions"], after["permissions"]) {
		t.Fatalf("unrelated settings changed: %v", after["permissions"])
	}
	// The Teamup status-line wrapper is Teamup's own and follows the new path.
	if want := map[string]any{"type": "command", "command": statusLineCommand(crNewExec, "")}; !reflect.DeepEqual(after["statusLine"], want) {
		t.Fatalf("statusLine = %v", after["statusLine"])
	}
	oldHooks, newHooks := before["hooks"].(map[string]any), after["hooks"].(map[string]any)
	specs := map[string]claudeHookSpecification{}
	for _, specification := range claudeHookSpecifications() {
		specs[specification.event] = specification
	}
	for event, groups := range oldHooks {
		oldGroups, newGroups := groups.([]any), newHooks[event].([]any)
		for index, group := range oldGroups {
			if owned, _ := crOwnedHandlers(group, crSessionContext); owned {
				if !reflect.DeepEqual(newGroups[index], sessionContextGroup(sessionContextCommand(crNewExec))) {
					t.Fatalf("%s[%d]: session-context hook not refreshed in place: %v", event, index, newGroups[index])
				}
				continue
			}
			if owned, _ := crOwnedHandlers(group, crTool(specs[event].tool)); owned {
				if !reflect.DeepEqual(newGroups[index], specs[event].group) {
					t.Fatalf("%s[%d]: Teamup hook not refreshed in place: %v", event, index, newGroups[index])
				}
				continue
			}
			if !reflect.DeepEqual(newGroups[index], group) {
				t.Fatalf("%s[%d]: unrelated hook changed: %v", event, index, newGroups[index])
			}
		}
	}
	// Every release event has exactly one Teamup entry and the owner's
	// UserPromptSubmit now carries the release's prompt input.
	prompt := newHooks["UserPromptSubmit"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["input"].(map[string]any)
	if prompt["prompt"] != "${prompt}" {
		t.Fatalf("UserPromptSubmit input = %v", prompt)
	}
	// A second run changes nothing.
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	again, err := PlanBootstrap(root, crNewExec, crRoom)
	if err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(crSettingsAfter(t, root, again), written) {
		t.Fatal("second install changed the settings")
	}
	for _, change := range again.Changes {
		if !bytes.Equal(change.Before, change.After) {
			t.Fatalf("second install would change %s", change.Path)
		}
	}
}

func TestCR1MixedGroupIsRefusedNamingEventAndFile(t *testing.T) {
	for _, event := range []string{"UserPromptSubmit", "SessionStart", "StopFailure"} {
		for _, teamup := range []string{
			`{"type":"mcp_tool","server":"teamup","tool":"session_event","input":{}}`,
			`{"type":"mcp_tool","server":"teamup","tool":"session_check","input":{}}`,
			`{"type":"command","command":"'` + connectortest.NativeFixturePath("/old/release/bin/teamup") + `' connector claude session-context","timeout":10}`,
		} {
			settings := `{"hooks":{"` + event + `":[{"hooks":[` + teamup + `,{"type":"command","command":"my-hook"}]}]}}`
			root, path := crProject(t, []byte(settings))
			if strings.Contains(teamup, "session_check") && event != "SessionStart" || strings.Contains(teamup, "session_event") && event == "SessionStart" {
				continue // not that event's Teamup tool: kept as a foreign handler
			}
			_, err := PlanBootstrap(root, crNewExec, crRoom)
			want := "conflicting Teamup Claude " + event + " hook already exists in " + path
			if err == nil || err.Error() != want {
				t.Fatalf("%s %s: error = %v, want %q", event, teamup, err, want)
			}
			if _, err := PlanUnbootstrap(root); err == nil {
				t.Fatalf("%s: uninstall edited a mixed group", event)
			}
		}
	}
}

func TestCR1UninstallRemovesOwnedGroupsOfAnyShape(t *testing.T) {
	root, _ := crProject(t, crOwnerSettings(t))
	plan, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	after := crDecode(t, crSettingsAfter(t, root, plan))
	before := crDecode(t, crOwnerSettings(t))
	hooks := after["hooks"].(map[string]any)
	if len(hooks) != 2 {
		t.Fatalf("only the unrelated events should remain: %v", hooks)
	}
	oldHooks := before["hooks"].(map[string]any)
	for _, event := range []string{"PreToolUse", "Stop"} {
		var wantGroups []any
		for _, group := range oldHooks[event].([]any) {
			if o1, _ := crOwnedHandlers(group, crTool("session_event")); o1 {
				continue
			}
			if o2, _ := crOwnedHandlers(group, crSessionContext); o2 {
				continue
			}
			wantGroups = append(wantGroups, group)
		}
		if !reflect.DeepEqual(hooks[event], wantGroups) {
			t.Fatalf("%s = %v, want %v", event, hooks[event], wantGroups)
		}
	}
	if !reflect.DeepEqual(after["permissions"], before["permissions"]) {
		t.Fatal("unrelated settings changed")
	}
	if _, err := json.Marshal(after); err != nil {
		t.Fatal(err)
	}
}

// One group may hold only Teamup handlers of both kinds: the session-check and
// session-context hooks. R-23a owns the union, so it is refreshed (into the
// release's two groups, in its place) and removed, never refused as mixed.
func TestCR1GroupOfOnlyTeamupHandlersOfBothKinds(t *testing.T) {
	foreign := `{"matcher":"Bash","hooks":[{"type":"command","command":"my-linter"}]}`
	combined := `{"matcher":"^startup$","hooks":[` +
		`{"type":"mcp_tool","server":"teamup","tool":"session_check","input":{},"timeout":5},` +
		`{"type":"command","command":"'` + connectortest.NativeFixturePath("/old/release/bin/teamup") + `' connector claude session-context","timeout":3}]}`
	root, path := crProject(t, []byte(`{"hooks":{"SessionStart":[`+foreign+`,`+combined+`]}}`))
	plan, err := PlanBootstrap(root, crNewExec, crRoom)
	if err != nil {
		t.Fatalf("all-Teamup group refused: %v", err)
	}
	groups := crDecode(t, crSettingsAfter(t, root, plan))["hooks"].(map[string]any)["SessionStart"].([]any)
	var wantForeign any
	_ = json.Unmarshal([]byte(foreign), &wantForeign)
	if len(groups) != 3 || !reflect.DeepEqual(groups[0], wantForeign) ||
		!reflect.DeepEqual(groups[1], claudeSessionCheckHook()) ||
		!reflect.DeepEqual(groups[2], sessionContextGroup(sessionContextCommand(crNewExec))) {
		t.Fatalf("SessionStart = %v", groups)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	again, err := PlanBootstrap(root, crNewExec, crRoom)
	if err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	if !bytes.Equal(crSettingsAfter(t, root, again), written) {
		t.Fatal("second install changed the settings")
	}
	// Uninstall removes the group of any shape and keeps the foreign one.
	un, _ := crProject(t, []byte(`{"hooks":{"SessionStart":[`+foreign+`,`+combined+`]}}`))
	removal, err := PlanUnbootstrap(un)
	if err != nil {
		t.Fatalf("uninstall refused the all-Teamup group: %v", err)
	}
	left := crDecode(t, crSettingsAfter(t, un, removal))["hooks"].(map[string]any)["SessionStart"].([]any)
	if len(left) != 1 || !reflect.DeepEqual(left[0], wantForeign) {
		t.Fatalf("uninstall left %v", left)
	}
	// With a foreign handler added to that group, both operations refuse.
	mixed := strings.Replace(combined, `"timeout":3}]}`, `"timeout":3},{"type":"command","command":"x"}]}`, 1)
	m, mpath := crProject(t, []byte(`{"hooks":{"SessionStart":[`+mixed+`]}}`))
	want := "conflicting Teamup Claude SessionStart hook already exists in " + mpath
	if _, err := PlanBootstrap(m, crNewExec, crRoom); err == nil || err.Error() != want {
		t.Fatalf("install error = %v", err)
	}
	if _, err := PlanUnbootstrap(m); err == nil || err.Error() != want {
		t.Fatalf("uninstall error = %v", err)
	}
}
