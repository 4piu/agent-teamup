package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// P3b B4: a removal revision's archive or delete runs over a connection the
// revision itself owns, launched on the conversation's captured store after
// the worker's own processes are proved stopped. The effect is reserved and
// recorded before the call; after an unknown outcome only observation
// follows.

// ErrDispositionNotPerformed marks a definite no-effect of an archive or
// delete call: nothing changed natively.
var ErrDispositionNotPerformed = errors.New("the native disposition definitely did not happen")

// DispositionConnection is one cleanup-owned native connection.
type DispositionConnection interface {
	catalogProbeLifecycle
	// Effect archives or deletes the exact conversation. A definite
	// no-effect wraps ErrDispositionNotPerformed.
	Effect(ctx context.Context, action, locator string) error
	// Observe reports whether the action is proved on the exact
	// conversation of this connection's store, with bounded evidence.
	Observe(ctx context.Context, action, locator string) (bool, map[string]any, error)
}

// DispositionConnector launches a cleanup connection on an exact captured
// store; the runtime of each supported route implements it.
type DispositionConnector interface {
	ConnectDisposition(ctx context.Context, profile config.Profile, nativeStore, location string) (DispositionConnection, error)
}

func (manager *NativeManager) dispositionConnector(adapterID string) DispositionConnector {
	switch adapterID {
	case config.CodexAdapterID:
		if connector, ok := manager.runtime.(DispositionConnector); ok && manager.runtime != nil {
			return connector
		}
	case config.OpenCodeAdapterID:
		if connector, ok := manager.openCodeRuntime.(DispositionConnector); ok && manager.openCodeRuntime != nil {
			return connector
		}
	}
	return nil
}

// runDispositions advances every pending archive or delete link of a
// removal revision. It returns a pending reason while any is unproved.
func (manager *NativeManager) runDispositions(ctx context.Context, control store.BindingControl, binding store.Binding) error {
	links, err := manager.store.PendingDispositions(ctx, control.ControlID, control.Revision)
	if err != nil || len(links) == 0 {
		return err
	}
	// Creators whose own records ended are settled first: an archive or
	// delete waits for every worker prerequisite to be proved.
	if err := manager.store.SettleRecordedCreators(ctx, control.ControlID, control.Revision); err != nil {
		return err
	}
	initial, maximum, err := manager.config.ReconciliationBackoff()
	if err != nil {
		initial, maximum = config.DefaultReconciliationInitialBackoff, config.DefaultReconciliationMaxBackoff
	}
	for _, link := range links {
		attempts := link.Effects + link.Observations
		if attempts > 0 && time.Since(link.LastEnded) < backoffDelay(attempts-1, initial, maximum) {
			return pending("the conversation's " + link.Action + " is waiting for its next observation")
		}
		if err := manager.runDisposition(ctx, control, binding, link); err != nil {
			return err
		}
	}
	return nil
}

