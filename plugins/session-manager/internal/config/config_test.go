package config

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadValidPinnedProfile(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "manager.json")
	document := `{
  "format_version": 1,
  "state_path": "state/manager.sqlite3",
  "profiles": {
    "reviewer": {
      "adapter": "codex-app-server",
      "supported_version": "0.153.4",
      "model": "gpt-5.6-luna",
      "reasoning_effort": "low",
      "sandbox": "danger-full-access",
      "approval_policy": "never",
	  "allow_external_clients": true,
      "base_instructions": "Review the assigned change."
    }
  }
}`
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.StatePath != filepath.Join(directory, "state", "manager.sqlite3") {
		t.Fatalf("state path = %q", loaded.StatePath)
	}
	if loaded.Profiles["reviewer"].Model != "gpt-5.6-luna" || !loaded.Profiles["reviewer"].AllowExternalClients || loaded.Profiles["reviewer"].Workspace != "" {
		t.Fatalf("profile = %#v", loaded.Profiles["reviewer"])
	}
}

func TestLoadEmptyProjectActiveDirectoryNeedsNoNamedProfile(t *testing.T) {
	project := t.TempDir()
	active := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	document, err := Load(active)
	if err != nil {
		t.Fatal(err)
	}
	if document.Workspace != project || len(document.Profiles) != 0 || document.StatePath != filepath.Join(active, DefaultStateFile) {
		t.Fatalf("project config = %+v", document)
	}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestBaseAcceptsClassifiedSessionManagerDataDirectory(t *testing.T) {
	project := t.TempDir()
	data := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	document, err := Base(data)
	if err != nil {
		t.Fatal(err)
	}
	if document.Workspace != project || document.StatePath != filepath.Join(data, DefaultStateFile) {
		t.Fatalf("classified data paths = %+v", document)
	}
}

func TestActiveDirectoryRebindsWorkspaceAndStateAfterMove(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first")
	active := filepath.Join(first, ".teamup", "data", "plugins", "teamup.session-manager")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"format_version":1,"state_path":"state/manager.sqlite3","profiles":{"reviewer":{"adapter":"codex-app-server","model":"gpt-5.6-luna","reasoning_effort":"low","sandbox":"danger-full-access","approval_policy":"never"}}}`)
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := Load(active)
	if err != nil {
		t.Fatal(err)
	}
	if before.Workspace != first || before.Profiles["reviewer"].Workspace != first || before.StatePath != filepath.Join(active, "state", "manager.sqlite3") {
		t.Fatalf("initial room paths = %+v", before)
	}
	second := filepath.Join(base, "second")
	if err := os.Rename(first, second); err != nil {
		t.Fatal(err)
	}
	movedActive := filepath.Join(second, ".teamup", "data", "plugins", "teamup.session-manager")
	after, err := Load(movedActive)
	if err != nil {
		t.Fatal(err)
	}
	if after.Workspace != second || after.Profiles["reviewer"].Workspace != second || after.StatePath != filepath.Join(movedActive, "state", "manager.sqlite3") {
		t.Fatalf("moved room paths = %+v", after)
	}
	retained, err := os.ReadFile(filepath.Join(movedActive, "session-manager.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(settings) != string(retained) {
		t.Fatal("moving the room rewrote its settings")
	}
}

func TestActiveDirectoryRebindsWhenOnlyTeamupDirectoryMoves(t *testing.T) {
	base := t.TempDir()
	first, second := filepath.Join(base, "first"), filepath.Join(base, "second")
	for _, workspace := range []string{first, second} {
		if err := os.MkdirAll(workspace, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	active := filepath.Join(first, ".teamup", "data", "plugins", "teamup.session-manager")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), []byte(`{"format_version":1,"profiles":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(first, ".teamup"), filepath.Join(second, ".teamup")); err != nil {
		t.Fatal(err)
	}
	movedActive := filepath.Join(second, ".teamup", "data", "plugins", "teamup.session-manager")
	document, err := Load(movedActive)
	if err != nil {
		t.Fatal(err)
	}
	if document.Workspace != second || document.StatePath != filepath.Join(movedActive, DefaultStateFile) {
		t.Fatalf("room-only move retained an old path: %+v", document)
	}
}

