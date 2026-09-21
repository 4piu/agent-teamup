package manager

import (
	"context"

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
	manager.mu.Lock()
	current := manager.controls[bindingID]
	manager.mu.Unlock()
	if current != control {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
	_, err := manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, control.revision, store.EvidenceOwnedProcessAbsent)
	cancel()
	if err != nil {
		// A revision/reservation change means an explicit operation owns the
		// transition. Other storage failures remain visible on restart rather
		// than letting this observer overwrite newer state.
		return
	}

	manager.mu.Lock()
	if manager.controls[bindingID] == control {
		delete(manager.controls, bindingID)
	}
	manager.mu.Unlock()
	_ = control.lifecycle.Close()
	_ = control.cleanup()
}
