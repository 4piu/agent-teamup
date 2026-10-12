package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// P3b B5: the reconciler observes uncertain ordinary operations through
// exact native reads, never by running them again, and sends every durable
// report tuple until the core acknowledges it. Observations and reports
// have independent persisted schedules.

// ReportSender is the core's command report surface.
type ReportSender interface {
	ReportResult(context.Context, string, teamup.Report) (string, error)
}

// SetReportSender lets the reconciler retry report tuples.
func (manager *NativeManager) SetReportSender(sender ReportSender) { manager.reportSender = sender }

// CodexInspection is a separately launched, read-only Codex connection.
type CodexInspection interface {
	catalogProbeLifecycle
	Preflight(context.Context, codex.PreflightOptions) (codex.PreflightObservation, error)
	Read(context.Context, string, bool) (codex.Thread, error)
}

// codexInspectionLauncher is optional on a Codex runtime; without it a
// record whose binding has no live controller stays pending.
type codexInspectionLauncher interface {
	LaunchInspection(context.Context, config.Profile, string) (CodexInspection, error)
}

const (
	holdPrefixInspection = "ins:"
	reconcileBatch       = 100
)

func inspectionHoldID(attemptID string) string { return holdPrefixInspection + attemptID }

// reconcileSignal wakes the reconciler when a terminal may have written new
// work; it is created once and shared.
type reconcileSignal struct {
	once sync.Once
	wake chan struct{}
}

func (signal *reconcileSignal) channel() chan struct{} {
	signal.once.Do(func() { signal.wake = make(chan struct{}, 1) })
	return signal.wake
}

func (manager *NativeManager) wakeReconciler() {
	select {
	case manager.reconcileSignal.channel() <- struct{}{}:
	default:
	}
}

// backoffDelay is the delay before attempt n+1 after n failed attempts:
// initial doubled n times, saturating at maximum without overflow.
func backoffDelay(attempts int, initial, maximum time.Duration) time.Duration {
	delay := initial
	for i := 0; i < attempts && delay < maximum; i++ {
		if delay > maximum/2 {
			return maximum
		}
		delay *= 2
	}
	if delay > maximum {
		return maximum
	}
	return delay
}

// RunReconciler runs the reconciler until ctx ends. It wakes at the earliest
// due observation or report, or when a terminal signals new work; it adds
// no fixed scan interval.
func (manager *NativeManager) RunReconciler(ctx context.Context) {
	manager.store.SetWorkNotifier(manager.wakeReconciler)
	defer manager.store.SetWorkNotifier(nil)
	manager.settleInterruptedInspections(ctx)
	for {
		manager.ReconcilePass(ctx)
		var timer <-chan time.Time
		if next, err := manager.store.NextDue(ctx); err != nil {
			initial, _, _ := manager.config.ReconciliationBackoff()
			timer = time.After(initial)
		} else if !next.IsZero() {
			timer = time.After(time.Until(next))
		}
		select {
		case <-ctx.Done():
			return
		case <-manager.reconcileSignal.channel():
		case <-timer:
		}
	}
}

// ReconcilePass sends due reports and runs due observations once.
func (manager *NativeManager) ReconcilePass(ctx context.Context) {
	initial, maximum, err := manager.config.ReconciliationBackoff()
	if err != nil {
		initial, maximum = config.DefaultReconciliationInitialBackoff, config.DefaultReconciliationMaxBackoff
	}
	now := time.Now()
	if manager.reportSender != nil {
		reports, err := manager.store.DueReports(ctx, now, reconcileBatch)
		if err == nil {
			for _, report := range reports {
				manager.sendReport(ctx, report, initial, maximum)
			}
		}
	}
	// Inspection cleanup has its own durable schedule.
	if due, err := manager.store.DueInspections(ctx, now, reconcileBatch); err == nil {
		for _, attempt := range due {
			manager.retryInspection(ctx, attempt)
		}
	}
	due, err := manager.store.DueReconciliations(ctx, now, reconcileBatch)
	if err != nil {
		return
	}
	for _, record := range due {
		if ctx.Err() != nil {
			return
		}
		manager.reconcileOne(ctx, record, initial, maximum)
	}
}

// commandInspector reads the core's current command state.
type commandInspector interface {
	InspectCommand(context.Context, string) (teamup.Command, error)
}

