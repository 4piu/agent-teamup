package codex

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

// CR-1 (P8 R-23a) for Codex: the owner's real .codex files from the live
// project (paths scrubbed), plus an unrelated hook beside Teamup's, an older
// attach shape and a mixed group.
const (
	crRoom       = "prj_00000000000000000000000000"
	crExecutable = "/new/release/bin/teamup"
	crCodex      = "/usr/local/bin/codex"
)

func crProject(t *testing.T, config, hooks string) (root string) {
	t.Helper()
	root = t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if config != "" {
		data, err := os.ReadFile(filepath.Join("testdata", config))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if hooks != "" {
		if err := os.WriteFile(filepath.Join(root, ".codex", "hooks.json"), []byte(hooks), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func crOwnerHooks(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "owner-hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func crChange(t *testing.T, plan BootstrapPlan, name string) BootstrapChange {
	t.Helper()
	for _, change := range plan.Changes {
		if filepath.Base(change.Path) == name {
			return change
		}
	}
	t.Fatalf("no %s change", name)
	return BootstrapChange{}
}

func crSessionStart(t *testing.T, data []byte) []any {
	t.Helper()
	var document struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	return document.Hooks["SessionStart"]
}

func TestCR1OwnerFilesInstallIdempotently(t *testing.T) {
	root := crProject(t, "owner-config.toml", crOwnerHooks(t))
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath(crExecutable), codexFixtureProgram(crCodex), crRoom)
	if err != nil {
		t.Fatalf("owner files refused: %v", err)
	}
	config := string(crChange(t, plan, "config.toml").After)
	if !strings.Contains(config, "model_auto_compact_token_limit = 200000") || !strings.Contains(config, `command = "`+connectortest.NativeFixturePath(crExecutable)+`"`) || strings.Contains(config, "/old/release/") {
		t.Fatalf("config = %s", config)
	}
	hooks := crSessionStart(t, crChange(t, plan, "hooks.json").After)
	want, _ := json.Marshal([]any{codexOwnedGroup(codexOwnedHooks[0])})
	got, _ := json.Marshal(hooks)
	if !bytes.Equal(want, got) {
		t.Fatalf("hooks = %s", got)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	again, err := PlanBootstrap(root, connectortest.NativeFixturePath(crExecutable), codexFixtureProgram(crCodex), crRoom)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range again.Changes {
		if !bytes.Equal(change.Before, change.After) {
			t.Fatalf("second install would change %s", change.Path)
		}
	}
}

func TestCR1OlderAttachShapeIsRefreshedInPlaceAndOthersKept(t *testing.T) {
	other := `{"matcher":"^startup$","hooks":[{"type":"command","command":"my-startup","timeout":5}]}`
	older := `{"matcher":"startup","hooks":[{"type":"mcp_tool","server":"teamup","tool":"attach","input":{"native_subject":"${session_id}"},"timeout":10}]}`
	root := crProject(t, "", `{"theme":"x","hooks":{"SessionStart":[`+other+`,`+older+`],"Stop":[{"hooks":[{"type":"command","command":"bye"}]}]}}`)
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath(crExecutable), codexFixtureProgram(crCodex), crRoom)
	if err != nil {
		t.Fatalf("older shape refused: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(crChange(t, plan, "hooks.json").After, &document); err != nil {
		t.Fatal(err)
	}
	var first any
	_ = json.Unmarshal([]byte(other), &first)
	hooks := crSessionStart(t, crChange(t, plan, "hooks.json").After)
	if len(hooks) != 2 || !reflect.DeepEqual(hooks[0], first) {
		t.Fatalf("unrelated hook moved or changed: %v", hooks)
	}
	wantAttach, _ := json.Marshal(codexOwnedGroup(codexOwnedHooks[0]))
	gotAttach, _ := json.Marshal(hooks[1])
	if !bytes.Equal(wantAttach, gotAttach) {
		t.Fatalf("attach hook not refreshed in place: %s", gotAttach)
	}
	if document["theme"] != "x" || document["hooks"].(map[string]any)["Stop"] == nil {
		t.Fatalf("unrelated settings changed: %v", document)
	}
	// Uninstall removes the Teamup group of any shape and keeps the rest.
	un := crProject(t, "", `{"hooks":{"SessionStart":[`+other+`,`+older+`]}}`)
	removed, err := PlanUnbootstrap(un)
	if err != nil {
		t.Fatal(err)
	}
	left := crSessionStart(t, crChange(t, removed, "hooks.json").After)
	if len(left) != 1 || !reflect.DeepEqual(left[0], first) {
		t.Fatalf("uninstall left %v", left)
	}
}

func TestCR1MixedAttachGroupIsRefusedNamingEventAndFile(t *testing.T) {
	root := crProject(t, "", `{"hooks":{"SessionStart":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"attach","input":{}},{"type":"command","command":"x"}]}]}}`)
	path := filepath.Join(root, ".codex", "hooks.json")
	want := "conflicting Teamup Codex SessionStart hook already exists in " + path
	if _, err := PlanBootstrap(root, connectortest.NativeFixturePath(crExecutable), codexFixtureProgram(crCodex), crRoom); err == nil || err.Error() != want {
		t.Fatalf("install error = %v", err)
	}
	if _, err := PlanUnbootstrap(root); err == nil || err.Error() != want {
		t.Fatalf("uninstall error = %v", err)
	}
}