func TestLoadActiveDirectoryRejectsSymlinkedTreeAndExternalState(t *testing.T) {
	project := t.TempDir()
	pluginRoot := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	active := filepath.Join(pluginRoot, "active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"format_version":1,"state_path":"/tmp/external-manager.sqlite3","profiles":{}}`)
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(active); err == nil {
		t.Fatal("external session manager state path was accepted")
	}
	settings = []byte(`{"format_version":1,"state_path":` + quote(filepath.Join(active, "manager.sqlite3")) + `,"profiles":{}}`)
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(active); err == nil {
		t.Fatal("absolute room-local state path was accepted")
	}
	if err := os.Remove(filepath.Join(active, "session-manager.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(active, filepath.Join(pluginRoot, "real-active")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(pluginRoot, "real-active"), active); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(active); err == nil {
		t.Fatal("symlinked active directory was accepted")
	}
}

func TestLoadRejectsUnknownDuplicateAndCredentialFields(t *testing.T) {
	base := `{
  "format_version": 1,
  "profiles": {
    "reviewer": {
      "adapter": "codex-app-server",
      "supported_version": "0.153.4",
      "model": "gpt-5.6-luna",
      "reasoning_effort": "low",
      "sandbox": "danger-full-access",
      "approval_policy": "never"%s
    }
  }
}`
	tests := map[string]string{
		"unknown":    `,"unexpected":true`,
		"credential": `,"api_key":"secret"`,
		"duplicate":  `,"model":"other"`,
		"workspace":  `,"workspace":"/tmp/other"`,
	}
	for name, suffix := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "manager.json")
			if err := os.WriteFile(path, []byte(strings.Replace(base, "%s", suffix, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("Load accepted invalid configuration")
			}
		})
	}
}

func TestValidateAllowsNonModelEnrollmentPolicy(t *testing.T) {
	for _, adapter := range []string{CodexAdapterID, ClaudeAdapterID, CopilotAdapterID, OpenCodeAdapterID, CursorAdapterID, GrokAdapterID, KimiAdapterID, QwenAdapterID} {
		t.Run(adapter, func(t *testing.T) {
			profile := Profile{Adapter: adapter, Sandbox: "danger-full-access", ApprovalPolicy: "never"}
			if adapter == QwenAdapterID {
				profile.AuthenticationMethod = "oauth-personal"
			}
			document := Document{FormatVersion: FormatVersion, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"policy": profile}}
			if err := document.Validate(); err != nil {
				t.Fatalf("non-model profile rejected before native observation: %v", err)
			}
		})
	}
}

func TestValidateRejectsUnsupportedOrInteractiveProfile(t *testing.T) {
	valid := Profile{
		Adapter: CodexAdapterID, SupportedVersion: CodexPinnedVersion,
		Workspace: "/tmp/work", Model: "gpt-5.6-luna", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	tests := map[string]Profile{
		"sandbox":  func() Profile { value := valid; value.Sandbox = "host-root"; return value }(),
		"approval": func() Profile { value := valid; value.ApprovalPolicy = "on-request"; return value }(),
		"model":    func() Profile { value := valid; value.Model = strings.Repeat("m", MaximumTextBytes+1); return value }(),
		"effort": func() Profile {
			value := valid
			value.ReasoningEffort = strings.Repeat("e", MaximumTextBytes+1)
			return value
		}(),
	}
	for name, profile := range tests {
		t.Run(name, func(t *testing.T) {
			document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"reviewer": profile}}
			if err := document.Validate(); err == nil {
				t.Fatal("Validate accepted unsupported profile")
			}
		})
	}
}

func TestValidateAcceptsEveryExactConformedCodexVersion(t *testing.T) {
	for _, version := range []string{CodexPinnedVersion, "0.154.0"} {
		profile := Profile{
			Adapter: CodexAdapterID, SupportedVersion: version,
			Workspace: "/tmp/work", Model: "gpt-5.6-luna", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}
		document := Document{FormatVersion: FormatVersion, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"reviewer": profile}}
		if err := document.Validate(); err != nil {
			t.Fatalf("exact conformed Codex version %q rejected: %v", version, err)
		}
	}
}

func TestLoadAppliesDisclosedRuntimeDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manager.json")
	document := `{
  "format_version": 1,
  "profiles": {
    "reviewer": {
      "adapter": "codex-app-server",
      "supported_version": "0.153.4",
      "model": "gpt-5.6-luna",
      "reasoning_effort": "low"
    }
  }
}`
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	profile := loaded.Profiles["reviewer"]
	if profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		t.Fatalf("defaults = %#v", profile)
	}
}

