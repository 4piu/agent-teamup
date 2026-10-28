package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func baseDocument(t *testing.T) Document {
	t.Helper()
	project := t.TempDir()
	active := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	// A stale session-manager.json is no longer a source of configuration.
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), []byte(`{"format_version":1,"profiles":{"old":{"adapter":"codex-app-server","sandbox":"read-only","approval_policy":"never"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	document, err := Base(active)
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func TestBaseIgnoresTheOldSettingsFile(t *testing.T) {
	document := baseDocument(t)
	if len(document.Profiles) != 0 || document.Workspace == "" {
		t.Fatalf("base = %+v", document)
	}
}

func TestSectionsBuildProfilesFromTemplatesAndMachineKeysFromThePluginFile(t *testing.T) {
	base := baseDocument(t)
	document, err := base.WithSections(
		[]byte(`{"fast":{"adapter":"codex-app-server","model":"gpt-x","reasoning_effort":"low","sandbox":"read-only","approval_policy":"never","base_instructions":"Be brief.","allow_external_clients":true},
		         "plain":{"adapter":"claude-stream-json","reasoning_effort":null}}`),
		[]byte(`{"codex_binary":"/opt/codex","claude_binary":"/opt/claude","reconciliation_initial_backoff":"7s","turn_log_max_turns_per_worker":50,"managed_claude_launch_gap_ms":0}`))
	if err != nil {
		t.Fatal(err)
	}
	fast, plain := document.Profiles["fast"], document.Profiles["plain"]
	if fast.Adapter != CodexAdapterID || fast.CodexBinary != "/opt/codex" || fast.ClaudeBinary != "" || fast.Model != "gpt-x" ||
		fast.ReasoningEffort != "low" || fast.Sandbox != "read-only" || !fast.AllowExternalClients || fast.BaseInstructions != "Be brief." || fast.Workspace != base.Workspace {
		t.Fatalf("fast = %+v", fast)
	}
	if plain.ClaudeBinary != "/opt/claude" || plain.CodexBinary != "" || plain.ReasoningEffort != "" || plain.Sandbox != "danger-full-access" || plain.ApprovalPolicy != "never" {
		t.Fatalf("plain = %+v", plain)
	}
	initial, _, err := document.ReconciliationBackoff()
	gap, _ := document.ClaudeLaunchGap()
	retention, _ := document.TurnLogRetention()
	if err != nil || initial.Seconds() != 7 || gap != 0 || retention != 50 {
		t.Fatalf("machine keys: %v %v %v %v", initial, gap, retention, err)
	}
	if _, old := document.Profiles["old"]; old {
		t.Fatal("the old settings file leaked a profile")
	}
}

func TestSectionsAbsentMeansNoNamedProfilesAndDefaults(t *testing.T) {
	document, err := baseDocument(t).WithSections(nil, nil)
	if err != nil || len(document.Profiles) != 0 {
		t.Fatalf("absent sections: %+v %v", document, err)
	}
}

func TestSectionsRefuseBadInputAndLeaveTheBaseUnchanged(t *testing.T) {
	base := baseDocument(t)
	for name, test := range map[string]struct{ templates, plugin, want string }{
		"unknown template key":  {`{"a":{"adapter":"codex-app-server","nope":1}}`, ``, "nope"},
		"duplicate template":    {`{"a":{"adapter":"codex-app-server"},"a":{"adapter":"codex-app-server"}}`, ``, "duplicate"},
		"unknown adapter":       {`{"a":{"adapter":"vim"}}`, ``, "adapter"},
		"bad template id":       {`{"A b":{"adapter":"codex-app-server"}}`, ``, "ID"},
		"unknown plugin key":    {``, `{"nope":1}`, "nope"},
		"binary with a newline": {``, `{"codex_binary":"a\nb"}`, "codex_binary"},
		"absolute state path":   {``, `{"state_path":"/tmp/x"}`, "state_path"},
		"state path escapes":    {``, `{"state_path":"../x.sqlite3"}`, "state_path"},
		"not an object":         {`[]`, ``, "object"},
	} {
		got, err := base.WithSections([]byte(test.templates), []byte(test.plugin))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err=%v want %q", name, err, test.want)
		}
		if len(got.Profiles) != 0 {
			t.Errorf("%s: returned profiles", name)
		}
	}
	if len(base.Profiles) != 0 {
		t.Fatal("the base changed")
	}
}

func TestStateFileIsOneFixedNameInTheActiveDirectory(t *testing.T) {
	if got := StateFile("/active"); got != filepath.Join("/active", DefaultStateFile) {
		t.Fatalf("state file = %q", got)
	}
	base := baseDocument(t)
	if _, err := base.WithSections(nil, []byte(`{"state_path":"db/manager.sqlite3"}`)); err == nil || !strings.Contains(err.Error(), "state_path") {
		t.Fatalf("a state_path key in the plugin section = %v, want it refused as unknown", err)
	}
}
