package manager

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func (manager *NativeManager) retainControl(bindingID string, control *managedControl) {
	// A normal acquire already persisted its authoritative idle/working state.
	// Recovery marks the durable turn state unknown first; only that path needs
	// the bounded thread/history rebuild before it may publish idle.
	ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
	if binding, err := manager.store.Get(ctx, bindingID); err == nil && binding.TurnState == "unknown" {
		control.mu.Lock()
		control.activityRebuilt = false
		control.mu.Unlock()
	}
	cancel()
	manager.mu.Lock()
	manager.controls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeControllerExit(bindingID, control)
	if observer, ok := control.controller.(codexNotificationObserver); ok {
		control.mu.Lock()
		control.activityObserver = observer
		control.mu.Unlock()
		go manager.observeCodexExternalMutations(bindingID, control, observer)
	}
	manager.settleTurnLogAfterAcquire()
}

func (manager *NativeManager) observeCodexExternalMutations(bindingID string, control *managedControl, observer codexNotificationObserver) {
	// Register the cursor before the initial read. Any mutation racing that read
	// is then present in the non-destructive history and cannot be missed.
	cursor := observer.NotificationCursor()
	if !manager.reconcileCodexAuthoritativeRead(bindingID, control) {
		return
	}
	for {
		event, err := observer.WaitNotificationAfter(context.Background(), cursor)
		if err != nil {
			if !manager.codexControlRetained(bindingID, control) || channelClosed(control.controller.Done()) {
				return
			}
			if native, ok := codex.AsControllerError(err); ok && native.Kind == codex.ErrorTransport {
				// A terminal notification stream cannot be repaired by moving the
				// cursor. Persist unknown once and leave process/controller cleanup
				// to the existing Done monitor or an explicit manager shutdown.
				_ = manager.reconcileCodexUnknown(bindingID, control)
				return
			}
			// A history gap or malformed observer state invalidates the cached
			// axes first. A fresh exact read is the structured reconciliation
			// boundary; it may make them known again without native mutation.
			if !manager.reconcileCodexUnknown(bindingID, control) {
				return
			}
			control.mu.Lock()
			control.activityRebuilt = false
			control.openTurnID = ""
			control.mu.Unlock()
			cursor = observer.NotificationCursor()
			if !manager.reconcileCodexAuthoritativeRead(bindingID, control) {
				return
			}
			continue
		}
		cursor = event.Sequence
		if !codexDriftNotification(event.Method) {
			continue
		}
		var params struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(event.Params, &params) != nil || !codex.ValidThreadID(params.ThreadID) {
			if event.Method == "turn/started" || event.Method == "turn/completed" {
				continue
			}
			if !manager.reconcileCodexUnknown(bindingID, control) {
				return
			}
			control.mu.Lock()
			control.activityRebuilt = false
			control.openTurnID = ""
			control.activityEpoch++
			control.mu.Unlock()
			if !manager.reconcileCodexAuthoritativeRead(bindingID, control) {
				return
			}
			continue
		}
		if params.ThreadID != control.threadID {
			continue
		}
		switch event.Method {
		case "turn/started":
			var detail struct {
				ThreadID string `json:"threadId"`
				Turn     struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"turn"`
			}
			if json.Unmarshal(event.Params, &detail) != nil || detail.Turn.ID == "" || detail.Turn.Status != "inProgress" {
				continue
			}
			control.mu.Lock()
			conflict := control.openTurnID != "" && control.openTurnID != detail.Turn.ID
			if conflict {
				control.openTurnID = ""
				control.activityRebuilt = false
			} else {
				control.openTurnID = detail.Turn.ID
				control.activityRebuilt = true
			}
			control.activityEpoch++
			control.mu.Unlock()
			if conflict && !manager.reconcileCodexUnknown(bindingID, control) {
				return
			}
		case "turn/completed":
			var detail struct {
				ThreadID string `json:"threadId"`
				Turn     struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"turn"`
			}
			if json.Unmarshal(event.Params, &detail) != nil || detail.Turn.ID == "" || !(codex.Turn{Status: detail.Turn.Status}).Terminal() {
				continue
			}
			control.mu.Lock()
			if control.openTurnID == detail.Turn.ID {
				control.openTurnID = ""
				control.activityEpoch++
			}
			control.mu.Unlock()
		}
		if !manager.reconcileCodexAuthoritativeRead(bindingID, control) {
			return
		}
	}
}