// reservationMaySend applies the pre-journal rule: an uncertain launch
// outcome never refines a command the core has already finished; it is
// sent only while the core still holds the command dispatched or
// uncertain. The core's state is never taken as this tuple's receipt.
func (manager *NativeManager) reservationMaySend(ctx context.Context, tuple store.OperationReport) (bool, error) {
	if tuple.Kind != "ordinary" || tuple.Body.Terminal != "outcome_unknown" {
		return true, nil
	}
	pending, err := manager.store.ReservationReportPending(ctx, tuple.CommandID)
	if err != nil || !pending {
		return err == nil, err
	}
	inspector, ok := manager.reportSender.(commandInspector)
	if !ok {
		return false, errors.New("pre-journal uncertainty requires exact command observation")
	}
	current, err := inspector.InspectCommand(ctx, tuple.CommandID)
	if err != nil {
		return false, err
	}
	if current.ID != tuple.CommandID {
		return false, errors.New("pre-journal report observed a different command")
	}
	return current.State == "dispatched" || current.State == "outcome_unknown", nil
}

func (manager *NativeManager) sendReport(ctx context.Context, tuple store.OperationReport, initial, maximum time.Duration) {
	if send, err := manager.reservationMaySend(ctx, tuple); err != nil || !send {
		// Kept pending and visible; a finished core command is never refined.
		_ = manager.store.DeferReport(ctx, tuple.Key, time.Now().Add(backoffDelay(tuple.Attempts, initial, maximum)))
		return
	}
	wire := teamup.Report{Key: tuple.Key, Kind: tuple.Kind, Outcome: tuple.Body.Terminal, Code: tuple.Body.Code,
		Summary: tuple.Body.Summary, Evidence: tuple.Body.Evidence}
	if tuple.Body.Result != nil {
		wire.Result = tuple.Body.Result
	}
	if tuple.EffectEpoch > 0 {
		wire.EffectAuthority = &teamup.EffectAuthority{CommandID: tuple.CommandID, Epoch: tuple.EffectEpoch}
	}
	application, err := manager.reportSender.ReportResult(ctx, tuple.CommandID, wire)
	if err == nil {
		_ = manager.store.AcknowledgeReport(ctx, tuple.Key, application)
		return
	}
	_ = manager.store.DeferReport(ctx, tuple.Key, time.Now().Add(backoffDelay(tuple.Attempts, initial, maximum)))
}

// observation is one read's conclusion: a final classification, or a reason
// to look again later.
type observation struct {
	classification string
	evidence       any
	report         *store.ReportBody
	retryReason    string
}

func (manager *NativeManager) reconcileOne(ctx context.Context, record store.Reconciliation, initial, maximum time.Duration) {
	result, err := manager.observe(ctx, record)
	if err != nil {
		result = observation{retryReason: err.Error()}
	}
	if result.classification == "" {
		var evidence json.RawMessage
		if result.evidence != nil {
			evidence, _ = json.Marshal(result.evidence)
		}
		_ = manager.store.DeferReconciliation(ctx, record.CommandID, result.retryReason, evidence,
			time.Now().Add(backoffDelay(record.Attempts, initial, maximum)))
		return
	}
	evidence, err := json.Marshal(result.evidence)
	if err != nil {
		return
	}
	// A cutoff committed while the read was in flight keeps the observation
	// as late evidence; the store decides that atomically.
	if err := manager.store.ApplyReconciliation(ctx, record.CommandID, result.classification, evidence, result.report); err == nil && result.report != nil {
		manager.wakeReconciler()
	}
}

// observe dispatches by the record's captured route and operation. Every
// observer only reads; none submits a native effect.
func (manager *NativeManager) observe(ctx context.Context, record store.Reconciliation) (observation, error) {
	target := record.Target
	switch {
	case target.AdapterID == config.CodexAdapterID && (target.Operation == "worker.spawn" || target.Operation == "worker.enroll"):
		return manager.observeCodex(ctx, record, true, observeCodexOnboarding)
	case target.AdapterID == config.CodexAdapterID && target.Operation == "worker.configure":
		return manager.observeCodex(ctx, record, false, observeCodexSettings)
	case target.AdapterID == config.CodexAdapterID && target.Operation == "controller.stop-task":
		return manager.observeCodex(ctx, record, true, observeCodexStopTask)
	case target.AdapterID == config.OpenCodeAdapterID && target.Operation == "worker.configure":
		return manager.observeOpenCodeSettings(ctx, record)
	}
	return observation{}, errors.New(store.ReasonObservationUnsupported)
}

