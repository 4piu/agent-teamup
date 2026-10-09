package manager

import (
	"context"
	"fmt"
	"strings"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
)

type acpNativeController interface {
	Close(context.Context) error
	Done() <-chan struct{}
}

// acpStartupCleanup settles provisional native cleanup before a failure receipt
// commits. A failed close retains the same handles for explicit owned cleanup.
type acpStartupCleanup struct {
	acquisition *nativeAcquisition
	controller  acpNativeController
	bridge      CopilotBridge
	descriptor  CandidateACPDescriptor
}

func (cleanup *acpStartupCleanup) finish(ctx context.Context, finish func() service.Outcome) service.Outcome {
	if cleanup.controller != nil {
		if err := cleanup.acquisition.closeWithHandback(cleanup.controller, false); err != nil {
			return cleanup.failed(ctx, "native termination", err)
		}
	}
	if cleanup.bridge != nil {
		closeCtx, cancel := boundedContext(context.Background(), releaseStepTimeout)
		err := cleanup.bridge.Close(closeCtx)
		cancel()
		if err != nil {
			return cleanup.failed(ctx, "bridge shutdown", err)
		}
	}
	if cleanup.controller == nil && cleanup.acquisition.launchAttempt != nil && cleanup.acquisition.launchAttempt.State == "unresolved" {
		summary := "the attempted native launch returned no owned handle; cleanup remains unresolved"
		if cleanup.acquisition.launchError != nil {
			summary += "; " + copilotFailureSummary(cleanup.descriptor.Label+" launch", cleanup.acquisition.launchError)
		}
		return cleanup.acquisition.manager.finishFailure(ctx, cleanup.acquisition.commandID, "outcome_unknown", "state_unknown", summary)
	}
	outcome := finish()
	if cleanup.controller != nil && cleanup.acquisition.bindingID != "" {
		// A rejected enrollment frees its provisional identity only after its
		// definite failure receipt and verified native exit are both recorded.
		cleanup.acquisition.manager.ownershipAfterVerifiedExit(cleanup.acquisition.bindingID, cleanup.acquisition.commandID, cleanup.acquisition.owner)
	}
	return outcome
}

func (cleanup *acpStartupCleanup) failed(ctx context.Context, step string, err error) service.Outcome {
	cleanup.retain()
	cause := []rune(strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "?"), "\x00", "?"))
	if len(cause) > 180 {
		cause = cause[:180]
	}
	summary := fmt.Sprintf("%s cleanup could not verify %s: %s; owned handles are retained for cleanup", cleanup.descriptor.Label, step, string(cause))
	if cleanup.acquisition.bindingID != "" {
		return cleanup.acquisition.manager.finishFailure(ctx, cleanup.acquisition.commandID, "outcome_unknown", "state_unknown", summary)
	}
	return service.Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: summary}
}

func (cleanup *acpStartupCleanup) retain() {
	acquisition := cleanup.acquisition
	key := acquisition.bindingID
	if key == "" {
		// This is a cleanup-only key for a launch rejected before reservation.
		key = acquisition.commandID
	}
	manager := acquisition.manager
	manager.mu.Lock()
	defer manager.mu.Unlock()
	// Binding reservations normally prevent collisions. Prebinding failures
	// can share a command, so use cleanup-only keys instead of replacing any
	// controller already retained under that key.
	for suffix := 0; ; suffix++ {
		if manager.copilotControls[key] == nil && manager.cursorControls[key] == nil && manager.candidateControls[key] == nil {
			break
		}
		key = fmt.Sprintf("%s/cleanup/%d", acquisition.commandID, suffix)
	}
	switch cleanup.descriptor.AdapterID {
	case config.CopilotAdapterID:
		var controller CopilotController
		if cleanup.controller != nil {
			controller = cleanup.controller.(CopilotController)
		}
		manager.copilotControls[key] = &managedCopilotControl{controller: controller, bridge: cleanup.bridge, owner: acquisition.owner, exit: &acquisition.exit}
	case config.CursorAdapterID:
		var controller CursorController
		if cleanup.controller != nil {
			controller = cleanup.controller.(CursorController)
		}
		manager.cursorControls[key] = &managedCursorControl{controller: controller, bridge: cleanup.bridge, owner: acquisition.owner, exit: &acquisition.exit}
	default:
		var controller CopilotController
		if cleanup.controller != nil {
			controller = cleanup.controller.(CopilotController)
		}
		manager.candidateControls[key] = &managedCandidateACPControl{controller: controller, bridge: cleanup.bridge, descriptor: cleanup.descriptor, owner: acquisition.owner, exit: &acquisition.exit}
	}
}
