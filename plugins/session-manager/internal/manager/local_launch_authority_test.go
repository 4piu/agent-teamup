package manager

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestLocalRuntimeEntriesRejectZeroAndStaleAuthorityBeforeLaunch(t *testing.T) {
	ctx := context.Background()
	profile := config.Profile{}
	codexRuntime := &LocalCodexRuntime{}
	claudeRuntime := NewLocalClaudeRuntime([]string{})
	openCodeRuntime := &LocalOpenCodeRuntime{}
	copilotRuntime := NewLocalCopilotRuntime([]string{})
	cursorRuntime := NewLocalCursorRuntime([]string{})
	type entry struct {
		name    string
		runtime any
		launch  func(RegisteredBinding) (any, error)
	}
	entries := []entry{
		{"codex", codexRuntime, func(a RegisteredBinding) (any, error) { return codexRuntime.Launch(ctx, a, profile) }},
		{"claude-new", claudeRuntime, func(a RegisteredBinding) (any, error) { return claudeRuntime.LaunchNew(ctx, a, profile, "", "") }},
		{"claude-resume", claudeRuntime, func(a RegisteredBinding) (any, error) { return claudeRuntime.LaunchResume(ctx, a, profile, "", "") }},
		{"opencode", openCodeRuntime, func(a RegisteredBinding) (any, error) { return openCodeRuntime.Launch(ctx, a, profile) }},
		{"copilot", copilotRuntime, func(a RegisteredBinding) (any, error) { return copilotRuntime.Launch(ctx, a, profile) }},
		{"cursor", cursorRuntime, func(a RegisteredBinding) (any, error) { return cursorRuntime.Launch(ctx, a, profile) }},
	}
	for _, adapter := range []string{config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID} {
		r, err := NewLocalCandidateACPRuntime(adapter, []string{})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry{adapter, r, func(a RegisteredBinding) (any, error) { return r.Launch(ctx, a, profile) }})
	}
	for _, e := range entries {
		t.Run(e.name, func(t *testing.T) {
			stale := testRegisteredBinding(e.runtime)
			stale.lifetime.ended.Store(true)
			for _, a := range []RegisteredBinding{{}, stale, testRegisteredBinding(new(int))} {
				controller, err := e.launch(a)
				if controller != nil || err == nil || !strings.Contains(err.Error(), "current registered binding authority is required") || !nativeprocess.NeverStarted(err) {
					t.Fatalf("invalid authority crossed runtime entry: controller=%T err=%v", controller, err)
				}
			}
		})
	}
}

func TestLocalNonACPRuntimeExecFailureReturnsNoStartProof(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "missing-harness")
	profile := config.Profile{Workspace: t.TempDir(), CodexBinary: missing, OpenCodeBinary: missing, ClaudeBinary: missing, Sandbox: "danger-full-access", ApprovalPolicy: "never"}
	codexRuntime := &LocalCodexRuntime{launchStdio: codex.Launch, launchUnix: codex.LaunchUnix}
	openCodeRuntime := &LocalOpenCodeRuntime{}
	claudeRuntime := NewLocalClaudeRuntime([]string{})
	for _, e := range []struct {
		name   string
		launch func() (any, error)
	}{
		{"codex", func() (any, error) { return codexRuntime.Launch(ctx, testRegisteredBinding(codexRuntime), profile) }},
		{"opencode", func() (any, error) {
			return openCodeRuntime.Launch(ctx, testRegisteredBinding(openCodeRuntime), profile)
		}},
		{"claude", func() (any, error) {
			return claudeRuntime.LaunchNew(ctx, testRegisteredBinding(claudeRuntime), profile, nativeThread, "{}")
		}},
	} {
		t.Run(e.name, func(t *testing.T) {
			controller, err := e.launch()
			if controller != nil || !nativeprocess.NeverStarted(err) {
				t.Fatalf("exec failure lost no-start proof: controller=%T err=%v", controller, err)
			}
		})
	}
}
