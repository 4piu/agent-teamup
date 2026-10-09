package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type processTestRuntime struct {
	CodexRuntime
	state     *store.Store
	t         *testing.T
	commandID string
}

func (runtime processTestRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CodexController, error) {
	controller, err := runtime.CodexRuntime.Launch(ctx, authority, profile)
	if err != nil {
		return nil, err
	}
	return &processTestController{CodexController: controller, runtime: runtime}, nil
}

type processTestController struct {
	CodexController
	runtime processTestRuntime
}

func (*processTestController) ProcessID() int { return 301 }
func (controller *processTestController) checkRecord(ctx context.Context) {
	controller.runtime.t.Helper()
	binding, err := controller.runtime.state.GetByOrigin(ctx, controller.runtime.commandID)
	if err != nil {
		controller.runtime.t.Fatal(err)
	}
	record, found, err := controller.runtime.state.NativeProcess(ctx, binding.ID)
	if err != nil || !found || record.Exited || record.Identity.PID != 301 {
		controller.runtime.t.Fatalf("effect without process record: %+v found=%v err=%v", record, found, err)
	}
}
func (controller *processTestController) Start(ctx context.Context, options codex.StartOptions) (codex.ControllerObservation, error) {
	controller.checkRecord(ctx)
	return controller.CodexController.Start(ctx, options)
}
func (controller *processTestController) Resume(ctx context.Context, options codex.ResumeOptions) (codex.ControllerObservation, error) {
	controller.checkRecord(ctx)
	return controller.CodexController.Resume(ctx, options)
}