// observeCodex reads the exact captured thread through the binding's live
// controller when it runs the same captured profile, otherwise through a
// recorded inspection launch, and hands the thread to the observer.
func (manager *NativeManager) observeCodex(ctx context.Context, record store.Reconciliation, turns bool,
	conclude func(store.Reconciliation, codex.Thread) (observation, error)) (observation, error) {
	target := record.Target
	if live := manager.liveCodexReader(ctx, target); live != nil {
		readCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
		thread, err := live.Read(readCtx, target.NativeLocator, turns)
		cancel()
		if err != nil {
			return observation{}, fmt.Errorf("%s: %v", "native_observation_unavailable", err)
		}
		return conclude(record, thread)
	}
	var result observation
	err := manager.withCodexInspection(ctx, record, func(inspection CodexInspection) error {
		readCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
		thread, err := inspection.Read(readCtx, target.NativeLocator, turns)
		cancel()
		if err != nil {
			return fmt.Errorf("%s: %v", "native_observation_unavailable", err)
		}
		result, err = conclude(record, thread)
		return err
	})
	return result, err
}

// liveCodexReader returns the binding's live controller only when the
// binding still runs the exact captured profile snapshot and locator.
func (manager *NativeManager) liveCodexReader(ctx context.Context, target store.ReconciliationTarget) CodexController {
	binding, err := manager.store.Get(ctx, target.BindingID)
	if err != nil || binding.NativeLocator != target.NativeLocator || !jsonEquivalentBytes(binding.ProfileSnapshot, target.ProfileSnapshot) ||
		binding.ControllerState != "ready" || target.NativeStore == "" || manager.codexNativeStore() != target.NativeStore {
		// The live controller runs in the runtime's current store; it is
		// borrowed only when that is exactly the captured one.
		return nil
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if control := manager.controls[target.BindingID]; control != nil {
		return control.controller
	}
	return nil
}

func jsonEquivalentBytes(a, b json.RawMessage) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	encodedLeft, _ := json.Marshal(left)
	encodedRight, _ := json.Marshal(right)
	return string(encodedLeft) == string(encodedRight)
}