func codexDriftNotification(method string) bool {
	switch method {
	case "thread/settings/updated", "thread/status/changed", "turn/started", "turn/completed":
		return true
	default:
		return false
	}
}

func (manager *NativeManager) reconcileCodexAuthoritativeRead(bindingID string, control *managedControl) bool {
	for {
		revision, retained, pauseAbsent := manager.codexObservationRevision(bindingID, control)
		if !retained {
			if pauseAbsent && manager.waitCodexPauseControlRestore(bindingID, control) {
				continue
			}
			return false
		}
		control.mu.Lock()
		rebuilding, activityEpoch := !control.activityRebuilt, control.activityEpoch
		observer := control.activityObserver
		cursor := uint64(0)
		if observer != nil {
			cursor = observer.NotificationCursor()
		}
		control.mu.Unlock()
		readCtx, cancelRead := context.WithTimeout(context.Background(), releaseStepTimeout)
		thread, readErr := control.controller.Read(readCtx, control.threadID, rebuilding)
		threadReadable := readErr == nil && thread.ID == control.threadID && thread.CWD == control.workspace
		var threadOpenTurn, historyOpenTurn string
		historyReadable, historyCompleted := false, false
		if threadReadable && rebuilding {
			for _, turn := range thread.Turns {
				if turn.Status == "inProgress" {
					threadOpenTurn = turn.ID
					break
				}
			}
		}
		if rebuilding {
			if source, ok := control.controller.(interface {
				ListTurns(context.Context, string, string, int, string) (codex.TurnPage, error)
			}); ok {
				page, historyErr := source.ListTurns(readCtx, control.threadID, "", 1, codex.ItemsSummary)
				if historyErr == nil {
					historyReadable = true
					if len(page.Turns) == 0 {
						historyCompleted = true
					} else if page.Turns[0].Status == "inProgress" {
						historyOpenTurn = page.Turns[0].ID
					} else {
						historyCompleted = page.Turns[0].Status == "completed" || page.Turns[0].Status == "failed" || page.Turns[0].Status == "interrupted"
					}
				}
			}
		}
		cancelRead()
		turnState := "unknown"
		var effective *store.Settings
		control.mu.Lock()
		if control.activityEpoch != activityEpoch || (observer != nil && observer.NotificationCursor() != cursor) {
			control.mu.Unlock()
			return true
		}
		if !control.activityRebuilt {
			switch {
			case threadOpenTurn != "" && historyOpenTurn != "" && threadOpenTurn != historyOpenTurn:
				// Conflicting exact evidence proves neither single active turn.
			case threadOpenTurn != "":
				control.openTurnID, control.activityRebuilt = threadOpenTurn, true
			case historyOpenTurn != "":
				control.openTurnID, control.activityRebuilt = historyOpenTurn, true
			case threadReadable && historyReadable && historyCompleted:
				control.openTurnID, control.activityRebuilt = "", true
			}
		}
		openTurn, rebuilt := control.openTurnID != "", control.activityRebuilt
		control.mu.Unlock()
		if threadReadable {
			switch thread.Status.Type {
			case "idle":
				turnState = "idle"
			case "active":
				turnState = "working"
			}
			if openTurn {
				turnState = "working"
			} else if rebuilding && !rebuilt {
				turnState = "unknown"
			}
		}
		if openTurn {
			turnState = "working"
		}
		if turnState != "unknown" {
			if threadReadable {
				now := time.Now().UTC().Format(time.RFC3339Nano)
				sandbox, account := control.sandbox, control.accountContext
				effective = &store.Settings{Model: stringCopy(thread.Model), ReasoningEffort: stringCopy(thread.ReasoningEffort), Sandbox: textPointer(sandbox), AccountContext: textPointer(account), ObservedAt: &now}
			} else if binding, getErr := manager.store.Get(context.Background(), bindingID); getErr == nil && binding.EffectiveSettings.ObservedAt != nil {
				cached := binding.EffectiveSettings
				now := time.Now().UTC().Format(time.RFC3339Nano)
				cached.ObservedAt = &now
				effective = &cached
			} else {
				turnState = "unknown"
			}
		}
		result := manager.persistCodexObservation(bindingID, control, revision, turnState, effective)
		if result != observationRetryRead {
			return result == observationStored
		}
	}
}