func processObserverFixture(t *testing.T) nativeprocess.Observer {
	t.Helper()
	root := t.TempDir()
	observer := nativeprocess.Observer{ProcRoot: root, BootIDPath: filepath.Join(root, "boot"), GroupExists: func(int) (bool, error) { return false, nil }}
	if err := os.WriteFile(observer.BootIDPath, []byte("fixture-boot"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "301"), 0700); err != nil {
		t.Fatal(err)
	}
	writeControllerStat(t, observer, 900)
	return observer
}
func writeControllerStat(t *testing.T, observer nativeprocess.Observer, ticks uint64) {
	t.Helper()
	fields := make([]string, 20)
	for index := range fields {
		fields[index] = "0"
	}
	fields[0], fields[2], fields[19] = "S", "301", fmt.Sprint(ticks)
	if err := os.WriteFile(filepath.Join(observer.ProcRoot, "301", "stat"), []byte("301 (native controller) "+strings.Join(fields, " ")), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRestartProcessEvidencePreservesExactIdentityAndAllowsNewAcquisition(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := nativeManagerFixture(t)
	manager.processObserver = processObserverFixture(t)
	manager.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("process-recovery-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	initial, _, err := state.NativeProcess(ctx, created.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	binding, err := state.Get(ctx, created.BindingID)
	owners := manager.owners.(*fakeControlOwnerClient)
	if err != nil || binding.ControllerState != "unknown" || binding.ControlOwner.ControlMode != "managed" || owners.releaseCalls != 0 || binding.AvailabilitySummary == "" {
		t.Fatalf("live writer released: %+v releases=%d err=%v", binding, owners.releaseCalls, err)
	}
	// A reused PID cannot stand in for the old controller, but a surviving
	// wrapper child in the owned group still prevents handback.
	writeControllerStat(t, manager.processObserver, 901)
	manager.processObserver.GroupExists = func(int) (bool, error) { return true, nil }
	manager.reconcileNativeProcesses(ctx)
	binding, _ = state.Get(ctx, created.BindingID)
	if binding.ControllerState != "unknown" || owners.releaseCalls != 0 {
		t.Fatalf("surviving group released: %+v", binding)
	}
	manager.processObserver.GroupExists = func(int) (bool, error) { return false, nil }
	manager.reconcileNativeProcesses(ctx)
	binding, _ = state.Get(ctx, created.BindingID)
	if binding.ControllerState != "none" || binding.TurnState != "idle" || binding.ControlOwner.ControlMode != "byoc" || binding.NativeLocator != nativeThread || binding.MemberID != nativeMember {
		t.Fatalf("exact recovery=%+v", binding)
	}
	command := "cmd_process_recovery_acquire"
	manager.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	acquired := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: command, InputDigest: testDigest("process-recovery-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
	next, found, err := state.NativeProcess(ctx, binding.ID)
	if err != nil || !found || next.Exited || next.AcquisitionID == initial.AcquisitionID || acquired.BindingID != created.BindingID || acquired.MemberID == nil || created.MemberID == nil || *acquired.MemberID != *created.MemberID || runtime.controllers[1].resumeCalls != 1 {
		t.Fatalf("reacquire=%+v record=%+v err=%v", acquired, next, err)
	}
	if err := state.MarkNativeProcessExited(ctx, binding.ID, initial.AcquisitionID); !errors.Is(err, store.ErrCommandConflict) {
		t.Fatalf("old exit changed new writer: %v", err)
	}
}

func TestRestartObservationFailureAndLostHandbackRemainRetryable(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := nativeManagerFixture(t)
	manager.processObserver = processObserverFixture(t)
	manager.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("process-lost-handback"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	if err := os.WriteFile(filepath.Join(manager.processObserver.ProcRoot, "301", "stat"), []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	binding, _ := state.Get(ctx, created.BindingID)
	owners := manager.owners.(*fakeControlOwnerClient)
	if binding.ControllerState != "unknown" || owners.releaseCalls != 0 || !strings.Contains(binding.AvailabilitySummary, "malformed") {
		t.Fatalf("unreadable record=%+v", binding)
	}
	if err := os.Remove(filepath.Join(manager.processObserver.ProcRoot, "301", "stat")); err != nil {
		t.Fatal(err)
	}
	owners.setReleaseFailure(errors.New("core temporarily unavailable"))
	manager.reconcileNativeProcesses(ctx)
	binding, _ = state.Get(ctx, created.BindingID)
	record, _, _ := state.NativeProcess(ctx, binding.ID)
	if !record.Exited || binding.PendingOwnerRelease == nil || binding.ControllerState != "unknown" || binding.ControlOwner.ControlMode != "managed" {
		t.Fatalf("lost handback forgotten: %+v process=%+v", binding, record)
	}
	owners.setReleaseFailure(nil)
	manager.reconcileNativeProcesses(ctx)
	binding, _ = state.Get(ctx, created.BindingID)
	if binding.PendingOwnerRelease != nil || binding.ControllerState != "none" || binding.ControlOwner.ControlMode != "byoc" {
		t.Fatalf("retry failed: %+v", binding)
	}
}

type processClaudeRuntime struct {
	ClaudeRuntime
	failContext bool
}
type processClaudeController struct{ ClaudeController }

func (*processClaudeController) ProcessID() int { return 301 }
func (runtime *processClaudeRuntime) LaunchNew(ctx context.Context, authority RegisteredBinding, profile config.Profile, sessionID, config string) (ClaudeController, error) {
	controller, err := runtime.ClaudeRuntime.LaunchNew(ctx, authority, profile, sessionID, config)
	if err != nil {
		return nil, err
	}
	return &processClaudeController{controller}, nil
}

type rejectedClaudeContext struct{ ClaudeControlPlane }

func (rejectedClaudeContext) SetManagedContext(teamup.ManagedContext) error {
	return errors.New("private endpoint setup failed")
}
func (runtime *processClaudeRuntime) OpenControl(bindingID, sessionID string) (ClaudeControlPlane, error) {
	plane, err := runtime.ClaudeRuntime.OpenControl(bindingID, sessionID)
	if err != nil {
		return nil, err
	}
	if runtime.failContext {
		return rejectedClaudeContext{plane}, nil
	}
	return plane, nil
}

func TestClaudeFailureBeforeLaunchReleasesNewClaimDespiteOldProcessRecord(t *testing.T) {
	ctx := context.Background()
	manager, state, runtime := claudeManagerFixture(t)
	manager.processObserver = processObserverFixture(t)
	wrapper := &processClaudeRuntime{ClaudeRuntime: runtime}
	manager.claudeRuntime = wrapper
	created := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("claude-record-prelaunch"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	if err := os.Remove(filepath.Join(manager.processObserver.ProcRoot, "301", "stat")); err != nil {
		t.Fatal(err)
	}
	released := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_claude_record_release", InputDigest: testDigest("claude-record-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}))
	prior, _, err := state.NativeProcess(ctx, created.BindingID)
	if err != nil || !prior.Exited {
		t.Fatalf("prior process=%+v err=%v", prior, err)
	}
	wrapper.failContext = true
	outcome := manager.Mutate(ctx, MutationRequest{CommandID: "cmd_claude_record_no_launch", InputDigest: testDigest("claude-record-no-launch"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision}})
	binding, err := state.Get(ctx, created.BindingID)
	if err != nil || outcome.Terminal != "outcome_unknown" || runtime.launchedResume != 0 || binding.ControlOwner.ControlMode != "byoc" || binding.ControlOwner.AcquisitionID == prior.AcquisitionID || binding.PendingOwnerRelease != nil {
		t.Fatalf("definite no-launch claim leaked: outcome=%+v binding=%+v launches=%d err=%v", outcome, binding, runtime.launchedResume, err)
	}
	still, _, _ := state.NativeProcess(ctx, binding.ID)
	if still != prior {
		t.Fatalf("prelaunch cleanup changed old process record: got=%+v want=%+v", still, prior)
	}
}