func TestValidatePinnedClaudeProfile(t *testing.T) {
	profile := Profile{
		Adapter: ClaudeAdapterID, SupportedVersion: ClaudePinnedVersion,
		Workspace: "/tmp/work", Model: "haiku", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", ClaudeBinary: "/opt/claude",
	}
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"claude": profile}}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Profile){
		"codex binary": func(value *Profile) { value.CodexBinary = "/opt/codex" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := profile
			mutate(&invalid)
			document.Profiles["claude"] = invalid
			if err := document.Validate(); err == nil {
				t.Fatal("Validate accepted invalid Claude profile")
			}
		})
	}
}

func TestValidateOpenCodeAllowsNativeDefaultVariant(t *testing.T) {
	profile := Profile{
		Adapter: OpenCodeAdapterID, SupportedVersion: OpenCodePinnedVersion,
		Workspace: "/tmp/work", Model: "provider/nested/model",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", OpenCodeBinary: "/opt/opencode",
	}
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"opencode": profile}}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidatePinnedCopilotProfile(t *testing.T) {
	profile := Profile{
		Adapter: CopilotAdapterID, SupportedVersion: CopilotPinnedVersion,
		Workspace: "/tmp/work", Model: "auto", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", CopilotBinary: "/opt/copilot",
	}
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"copilot": profile}}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Profile){
		"codex binary":  func(value *Profile) { value.CodexBinary = "/opt/codex" },
		"claude binary": func(value *Profile) { value.ClaudeBinary = "/opt/claude" },
		"sandbox":       func(value *Profile) { value.Sandbox = "workspace-write" },
		"approval":      func(value *Profile) { value.ApprovalPolicy = "on-request" },
		"model only":    func(value *Profile) { value.ReasoningEffort = "" },
		"effort only":   func(value *Profile) { value.Model = "" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := profile
			mutate(&invalid)
			document.Profiles["copilot"] = invalid
			if err := document.Validate(); err == nil {
				t.Fatal("Validate accepted invalid Copilot profile")
			}
		})
	}
}

func TestValidatePinnedCursorProfile(t *testing.T) {
	profile := Profile{
		Adapter: CursorAdapterID, SupportedVersion: CursorPinnedVersion,
		Workspace: "/tmp/work", Model: "cursor-small", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", CursorBinary: "/opt/agent",
	}
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"cursor": profile}}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Profile){
		"codex binary":   func(value *Profile) { value.CodexBinary = "/opt/codex" },
		"copilot binary": func(value *Profile) { value.CopilotBinary = "/opt/copilot" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := profile
			mutate(&invalid)
			document.Profiles["cursor"] = invalid
			if err := document.Validate(); err == nil {
				t.Fatal("Validate accepted invalid Cursor profile")
			}
		})
	}
}

func TestValidatePinnedCandidateACPProfiles(t *testing.T) {
	tests := map[string]Profile{
		"grok": {
			Adapter: GrokAdapterID, SupportedVersion: GrokPinnedVersion,
			Workspace: "/tmp/work", Model: "grok-code-fast-1", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", GrokBinary: "/opt/grok",
		},
		"kimi": {
			Adapter: KimiAdapterID, SupportedVersion: KimiPinnedVersion,
			Workspace: "/tmp/work", Model: "kimi-code", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", KimiBinary: "/opt/kimi",
		},
		"qwen": {
			Adapter: QwenAdapterID, SupportedVersion: QwenPinnedVersion,
			Workspace: "/tmp/work", Model: "qwen3-coder", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", QwenBinary: "/opt/qwen",
			AuthenticationMethod: "qwen-oauth",
		},
	}
	for name, profile := range tests {
		t.Run(name, func(t *testing.T) {
			document := Document{FormatVersion: FormatVersion, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{name: profile}}
			if err := document.Validate(); err != nil {
				t.Fatal(err)
			}
			invalid := profile
			invalid.SupportedVersion = "latest"
			document.Profiles[name] = invalid
			if err := document.Validate(); err != nil {
				t.Fatalf("version diagnostic rejected: %v", err)
			}
			invalid = profile
			invalid.CodexBinary = "/opt/codex"
			document.Profiles[name] = invalid
			if err := document.Validate(); err == nil {
				t.Fatal("Validate accepted a cross-adapter binary")
			}
		})
	}
}

