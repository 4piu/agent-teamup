package manager

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/grokacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/kimiacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/qwenacp"
)

func TestCandidateRuntimePinnedVersionsStayAligned(t *testing.T) {
	if config.GrokPinnedVersion != grokacp.PinnedVersion || config.KimiPinnedVersion != kimiacp.PinnedVersion || config.QwenPinnedVersion != qwenacp.PinnedVersion {
		t.Fatal("candidate profile and transport version pins drifted")
	}
}

func TestLocalCandidateRuntimeDescriptorsAndPrepare(t *testing.T) {
	directory := t.TempDir()
	teamup := executableFixture(t, directory, "teamup")
	tests := []struct {
		adapter, version, executable string
		profile                      config.Profile
	}{
		{config.GrokAdapterID, config.GrokPinnedVersion, "grok", config.Profile{GrokBinary: filepath.Join(directory, "grok")}},
		{config.KimiAdapterID, config.KimiPinnedVersion, "kimi", config.Profile{KimiBinary: filepath.Join(directory, "kimi")}},
		{config.QwenAdapterID, config.QwenPinnedVersion, "qwen", config.Profile{QwenBinary: filepath.Join(directory, "qwen"), AuthenticationMethod: "fixture"}},
	}
	for _, test := range tests {
		t.Run(test.executable, func(t *testing.T) {
			executableFixture(t, directory, test.executable)
			runtime, err := NewLocalCandidateACPRuntime(test.adapter, []string{"PATH=" + directory})
			if err != nil {
				t.Fatal(err)
			}
			if runtime.Descriptor().AdapterID != test.adapter || runtime.Descriptor().Version != test.version {
				t.Fatalf("descriptor = %+v", runtime.Descriptor())
			}
			profile := test.profile
			profile.Adapter, profile.SupportedVersion = test.adapter, test.version
			profile.Workspace, profile.TeamupBinary = directory, teamup
			profile.Model, profile.ReasoningEffort = "fixture-model", "low"
			profile.Sandbox, profile.ApprovalPolicy = "danger-full-access", "never"
			prepared, err := runtime.Prepare(profile)
			if err != nil {
				t.Fatal(err)
			}
			if prepared.TeamupBinary != teamup {
				t.Fatalf("teamup binary = %q", prepared.TeamupBinary)
			}
		})
	}
	if _, err := NewLocalCandidateACPRuntime("unknown", os.Environ()); err == nil {
		t.Fatal("unknown candidate runtime was accepted")
	}
}

func TestCandidateSettingsMatchPreservesHarnessShapes(t *testing.T) {
	tests := []struct {
		name    string
		profile config.Profile
		options []map[string]any
	}{
		{"grok typed", config.Profile{Adapter: config.GrokAdapterID, Model: "grok", ReasoningEffort: "low"}, []map[string]any{
			{"id": "model", "currentValue": map[string]any{"value": "grok"}},
			{"id": "reasoning_effort", "currentValue": map[string]any{"value": "low"}},
		}},
		{"kimi scalar", config.Profile{Adapter: config.KimiAdapterID, Model: "kimi", ReasoningEffort: "low"}, []map[string]any{
			{"id": "mode", "currentValue": "default"}, {"id": "model", "currentValue": "kimi"}, {"id": "thinking", "currentValue": "low"},
		}},
		{"qwen scalar", config.Profile{Adapter: config.QwenAdapterID, Model: "qwen", ReasoningEffort: "low"}, []map[string]any{
			{"id": "mode", "currentValue": "yolo"}, {"id": "model", "currentValue": "qwen"}, {"id": "reasoning_effort", "currentValue": "low"},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if !candidateSettingsMatch(test.profile, copilotacp.Session{ID: "00000000-0000-4000-8000-000000000001", ConfigOptions: test.options}) {
				t.Fatal("matching complete settings were rejected")
			}
			incomplete := append([]map[string]any(nil), test.options[:len(test.options)-1]...)
			if candidateSettingsMatch(test.profile, copilotacp.Session{ConfigOptions: incomplete}) {
				t.Fatal("incomplete settings were accepted")
			}
		})
	}
}