func (manager *NativeManager) reconcileCodexUnknown(bindingID string, control *managedControl) bool {
	for {
		revision, retained, pauseAbsent := manager.codexObservationRevision(bindingID, control)
		if !retained {
			if pauseAbsent && manager.waitCodexPauseControlRestore(bindingID, control) {
				continue
			}
			return false
		}
		result := manager.persistCodexObservation(bindingID, control, revision, "unknown", nil)
		if result != observationRetryRead {
			return result == observationStored
		}
	}
}

type observationResult uint8

const (
	observationStopped observationResult = iota
	observationStored
	observationRetryRead
)

func (manager *NativeManager) codexObservationRevision(bindingID string, control *managedControl) (int64, bool, bool) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	current := manager.controls[bindingID]
	done := channelClosed(control.controller.Done())
	if current != control || done {
		return 0, false, current == nil && manager.pauseDrained[bindingID] && !done
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
	defer cancel()
	binding, err := manager.store.Get(ctx, bindingID)
	if err != nil {
		return 0, false, false
	}
	return binding.Revision, true, false
}

func (manager *NativeManager) persistCodexObservation(bindingID string, control *managedControl, revision int64, turnState string, effective *store.Settings) observationResult {
	// Pointer identity is the process-local generation fence. Keep it locked
	// across the durable CAS so control removal cannot linearize between the
	// final retained check and the observation write.
	manager.mu.Lock()
	current := manager.controls[bindingID]
	done := channelClosed(control.controller.Done())
	if current != control || done {
		pauseAbsent := current == nil && manager.pauseDrained[bindingID] && !done
		manager.mu.Unlock()
		if pauseAbsent && manager.waitCodexPauseControlRestore(bindingID, control) {
			return observationRetryRead
		}
		return observationStopped
	}
	ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
	_, err := manager.store.ReconcileLiveObservation(ctx, bindingID, revision, turnState, effective)
	cancel()
	manager.mu.Unlock()
	if err == nil {
		return observationStored
	}
	// Revision and reservation conflicts mean the observation was not stored.
	// Keep the retained generation alive and repeat the complete native read
	// against the binding's new revision.
	if errors.Is(err, store.ErrRevision) || errors.Is(err, store.ErrReserved) {
		if manager.waitCodexObservationRetry(bindingID, control) {
			return observationRetryRead
		}
	}
	return observationStopped
}

// Pause removes a control before closing it so the exit monitor cannot
// mistake an intentional shutdown for a crash. If that close fails, the same
// pointer is restored. An observer that sees this exact temporary absence
// waits only for the bounded close step and then performs a fresh revision
// capture and native read; evidence read before removal is never persisted.
func (manager *NativeManager) waitCodexPauseControlRestore(bindingID string, control *managedControl) bool {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(releaseStepTimeout)
	defer timer.Stop()
	for {
		manager.mu.Lock()
		current := manager.controls[bindingID]
		drained := manager.pauseDrained[bindingID]
		done := channelClosed(control.controller.Done())
		manager.mu.Unlock()
		switch {
		case current == control && !done:
			return true
		case current != nil, !drained, done:
			return false
		}
		select {
		case <-control.controller.Done():
			return false
		case <-ticker.C:
		case <-timer.C:
			return false
		}
	}
}

