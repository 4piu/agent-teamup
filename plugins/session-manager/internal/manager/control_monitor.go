package manager

import (
	"context"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) retainControl(bindingID string, control *managedControl) {
	manager.mu.Lock()
	manager.controls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeControllerExit(bindingID, control)
}

func (manager *NativeManager) observeControllerExit(bindingID string, control *managedControl) {
	<-control.controller.Done()
	for {
		// Pointer identity is the process-local control generation fence. Keep
		// it locked across the durable read/CAS so a replacement controller can
		// never be mistaken for the process whose Done signal fired.
		manager.mu.Lock()
		if manager.controls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && binding.ControllerState == "none" && binding.ActiveCommandID == "" {
			delete(manager.controls, bindingID)
			cancel()
			manager.mu.Unlock()
			manager.cleanupControl(control)
			return
		}
		if err == nil {
			_, err = manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, binding.Revision, store.EvidenceOwnedProcessAbsent)
		}
		cancel()
		if err == nil {
			delete(manager.controls, bindingID)
			manager.mu.Unlock()
			manager.cleanupControl(control)
			return
		}
		manager.mu.Unlock()

		// A concurrent mutation may own the binding when Done arrives. Wait for
		// its terminal transaction, then reconcile against the latest durable
		// revision. This closes the old one-shot stale-revision race.
		if !errors.Is(err, store.ErrReserved) && !errors.Is(err, store.ErrRevision) {
			return
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}
}

func (manager *NativeManager) cleanupControl(control *managedControl) {
	_ = control.lifecycle.Close()
	_ = control.cleanup()
}

func (manager *NativeManager) retainClaudeControl(bindingID string, control *managedClaudeControl) {
	manager.mu.Lock()
	manager.claudeControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeClaudeControllerExit(bindingID, control)
}

func (manager *NativeManager) observeClaudeControllerExit(bindingID string, control *managedClaudeControl) {
	<-control.controller.Done()
	for {
		manager.mu.Lock()
		if manager.claudeControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && binding.ControllerState == "none" && binding.ActiveCommandID == "" {
			delete(manager.claudeControls, bindingID)
			cancel()
			manager.mu.Unlock()
			_ = control.plane.Close()
			return
		}
		if err == nil {
			_, err = manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, binding.Revision, store.EvidenceOwnedProcessAbsent)
		}
		cancel()
		if err == nil {
			delete(manager.claudeControls, bindingID)
			manager.mu.Unlock()
			_ = control.plane.Close()
			return
		}
		manager.mu.Unlock()
		if !errors.Is(err, store.ErrReserved) && !errors.Is(err, store.ErrRevision) {
			return
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}
}

func (manager *NativeManager) retainCopilotControl(bindingID string, control *managedCopilotControl) {
	manager.mu.Lock()
	manager.copilotControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeCopilotControlExit(bindingID, control)
}

func (manager *NativeManager) observeCopilotControlExit(bindingID string, control *managedCopilotControl) {
	select {
	case <-control.controller.Done():
	case <-control.bridge.Done():
	}
	for {
		manager.mu.Lock()
		if manager.copilotControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && binding.ControllerState == "none" && binding.ActiveCommandID == "" {
			delete(manager.copilotControls, bindingID)
			cancel()
			manager.mu.Unlock()
			manager.cleanupCopilotControl(control)
			return
		}
		if err == nil {
			_, err = manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, binding.Revision, store.EvidenceOwnedProcessAbsent)
		}
		cancel()
		if err == nil {
			delete(manager.copilotControls, bindingID)
			manager.mu.Unlock()
			manager.cleanupCopilotControl(control)
			return
		}
		manager.mu.Unlock()
		if !errors.Is(err, store.ErrReserved) && !errors.Is(err, store.ErrRevision) {
			return
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}
}

func (manager *NativeManager) cleanupCopilotControl(control *managedCopilotControl) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseStepTimeout)
	defer cancel()
	_ = control.bridge.Close(ctx)
	_ = control.controller.Close(ctx)
}

func (manager *NativeManager) retainOpenCodeControl(bindingID string, control *managedOpenCodeControl) {
	manager.mu.Lock()
	manager.openCodeControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeOpenCodeControlExit(bindingID, control)
}

func (manager *NativeManager) observeOpenCodeControlExit(bindingID string, control *managedOpenCodeControl) {
	<-control.controller.Done()
	for {
		manager.mu.Lock()
		if manager.openCodeControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && binding.ControllerState == "none" && binding.ActiveCommandID == "" {
			delete(manager.openCodeControls, bindingID)
			cancel()
			manager.mu.Unlock()
			return
		}
		if err == nil {
			_, err = manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, binding.Revision, store.EvidenceOwnedProcessAbsent)
		}
		cancel()
		if err == nil {
			delete(manager.openCodeControls, bindingID)
			manager.mu.Unlock()
			return
		}
		manager.mu.Unlock()
		if !errors.Is(err, store.ErrReserved) && !errors.Is(err, store.ErrRevision) {
			return
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}
}
