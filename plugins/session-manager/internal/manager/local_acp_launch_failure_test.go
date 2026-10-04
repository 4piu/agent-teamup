package manager

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestLocalACPRuntimeLaunchFailureReturnsNilController(t *testing.T) {
	for _, adapter := range []string{
		config.CopilotAdapterID, config.CursorAdapterID, config.GrokAdapterID,
		config.KimiAdapterID, config.QwenAdapterID,
	} {
		t.Run(adapter, func(t *testing.T) {
			directory := t.TempDir()
			missingExecutable := filepath.Join(directory, "missing-harness")
			profile := config.Profile{
				Adapter: adapter, Workspace: directory,
				Model: "fixture-model", ReasoningEffort: "low",
				Sandbox: "danger-full-access", ApprovalPolicy: "never",
				CopilotBinary: missingExecutable, CursorBinary: missingExecutable,
				GrokBinary: missingExecutable, KimiBinary: missingExecutable, QwenBinary: missingExecutable,
			}
			var controller any
			var err error
			switch adapter {
			case config.CopilotAdapterID:
				controller, err = NewLocalCopilotRuntime([]string{}).Launch(context.Background(), profile)
			case config.CursorAdapterID:
				controller, err = NewLocalCursorRuntime([]string{}).Launch(context.Background(), profile)
			default:
				runtime, runtimeErr := NewLocalCandidateACPRuntime(adapter, []string{})
				if runtimeErr != nil {
					t.Fatal(runtimeErr)
				}
				controller, err = runtime.Launch(context.Background(), profile)
			}
			if err == nil {
				t.Fatal("missing executable launch succeeded")
			}
			// A typed nil would pass the manager's non-nil ownership checks and
			// incorrectly enter cleanup despite having launched no process.
			if controller != nil {
				t.Fatalf("failed launch returned a non-nil controller: %T", controller)
			}
		})
	}
}