func (manager *NativeManager) codexControlRetained(bindingID string, control *managedControl) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.controls[bindingID] == control
}

func (manager *NativeManager) waitCodexObservationRetry(bindingID string, control *managedControl) bool {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-control.controller.Done():
		return false
	case <-timer.C:
		manager.mu.Lock()
		current := manager.controls[bindingID]
		drained := manager.pauseDrained[bindingID]
		done := channelClosed(control.controller.Done())
		manager.mu.Unlock()
		if current == control && !done {
			return true
		}
		return current == nil && drained && !done && manager.waitCodexPauseControlRestore(bindingID, control)
	}
}

func channelClosed(channel <-chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

func (manager *NativeManager) observeControllerExit(bindingID string, control *managedControl) {
	<-control.controller.Done()
	closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseStepTimeout)
	errClose := manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if errClose != nil {
		return
	}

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
		if err == nil && (binding.PauseState == "fencing" || binding.PauseState == "pausing" || binding.PauseState == "error") {
			// Pause owns retryable connector cleanup. Do not discard its exact
			// handle or infer a completed task merely because native Done fired.
			cancel()
			manager.mu.Unlock()
			return
		}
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
	_ = control.plane.Close()
}

func (manager *NativeManager) retainClaudeControl(bindingID string, control *managedClaudeControl) {
	manager.mu.Lock()
	manager.claudeControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeClaudeControllerExit(bindingID, control)
}

// claudeExitProofAttempts and claudeExitProofInterval bound how long the exit observer waits for the owned process group to
// be proved gone. The proof can fail only because a group member (such as the connector child) is still dying when the
// leader is reaped; giving up on the first miss left the binding "ready" for good (AT-150 T-2). A group member that
// really survives still ends in the old outcome after these attempts: recovery stays blocked.
var (
	claudeExitProofAttempts = 20
	claudeExitProofInterval = 250 * time.Millisecond
)

// confirmClaudeExit closes the exited controller and proves its native process gone, retrying a transient miss.
func (manager *NativeManager) confirmClaudeExit(bindingID string, control *managedClaudeControl) error {
	return manager.confirmNativeExit(func() bool {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		return manager.claudeControls[bindingID] == control
	}, control.controller, control.owner, control.exit)
}

func (manager *NativeManager) confirmNativeExit(stillCurrent func() bool, controller nativeControllerLifecycle, owner *store.ControlRelease, proof *nativeExitProof) error {
	var err error
	for attempt := 0; attempt < claudeExitProofAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(claudeExitProofInterval)
			if !stillCurrent() {
				return err
			}
		}
		closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseStepTimeout)
		err = manager.closeCapturedNative(closeCtx, controller, owner, proof)
		cancelClose()
		if err == nil {
			return nil
		}
	}
	return err
}