// withCodexInspection runs one recorded inspection: the attempt row first
// (refused for a cut-off command or a removing binding), then its own hold
// through normal admission, then a durable "launch possible" mark, and
// only then the launch against the captured store. The process is captured
// before any read and stopped through the cleanup coordinator.
func (manager *NativeManager) withCodexInspection(ctx context.Context, record store.Reconciliation, read func(CodexInspection) error) error {
	launcher, ok := manager.runtime.(codexInspectionLauncher)
	if !ok || manager.runtime == nil {
		return errors.New("native_observation_unavailable: no Codex inspection launcher")
	}
	snapshot, err := decodeSnapshot(record.Target.ProfileSnapshot)
	if err != nil {
		return fmt.Errorf("native_observation_unavailable: the captured profile cannot be decoded: %v", err)
	}
	if snapshot.NativeStore == "" {
		return errors.New("native_store_scope_unknown: the binding recorded no native store")
	}
	attempt, err := manager.store.BeginInspection(ctx, record.CommandID, record.Target)
	if err != nil {
		return fmt.Errorf("native_observation_unavailable: the inspection was not admitted: %v", err)
	}
	closeNeverLaunched := func() {
		persistCtx, cancel := persistenceContext(context.Background())
		_ = manager.store.CloseInspection(persistCtx, attempt.ID, "closed")
		cancel()
	}
	if err := manager.openHold(ctx, inspectionHoldID(attempt.ID)); err != nil {
		// Admission refused: nothing launches, and the attempt closes as
		// never launched.
		closeNeverLaunched()
		return fmt.Errorf("native_observation_unavailable: %v", err)
	}
	defer manager.sweepQuietly()
	if cut, err := manager.store.InspectionCut(ctx, attempt.ID); err != nil || cut {
		closeNeverLaunched()
		return errors.New("native_observation_unavailable: a cleanup control captured the inspection before launch")
	}
	profile := snapshot.Profile
	profile.Workspace = manager.config.Workspace
	profile.Model, profile.ReasoningEffort = "", ""
	if profile, err = manager.runtime.Prepare(profile); err != nil {
		closeNeverLaunched()
		return fmt.Errorf("native_observation_unavailable: %v", err)
	}
	if err := manager.store.MarkInspectionLaunching(ctx, attempt.ID); err != nil {
		closeNeverLaunched()
		return fmt.Errorf("native_observation_unavailable: %v", err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	inspection, launchErr := launcher.LaunchInspection(launchCtx, profile, snapshot.NativeStore)
	cancelLaunch()
	if inspection == nil {
		if identity, ok := nativeprocess.FailedLaunchIdentity(launchErr); ok {
			manager.finishInspection(ctx, attempt.ID, &identity, nil)
		} else if nativeprocess.NeverStarted(launchErr) {
			closeNeverLaunched()
		} else {
			manager.keepInspectionUnresolved(attempt.ID)
		}
		return fmt.Errorf("native_observation_unavailable: %v", launchErr)
	}
	closer := func() {
		closeCtx, cancel := boundedContext(context.Background(), releaseStepTimeout)
		_ = inspection.Close(closeCtx)
		cancel()
	}
	identity, captureErr := manager.processObserver.Capture(inspection.ProcessID())
	if captureErr == nil {
		encoded, _ := json.Marshal(identity)
		captureErr = manager.store.MarkInspectionLaunched(ctx, attempt.ID, encoded)
		// Even when the identity could not be persisted, the in-memory one
		// still serves its exact cleanup below.
		defer manager.finishInspection(ctx, attempt.ID, &identity, closer)
	} else {
		// Without an identity the process can be neither proved stopped nor
		// fenced, and its Close (which may signal) cannot run under an exact
		// stop reservation: it is not called. The attempt stays unresolved,
		// holding its hold.
		defer manager.keepInspectionUnresolved(attempt.ID)
	}
	if launchErr != nil || captureErr != nil {
		return fmt.Errorf("native_observation_unavailable: %v", errors.Join(launchErr, captureErr))
	}
	preflightCtx, cancelPreflight := boundedContext(ctx, controllerStartupTimeout)
	_, err = inspection.Preflight(preflightCtx, preflightOptions(profile))
	cancelPreflight()
	if err != nil {
		return fmt.Errorf("native_observation_unavailable: %v", err)
	}
	return read(inspection)
}

func decodeSnapshot(raw json.RawMessage) (profileSnapshot, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.CodexAdapterID {
		return profileSnapshot{}, errors.New("invalid stored profile snapshot")
	}
	return snapshot, nil
}

// keepInspectionUnresolved keeps an inspection unresolved, with its hold,
// and schedules its next cleanup attempt by its own backoff.
func (manager *NativeManager) keepInspectionUnresolved(attemptID string) {
	persistCtx, cancel := persistenceContext(context.Background())
	defer cancel()
	initial, maximum, err := manager.config.ReconciliationBackoff()
	if err != nil {
		initial, maximum = config.DefaultReconciliationInitialBackoff, config.DefaultReconciliationMaxBackoff
	}
	attempts := 0
	if record, found, err := manager.store.Inspection(persistCtx, attemptID); err == nil && found {
		attempts = record.Attempts
	}
	_ = manager.store.DeferInspection(persistCtx, attemptID, time.Now().Add(backoffDelay(attempts, initial, maximum)))
}

// finishInspection hands an inspection's exact process to the cleanup
// coordinator: a fenced process resource, linked to any open obligation
// that captured the inspection, or a late creator when all of those are
// final. The stop takes the shared effect reservation, so it never races
// another obligation's stop; closer (the inspection's own shutdown, which
// may signal) runs only under that reservation. Only a proved stop closes
// the attempt and releases its hold; otherwise it stays unresolved and is
// retried.
func (manager *NativeManager) finishInspection(ctx context.Context, attemptID string, identity *nativeprocess.Identity, closer func()) {
	if identity == nil {
		manager.keepInspectionUnresolved(attemptID)
		return
	}
	persistCtx, cancel := persistenceContext(context.Background())
	defer cancel()
	key, err := processResourceKey(*identity)
	if err != nil {
		manager.keepInspectionUnresolved(attemptID)
		return
	}
	// The identity is associated with the attempt before anything relies on
	// a deferred retry.
	if err := manager.store.AttachInspectionProcess(persistCtx, attemptID, json.RawMessage(key)); err != nil {
		manager.keepInspectionUnresolved(attemptID)
		return
	}
	resourceID, late, err := manager.store.RegisterInspectionProcess(persistCtx, attemptID, key, json.RawMessage(key))
	if err != nil {
		manager.keepInspectionUnresolved(attemptID)
		return
	}
	if late {
		err = manager.stopLateResource(persistCtx, store.LateResource{ResourceID: resourceID, Kind: store.ResourceProcess, Identity: key, Action: store.ActionStop}, closer)
	} else {
		err = manager.stopProcessResourceWith(persistCtx, resourceID, *identity, closer)
	}
	if err != nil {
		manager.keepInspectionUnresolved(attemptID)
		return
	}
	if err := manager.store.CloseInspection(persistCtx, attemptID, "closed"); err != nil {
		return
	}
	if client := manager.holdClient(); client != nil {
		_, _ = client.ReleaseWorkHold(persistCtx, inspectionHoldID(attemptID))
	}
}

// settleInterruptedInspections handles attempts a previous run left open:
// one never marked as possibly launched closes; one with a recorded
// process is stopped through the coordinator; one that may have launched
// without a recorded identity stays unresolved with its hold, since its
// absence cannot be proved.
func (manager *NativeManager) settleInterruptedInspections(ctx context.Context) {
	open, err := manager.store.OpenInspections(ctx)
	if err != nil {
		return
	}
	for _, attempt := range open {
		manager.retryInspection(ctx, attempt)
	}
}

func (manager *NativeManager) retryInspection(ctx context.Context, attempt store.InspectionRecord) {
	switch {
	case len(attempt.ProcessEvidence) != 0:
		var identity nativeprocess.Identity
		if json.Unmarshal(attempt.ProcessEvidence, &identity) != nil {
			return
		}
		manager.finishInspection(ctx, attempt.ID, &identity, nil)
	case !attempt.Launched && attempt.State == "attempted":
		persistCtx, cancel := persistenceContext(context.Background())
		defer cancel()
		if manager.store.CloseInspection(persistCtx, attempt.ID, "closed") == nil {
			if client := manager.holdClient(); client != nil {
				_, _ = client.ReleaseWorkHold(persistCtx, inspectionHoldID(attempt.ID))
			}
		}
	default:
		manager.keepInspectionUnresolved(attempt.ID)
	}
}

// observeCodexOnboarding proves a lost spawn or enroll only by the exact
// correlated onboarding turn, with the journal's own recorded member. A
// missing or running turn may still appear or finish, so it stays pending.
func observeCodexOnboarding(record store.Reconciliation, thread codex.Thread) (observation, error) {
	target := record.Target
	turn, found, err := codex.FindDurableUserItem(thread, target.CorrelationKey)
	if err != nil {
		return observation{}, fmt.Errorf("native_observation_unavailable: %v", err)
	}
	evidence := map[string]any{"source": "codex thread/read", "native_store": target.NativeStore, "thread_id": thread.ID, "correlation_key": target.CorrelationKey,
		"member_id": target.MemberID, "phase": target.Phase, "thread_status": thread.Status.Type, "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if !found {
		return observation{evidence: evidence, retryReason: "the correlated onboarding turn is not visible yet"}, nil
	}
	evidence["turn_id"], evidence["turn_status"] = turn.ID, turn.Status
	switch {
	case turn.Status == "completed" && thread.Status.Type == "idle":
		return observation{classification: store.ProvedSuccess, evidence: evidence,
			report: &store.ReportBody{Terminal: "succeeded", Result: provedCreationResult(target, thread)}}, nil
	case turn.Status == "failed" || turn.Status == "interrupted":
		// A failed contract, not an absent effect: the thread and any partial
		// work still exist.
		return observation{classification: store.ProvedFailure, evidence: evidence,
			report: &store.ReportBody{Terminal: "failed", Code: "onboarding_" + turn.Status,
				Summary: "the correlated onboarding turn " + turn.Status + "; the native thread and any partial work remain"}}, nil
	}
	return observation{evidence: evidence, retryReason: "the correlated onboarding turn is still " + turn.Status}, nil
}

// provedCreationResult is the proved spawn or enroll's success body, built
// only from the captured target and the observed thread.
func provedCreationResult(target store.ReconciliationTarget, thread codex.Thread) json.RawMessage {
	encoded, _ := json.Marshal(map[string]any{"binding_id": target.BindingID, "member_id": target.MemberID,
		"native_conversation_id": thread.ID, "adapter_id": target.AdapterID, "subject_namespace": target.SubjectNamespace})
	return encoded
}

// observeCodexSettings records the thread's current settings. Matching
// settings never prove the old configure caused them (G2), so the result
// is unresolved, whatever is read.
func observeCodexSettings(record store.Reconciliation, thread codex.Thread) (observation, error) {
	evidence := map[string]any{"source": "codex thread/read", "native_store": record.Target.NativeStore, "thread_id": thread.ID,
		"observed_model": thread.Model, "observed_reasoning_effort": thread.ReasoningEffort, "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if requested := record.Target.RequestedSettings; requested != nil {
		evidence["requested_model"], evidence["requested_reasoning_effort"] = requested.Model, requested.ReasoningEffort
	}
	return observation{classification: store.Unresolved, evidence: evidence}, nil
}

// observeCodexStopTask records the pinned target turn's observed state, not
// causation by the old interrupt.
func observeCodexStopTask(record store.Reconciliation, thread codex.Thread) (observation, error) {
	turnID := record.Target.CorrelationKey
	for _, turn := range thread.Turns {
		if turn.ID == turnID {
			return observation{classification: store.Unresolved, evidence: map[string]any{"source": "codex thread/read",
				"native_store": record.Target.NativeStore, "thread_id": thread.ID, "turn_id": turn.ID, "turn_status": turn.Status, "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}}, nil
		}
	}
	return observation{retryReason: "the pinned target turn is not visible"}, nil
}

// observeOpenCodeSettings reads the exact session through the binding's
// live OpenCode controller only: the captured endpoint must be the one in
// use. Without it the record stays pending.
func (manager *NativeManager) observeOpenCodeSettings(ctx context.Context, record store.Reconciliation) (observation, error) {
	target := record.Target
	binding, err := manager.store.Get(ctx, target.BindingID)
	if err != nil || binding.NativeLocator != target.NativeLocator || !jsonEquivalentBytes(binding.ProfileSnapshot, target.ProfileSnapshot) {
		return observation{}, errors.New("native_observation_unavailable: the captured OpenCode endpoint is not in use")
	}
	manager.mu.Lock()
	control := manager.openCodeControls[target.BindingID]
	manager.mu.Unlock()
	if control == nil || control.controller == nil {
		return observation{}, errors.New("native_observation_unavailable: no live OpenCode controller for the captured endpoint")
	}
	readCtx, cancel := boundedContext(ctx, configurationStepTimeout)
	session, err := control.controller.GetSession(readCtx, target.NativeLocator)
	cancel()
	if err != nil {
		return observation{}, fmt.Errorf("native_observation_unavailable: %v", err)
	}
	evidence := map[string]any{"source": "opencode session read", "session_id": session.ID, "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if session.Model != nil {
		evidence["observed_model"] = session.Model.ProviderID + "/" + session.Model.ID
	}
	if requested := target.RequestedSettings; requested != nil {
		evidence["requested_model"] = requested.Model
	}
	return observation{classification: store.Unresolved, evidence: evidence}, nil
}

// stopInspections stops the inspection processes an obligation captured,
// through the coordinator, and closes their attempts. An inspection still
// being admitted keeps the obligation pending until the reconciler closes it.
func (manager *NativeManager) stopInspections(ctx context.Context, control store.BindingControl, closed map[string]bool) error {
	links, err := manager.store.ObligationLinks(ctx, control.ControlID, control.Revision)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Kind != store.ResourceInspection || link.Disposition != "pending" {
			continue
		}
		attempt, found, err := manager.store.Inspection(ctx, link.Identity)
		if err != nil {
			return err
		}
		if !found || attempt.State == "closed" {
			continue
		}
		if len(attempt.ProcessEvidence) == 0 {
			return pending("an inspection launch is still being admitted")
		}
		var identity nativeprocess.Identity
		if err := json.Unmarshal(attempt.ProcessEvidence, &identity); err != nil {
			return err
		}
		if stopped, err := manager.linkAndStopProcess(ctx, control, identity, closed); err != nil {
			return err
		} else if stopped {
			if err := manager.store.CloseInspection(ctx, attempt.ID, "closed"); err != nil {
				return err
			}
		}
	}
	return nil
}