func TestValidateCandidateAuthenticationMethodScope(t *testing.T) {
	qwen := Profile{
		Adapter: QwenAdapterID, SupportedVersion: QwenPinnedVersion,
		Workspace: "/tmp/work", Model: "qwen3-coder", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", QwenBinary: "/opt/qwen",
	}
	document := Document{FormatVersion: FormatVersion, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"qwen": qwen}}
	if err := document.Validate(); err == nil {
		t.Fatal("Validate accepted a Qwen profile without an explicit authentication method")
	}
	grok := Profile{
		Adapter: GrokAdapterID, SupportedVersion: GrokPinnedVersion,
		Workspace: "/tmp/work", Model: "grok-code-fast-1", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", GrokBinary: "/opt/grok",
		AuthenticationMethod: "grok.com",
	}
	document.Profiles = map[string]Profile{"grok": grok}
	if err := document.Validate(); err == nil {
		t.Fatal("Validate accepted a redundant authentication method outside Qwen")
	}
	qwen.AuthenticationMethod = strings.Repeat("a", MaximumAuthMethodBytes+1)
	document.Profiles = map[string]Profile{"qwen": qwen}
	if err := document.Validate(); err == nil {
		t.Fatal("Validate accepted an oversized Qwen authentication method")
	}
	qwen.AuthenticationMethod = "fixture"
	qwen.Model = strings.Repeat("m", MaximumACPChoiceBytes+1)
	document.Profiles = map[string]Profile{"qwen": qwen}
	if err := document.Validate(); err == nil {
		t.Fatal("Validate accepted an oversized ACP model choice")
	}
}

func TestValidatePinnedOpenCodeProfile(t *testing.T) {
	profile := Profile{
		Adapter: OpenCodeAdapterID, SupportedVersion: OpenCodePinnedVersion,
		Workspace: "/tmp/work", Model: "opencode/fixture", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", OpenCodeBinary: "/opt/opencode",
	}
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"opencode": profile}}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Profile){
		"codex binary":   func(value *Profile) { value.CodexBinary = "/opt/codex" },
		"claude binary":  func(value *Profile) { value.ClaudeBinary = "/opt/claude" },
		"copilot binary": func(value *Profile) { value.CopilotBinary = "/opt/copilot" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := profile
			mutate(&invalid)
			document.Profiles["opencode"] = invalid
			if err := document.Validate(); err == nil {
				t.Fatal("Validate accepted invalid OpenCode profile")
			}
		})
	}
}

func TestValidateRejectsCrossAdapterBinary(t *testing.T) {
	profile := Profile{
		Adapter: CodexAdapterID, SupportedVersion: CodexPinnedVersion,
		Workspace: "/tmp/work", Model: "gpt-5.6-luna", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", ClaudeBinary: "/opt/claude",
	}
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"codex": profile}}
	if err := document.Validate(); err == nil {
		t.Fatal("Validate accepted Claude executable in Codex profile")
	}
}

func TestValidateRejectsExternalClientsForNonCodexAdapters(t *testing.T) {
	profiles := []Profile{
		{
			Adapter: ClaudeAdapterID, SupportedVersion: ClaudePinnedVersion,
			Workspace: "/tmp/work", Model: "haiku", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", AllowExternalClients: true,
		},
		{
			Adapter: CopilotAdapterID, SupportedVersion: CopilotPinnedVersion,
			Workspace: "/tmp/work", Model: "auto", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", AllowExternalClients: true,
		},
		{
			Adapter: CursorAdapterID, SupportedVersion: CursorPinnedVersion,
			Workspace: "/tmp/work", Model: "cursor-small", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", AllowExternalClients: true,
		},
		{
			Adapter: OpenCodeAdapterID, SupportedVersion: OpenCodePinnedVersion,
			Workspace: "/tmp/work", Model: "opencode/fixture", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never", AllowExternalClients: true,
		},
	}
	for _, profile := range profiles {
		document := Document{FormatVersion: FormatVersion, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{"worker": profile}}
		if err := document.Validate(); err == nil || !strings.Contains(err.Error(), "valid only for a Codex profile") {
			t.Fatalf("external clients accepted for adapter %q: %v", profile.Adapter, err)
		}
	}
}

func quote(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
}