func (manager *NativeManager) observeClaudeControllerExit(bindingID string, control *managedClaudeControl) {
	<-control.controller.Done()
	if manager.confirmClaudeExit(bindingID, control) != nil {
		return
	}

	for {
		manager.mu.Lock()
		if manager.claudeControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && (binding.PauseState == "fencing" || binding.PauseState == "pausing" || binding.PauseState == "error") {
			cancel()
			manager.mu.Unlock()
			return
		}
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
	case <-control.controller.Faulted():
	case <-control.controller.Done():
	case <-control.bridge.Done():
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseStepTimeout)
	errClose := manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if errClose != nil {
		manager.recordACPControlCleanupFailure(bindingID, control.owner, errClose, func() bool {
			return manager.copilotControls[bindingID] == control
		})
		return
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
}

func (manager *NativeManager) retainCursorControl(bindingID string, control *managedCursorControl) {
	manager.mu.Lock()
	manager.cursorControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeCursorControlExit(bindingID, control)
}

func (manager *NativeManager) observeCursorControlExit(bindingID string, control *managedCursorControl) {
	select {
	case <-control.controller.Faulted():
	case <-control.controller.Done():
	case <-control.bridge.Done():
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseStepTimeout)
	errClose := manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if errClose != nil {
		manager.recordACPControlCleanupFailure(bindingID, control.owner, errClose, func() bool {
			return manager.cursorControls[bindingID] == control
		})
		return
	}

	for {
		manager.mu.Lock()
		if manager.cursorControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && binding.ControllerState == "none" && binding.ActiveCommandID == "" {
			delete(manager.cursorControls, bindingID)
			cancel()
			manager.mu.Unlock()
			manager.cleanupCursorControl(control)
			return
		}
		if err == nil {
			_, err = manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, binding.Revision, store.EvidenceOwnedProcessAbsent)
		}
		cancel()
		if err == nil {
			delete(manager.cursorControls, bindingID)
			manager.mu.Unlock()
			manager.cleanupCursorControl(control)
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

func (manager *NativeManager) cleanupCursorControl(control *managedCursorControl) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseStepTimeout)
	defer cancel()
	_ = control.bridge.Close(ctx)
}

func (manager *NativeManager) retainCandidateACPControl(bindingID string, control *managedCandidateACPControl) {
	manager.mu.Lock()
	manager.candidateControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeCandidateACPControlExit(bindingID, control)
}

func (manager *NativeManager) observeCandidateACPControlExit(bindingID string, control *managedCandidateACPControl) {
	select {
	case <-control.controller.Faulted():
	case <-control.controller.Done():
	case <-control.bridge.Done():
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseStepTimeout)
	errClose := manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if errClose != nil {
		manager.recordACPControlCleanupFailure(bindingID, control.owner, errClose, func() bool {
			return manager.candidateControls[bindingID] == control
		})
		return
	}

	for {
		manager.mu.Lock()
		if manager.candidateControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && binding.ControllerState == "none" && binding.ActiveCommandID == "" {
			delete(manager.candidateControls, bindingID)
			cancel()
			manager.mu.Unlock()
			manager.cleanupCandidateACPControl(control)
			return
		}
		if err == nil {
			_, err = manager.store.ReconcileUnexpectedControllerExit(ctx, bindingID, binding.Revision, store.EvidenceOwnedProcessAbsent)
		}
		cancel()
		if err == nil {
			delete(manager.candidateControls, bindingID)
			manager.mu.Unlock()
			manager.cleanupCandidateACPControl(control)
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

func (manager *NativeManager) cleanupCandidateACPControl(control *managedCandidateACPControl) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseStepTimeout)
	defer cancel()
	_ = control.bridge.Close(ctx)
}

func (manager *NativeManager) retainOpenCodeControl(bindingID string, control *managedOpenCodeControl) {
	manager.mu.Lock()
	manager.openCodeControls[bindingID] = control
	manager.mu.Unlock()
	go manager.observeOpenCodeControlExit(bindingID, control)
	manager.watchOpenCodeTurns(bindingID, control.controller)
	manager.settleTurnLogAfterAcquire()
}

func (manager *NativeManager) observeOpenCodeControlExit(bindingID string, control *managedOpenCodeControl) {
	<-control.controller.Done()
	closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseStepTimeout)
	errClose := manager.closeCapturedNative(closeCtx, control.controller, control.owner, control.exit)
	cancelClose()
	if errClose != nil {
		return
	}

	for {
		manager.mu.Lock()
		if manager.openCodeControls[bindingID] != control {
			manager.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), persistenceTimeout)
		binding, err := manager.store.Get(ctx, bindingID)
		if err == nil && (binding.PauseState == "fencing" || binding.PauseState == "pausing" || binding.PauseState == "error") {
			// Pause owns retryable managed-delivery cleanup. Retain this exact
			// generation so cleanupExitedPauseControl can clear its drain marker;
			// otherwise a replacement controller could inherit the stale marker.
			cancel()
			manager.mu.Unlock()
			return
		}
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
