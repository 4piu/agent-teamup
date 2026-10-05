package store

import (
	"errors"
	"testing"
)

func transitionBinding() Binding {
	model, effort, sandbox, observed := "luna", "low", "danger-full-access", "2026-10-05T00:00:00Z"
	return Binding{
		NativeLocator: "thread-1", MemberID: "member-1", BindingState: "managed", ConversationState: "available",
		ControllerState: "starting", TurnState: "idle", AttachmentState: "unknown", PauseState: "none",
		RequestedSettings: Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox},
		EffectiveSettings: Settings{Model: &model, ObservedAt: &observed},
	}
}

func TestCompleteTransitionResumeAttachKeepsJournalOpen(t *testing.T) {
	b := transitionBinding()
	b.PauseState = "resuming"
	got, err := completeTransition(b, Journal{Operation: "controller.acquire", Origin: JournalOriginCoreCommand, HasServiceContext: true}, "succeeded", Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if got.journalTerminal != "" || got.journalPhase != "resume_attached" || got.reportPending ||
		got.binding.PauseState != "resuming" || got.binding.ControllerState != "ready" || got.binding.DesiredRunning {
		t.Fatalf("resume attach = %+v", got)
	}
}

func TestCompleteTransitionReportEligibilityByOrigin(t *testing.T) {
	b := transitionBinding()
	b.ControllerState, b.AttachmentState = "stopping", "online"
	for origin, want := range map[string]bool{JournalOriginCoreCommand: true, JournalOriginManagerRecovery: false} {
		got, err := completeTransition(b, Journal{Operation: "controller.release", Origin: origin}, "succeeded", Patch{})
		if err != nil || got.reportPending != want || got.journalTerminal != "succeeded" || got.journalPhase != "terminal" ||
			got.binding.ControllerState != "none" || got.binding.AttachmentState != "unknown" {
			t.Fatalf("%s release = %+v err=%v", origin, got, err)
		}
	}
}

// Configure success is defined per operation: a working turn with unknown
// attachment and a ready controller is a valid result, not an invariant breach.
func TestCompleteTransitionConfigureKeepsWorkingTurn(t *testing.T) {
	b := transitionBinding()
	b.ControllerState, b.TurnState, b.AttachmentState = "ready", "working", "unknown"
	got, err := completeTransition(b, Journal{Operation: "worker.configure", Origin: JournalOriginCoreCommand}, "succeeded", Patch{})
	if err != nil || got.binding.TurnState != "working" || got.binding.AttachmentState != "unknown" || got.binding.ControllerState != "ready" {
		t.Fatalf("configure = %+v err=%v", got, err)
	}
}

func TestCompleteTransitionUncertainResumeMarksPauseError(t *testing.T) {
	b := transitionBinding()
	b.PauseState = "resuming"
	got, err := completeTransition(b, Journal{Operation: "controller.acquire", Origin: JournalOriginCoreCommand}, "outcome_unknown", Patch{})
	if err != nil || got.binding.PauseState != "error" || got.binding.ControllerState != "unknown" || got.reportPending || got.journalTerminal != "outcome_unknown" {
		t.Fatalf("uncertain resume = %+v err=%v", got, err)
	}
}

func TestCompleteTransitionRejectsUnsafeSuccess(t *testing.T) {
	b := transitionBinding()
	b.NativeLocator = ""
	if _, err := completeTransition(b, Journal{Operation: "worker.spawn", Origin: JournalOriginCoreCommand}, "succeeded", Patch{}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("spawn without native identity accepted: %v", err)
	}
}