// runDisposition runs one link over a fresh cleanup connection: the
// recorded, held, marked and captured launch, the reserved effect (or only
// an observation when an earlier effect is in flight or uncertain), and the
// coordinated shutdown of the connection.
func (manager *NativeManager) runDisposition(ctx context.Context, control store.BindingControl, binding store.Binding, link store.DispositionLink) error {
	connector := manager.dispositionConnector(link.AdapterID)
	if connector == nil {
		return pending("no disposition connector for " + link.AdapterID)
	}
	var snapshot profileSnapshot
	if err := json.Unmarshal(binding.ProfileSnapshot, &snapshot); err != nil || snapshot.NativeStore != link.StoreScope {
		return pending("the binding's captured store does not match the conversation's")
	}
	attempt, err := manager.store.BeginCleanupConnection(ctx, control.ControlID, control.Revision, binding.ID)
	if errors.Is(err, store.ErrWorkerNotProvedStopped) {
		return pending("the old worker is not proved stopped, so the conversation's " + link.Action + " waits; an operator may close this item")
	}
	if err != nil {
		return err
	}
	closeNeverLaunched := func() {
		persistCtx, cancel := persistenceContext(context.Background())
		_ = manager.store.CloseInspection(persistCtx, attempt.ID, "closed")
		cancel()
	}
	if err := manager.openHold(ctx, inspectionHoldID(attempt.ID)); err != nil {
		closeNeverLaunched()
		return pending("the cleanup connection was not admitted: " + err.Error())
	}
	defer manager.sweepQuietly()
	profile := snapshot.Profile
	profile.Workspace = snapshot.NativeLocation
	if profile.Workspace == "" {
		profile.Workspace = manager.config.Workspace
	}
	if err := manager.store.MarkInspectionLaunching(ctx, attempt.ID); err != nil {
		closeNeverLaunched()
		return err
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	connection, launchErr := connector.ConnectDisposition(launchCtx, profile, link.StoreScope, snapshot.NativeLocation)
	cancelLaunch()
	if connection == nil {
		if identity, ok := nativeprocess.FailedLaunchIdentity(launchErr); ok {
			manager.finishInspection(ctx, attempt.ID, &identity, nil)
		} else if nativeprocess.NeverStarted(launchErr) {
			closeNeverLaunched()
		} else {
			manager.keepInspectionUnresolved(attempt.ID)
		}
		return pending(fmt.Sprintf("the cleanup connection could not start: %v", launchErr))
	}
	identity, captureErr := manager.processObserver.Capture(connection.ProcessID())
	if captureErr != nil {
		manager.keepInspectionUnresolved(attempt.ID)
		return pending("the cleanup connection's process could not be captured")
	}
	closer := func() {
		closeCtx, cancel := boundedContext(context.Background(), releaseStepTimeout)
		_ = connection.Close(closeCtx)
		cancel()
	}
	defer manager.finishInspection(ctx, attempt.ID, &identity, closer)
	// The exact process is persisted and registered before any call, so a
	// crash or hang inside the call never loses a stoppable identity.
	key, err := processResourceKey(identity)
	if err != nil {
		return err
	}
	if err := manager.store.AttachInspectionProcess(ctx, attempt.ID, json.RawMessage(key)); err != nil {
		return pending("the cleanup connection's process could not be recorded")
	}
	if _, _, err := manager.store.RegisterInspectionProcess(ctx, attempt.ID, key, json.RawMessage(key)); err != nil {
		return pending("the cleanup connection's process could not be registered")
	}
	return manager.disposeOver(ctx, control, link, connection)
}

// disposeOver performs the reserved effect once, then observes.
func (manager *NativeManager) disposeOver(ctx context.Context, control store.BindingControl, link store.DispositionLink, connection DispositionConnection) error {
	// A new effect is admitted atomically with its checks: the revision is
	// open, its link pending, and the ownership claim still its own.
	effect, err := manager.store.BeginDispositionEffect(ctx, control.ControlID, control.Revision, link.ResourceID, link.Action)
	switch {
	case errors.Is(err, store.ErrEffectReserved):
		// An earlier effect was sent and is not proved yet: observe only.
	case errors.Is(err, store.ErrWorkerNotProvedStopped):
		return pending("the old worker is not proved stopped, so the conversation's " + link.Action + " waits; an operator may close this item")
	case errors.Is(err, store.ErrPhase), errors.Is(err, store.ErrResourceFenced), errors.Is(err, store.ErrNotFound):
		// The link was closed, the revision finished, or the claim moved:
		// no new effect starts.
		return nil
	case err != nil:
		return err
	default:
		callCtx, cancel := boundedContext(ctx, configurationStepTimeout)
		effectErr := connection.Effect(callCtx, link.Action, link.Locator)
		cancel()
		evidence, _ := json.Marshal(map[string]any{"action": link.Action, "error": errorText(effectErr)})
		if errors.Is(effectErr, ErrDispositionNotPerformed) {
			return manager.store.RecordDispositionEffectNoEffect(ctx, control.ControlID, control.Revision, link.ResourceID, effect.ID, evidence)
		}
		// Sent, answered or not: the effect stays reserved (uncertain) until
		// an observation proves it, so it is never sent again.
		_ = manager.store.FinishAttempt(ctx, effect.ID, "uncertain", false, evidence)
	}
	observation, err := manager.store.BeginAttempt(ctx, link.ResourceID, link.Action, "observation")
	if err != nil {
		return err
	}
	callCtx, cancel := boundedContext(ctx, configurationStepTimeout)
	proved, facts, observeErr := connection.Observe(callCtx, link.Action, link.Locator)
	cancel()
	if facts == nil {
		facts = map[string]any{}
	}
	facts["action"], facts["store"], facts["locator"] = link.Action, link.StoreScope, link.Locator
	if observeErr != nil {
		facts["error"] = observeErr.Error()
	}
	evidence, _ := json.Marshal(facts)
	if observeErr == nil && proved {
		return manager.store.FinishAttempt(ctx, observation.ID, "succeeded", true, evidence)
	}
	_ = manager.store.FinishAttempt(ctx, observation.ID, "failed", false, evidence)
	return pending("the conversation's " + link.Action + " is not proved yet")
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Disposition routes verified by owner-approved disposable probes, and the
// exact native version each was verified on (B4 §6, 2026-10-12). A route is
// supported only while the installed harness reports that version.
var verifiedDispositions = map[string]map[string]string{
	config.CodexAdapterID:    {store.ConversationArchive: "codex-cli 0.162.1", store.ConversationDelete: "codex-cli 0.162.1"},
	config.OpenCodeAdapterID: {store.ConversationDelete: "opencode v2.0.22"},
}

// VerifiedDisposition reports whether a route's disposition was verified on
// the version of the harness installed now; it reads `<binary> --version`.
func VerifiedDisposition(adapterID, conversation string, version func(adapterID string) string) bool {
	want, ok := verifiedDispositions[adapterID][conversation]
	return ok && version(adapterID) == want
}

// harnessVersionLimit bounds one `--version` read; a harness that does not
// answer by then is treated as unverified.
const harnessVersionLimit = 5 * time.Second

// HarnessVersion reads `<binary> --version` within ctx (and at most
// harnessVersionLimit). The command runs in its own process group, which is
// killed as a whole when the read ends by any path, and output pipes are not
// waited on past a short delay, so no check process outlives the call.
func HarnessVersion(ctx context.Context, binary string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, harnessVersionLimit)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "--version")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = 100 * time.Millisecond
	output, err := command.Output()
	// Whatever path ended the read (success, failure, WaitDelay after the
	// leader exited, or cancellation), the check's own process group is
	// killed, so no descendant survives it.
	if command.Process != nil {
		killProcessGroup(command.Process.Pid)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

// requireVerifiedBinary refuses a cleanup connection whose exact harness
// binary does not report a version every disposition of the route was
// verified on, or whose check outlived the cleanup deadline; nothing is
// launched.
func requireVerifiedBinary(ctx context.Context, adapterID, binary string) error {
	version, err := HarnessVersion(ctx, binary)
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nativeprocess.WrapLaunchError(fmt.Errorf("read harness version: %w", err), false, nativeprocess.Identity{})
	}
	for _, want := range verifiedDispositions[adapterID] {
		if version == want {
			return nil
		}
	}
	return nativeprocess.WrapLaunchError(fmt.Errorf("harness %s is not a version any disposition was verified on", version), false, nativeprocess.Identity{})
}

// killProcessGroup kills a check's whole process group and waits for it to
// vanish, bounded to one second: it normally returns once kill reports no
// member left, and otherwise gives up after the bound without claiming so.
func killProcessGroup(pgid int) {
	deadline := time.Now().Add(time.Second)
	for {
		if err := syscall.Kill(-pgid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) || time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}