func TestTurnLogRetentionDefaultsAndRejectsNonPositiveValues(t *testing.T) {
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{}}
	if got, err := document.TurnLogRetention(); err != nil || got != 2000 {
		t.Fatalf("default = %d %v", got, err)
	}
	document.TurnLogMaxTurnsPerWorker = 50
	if got, err := document.TurnLogRetention(); err != nil || got != 50 {
		t.Fatalf("configured = %d %v", got, err)
	}
	if err := document.Validate(); err != nil {
		t.Fatal(err)
	}
	document.TurnLogMaxTurnsPerWorker = -1
	if err := document.Validate(); err == nil {
		t.Fatal("a negative turn_log_max_turns_per_worker was accepted")
	}
}

func TestTurnLogRetentionIsReadFromThePluginPrivateJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"format_version":1,"state_path":"state.sqlite3","turn_log_max_turns_per_worker":7,"profiles":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	document, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := document.TurnLogRetention(); err != nil || got != 7 {
		t.Fatalf("loaded = %d %v", got, err)
	}
}

func TestProcessObservationMaximumPreviewSettings(t *testing.T) {
	document := Document{ProcessScanIntervalSeconds: 3600, ProcessArgvPreviewBytes: 16 << 10, ProcessCWDPreviewBytes: 16 << 10}
	interval, argv, cwd := document.ProcessObservationSettings()
	if interval != time.Hour || argv != 16<<10 || cwd != 16<<10 {
		t.Fatalf("settings=%v,%d,%d", interval, argv, cwd)
	}
	document.ProcessArgvPreviewBytes++
	if err := document.Validate(); err == nil {
		t.Fatal("oversized argv preview accepted")
	}
}

// C-5: the Claude launch gap defaults to 3 s, accepts 0 to 60000 ms, and refuses anything else, including a string.
func TestClaudeLaunchGapDefaultsAndBounds(t *testing.T) {
	document := Document{FormatVersion: 1, StatePath: "/tmp/state.sqlite3", Profiles: map[string]Profile{}}
	if got, err := document.ClaudeLaunchGap(); err != nil || got != 3*time.Second {
		t.Fatalf("default = %v %v", got, err)
	}
	for ms, want := range map[int]time.Duration{0: 0, 1500: 1500 * time.Millisecond, 60000: time.Minute} {
		value := ms
		document.ManagedClaudeLaunchGapMs = &value
		if got, err := document.ClaudeLaunchGap(); err != nil || got != want {
			t.Fatalf("%d ms = %v %v", ms, got, err)
		}
		if err := document.Validate(); err != nil {
			t.Fatalf("%d ms refused: %v", ms, err)
		}
	}
	for _, ms := range []int{-1, 60001, math.MaxInt, math.MaxInt64 / int(time.Millisecond), math.MaxInt64/int(time.Millisecond) + 1, math.MinInt} {
		value := ms
		document.ManagedClaudeLaunchGapMs = &value
		if err := document.Validate(); err == nil {
			t.Fatalf("%d ms accepted", ms)
		}
	}
}

func TestClaudeLaunchGapIsReadFromThePluginPrivateJSON(t *testing.T) {
	load := func(body string) (Document, error) {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	document, err := load(`{"format_version":1,"state_path":"state.sqlite3","managed_claude_launch_gap_ms":0,"profiles":{}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := document.ClaudeLaunchGap(); err != nil || got != 0 {
		t.Fatalf("an explicit 0 = %v %v", got, err)
	}
	if document, err = load(`{"format_version":1,"state_path":"state.sqlite3","profiles":{}}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := document.ClaudeLaunchGap(); got != 3*time.Second {
		t.Fatalf("a missing key = %v", got)
	}
	for _, body := range []string{
		`{"format_version":1,"state_path":"state.sqlite3","managed_claude_launch_gap_ms":9223372036854775807,"profiles":{}}`,
		`{"format_version":1,"state_path":"state.sqlite3","managed_claude_launch_gap_ms":-1,"profiles":{}}`,
		`{"format_version":1,"state_path":"state.sqlite3","managed_claude_launch_gap_ms":60001,"profiles":{}}`,
		`{"format_version":1,"state_path":"state.sqlite3","managed_claude_launch_gap_ms":"3000","profiles":{}}`,
	} {
		if _, err := load(body); err == nil {
			t.Fatalf("accepted: %s", body)
		}
	}
}
