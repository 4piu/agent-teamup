package manager

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type fakeServiceContextClient struct {
	mu    sync.Mutex
	value teamup.ServiceContext
	err   error
	calls int
}

func (client *fakeServiceContextClient) ServiceContext(context.Context) (teamup.ServiceContext, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.calls++
	return client.value, client.err
}

func (client *fakeServiceContextClient) setError(err error) {
	client.mu.Lock()
	client.err = err
	client.mu.Unlock()
}

func TestAutomaticRecoveryUsesExactAcquireAndInternalOrigin(t *testing.T) {
	ctx := context.Background()
	first, state, runtime := nativeManagerFixture(t)
	observer := processObserverFixture(t)
	first.processObserver = observer
	first.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	serviceContext := &fakeServiceContextClient{value: teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1, IntentionalStopCount: 2}}
	first.SetServiceContextClient(serviceContext)
	if err := first.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	created := successfulProjection(t, first.Spawn(ctx, SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("automatic-recovery-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	before, err := state.Get(ctx, created.BindingID)
	if err != nil || !before.DesiredRunning || before.DesiredSourceAcquisitionID == "" {
		t.Fatalf("intent=%+v err=%v", before, err)
	}
	oldSource := before.DesiredSourceAcquisitionID
	if err := os.Remove(observer.ProcRoot + "/301/stat"); err != nil {
		t.Fatal(err)
	}

	restarted, err := NewNativeManager(state, first.config, processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand})
	if err != nil {
		t.Fatal(err)
	}
	restarted.processObserver = observer
	restarted.SetControlOwnerClient(first.owners)
	restarted.SetServiceContextClient(serviceContext)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = restarted.CloseOwned(closeCtx)
	})
	if err := restarted.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	ready, err := state.Get(ctx, created.BindingID)
	if err != nil || ready.ControllerState != "none" || ready.ControlOwner == nil || ready.ControlOwner.ControlMode != "byoc" {
		t.Fatalf("pre-recovery handback=%+v err=%v", ready, err)
	}
	writeControllerStat(t, observer, 901)
	restarted.runRecoveryPass(ctx)
	recovered := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.ControllerState == "ready" && binding.DesiredSourceAcquisitionID != oldSource
	})
	if recovered.NativeLocator != nativeThread || recovered.MemberID != nativeMember || runtime.launched != 2 || runtime.controllers[1].resumeCalls != 1 {
		t.Fatalf("recovered=%+v launches=%d resume=%d", recovered, runtime.launched, runtime.controllers[1].resumeCalls)
	}
	commandID, _ := recoveryIdentity(ready.ID, oldSource)
	journal, found, err := state.Journal(ctx, commandID)
	if err != nil || !found || journal.Origin != store.JournalOriginManagerRecovery || journal.SourceAcquisitionID != oldSource || journal.Terminal != "succeeded" || journal.ReportPending {
		t.Fatalf("recovery journal=%+v found=%v err=%v", journal, found, err)
	}
}

func TestAutomaticRecoveryContextFailureDoesNotReserveOrInvokeNative(t *testing.T) {
	ctx := context.Background()
	first, state, runtime := nativeManagerFixture(t)
	observer := processObserverFixture(t)
	first.processObserver = observer
	first.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	serviceContext := &fakeServiceContextClient{value: teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1, IntentionalStopCount: 2}}
	first.SetServiceContextClient(serviceContext)
	if err := first.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	created := successfulProjection(t, first.Spawn(ctx, SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("automatic-context-failure-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	if err := os.Remove(observer.ProcRoot + "/301/stat"); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewNativeManager(state, first.config, processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand})
	if err != nil {
		t.Fatal(err)
	}
	restarted.processObserver = observer
	restarted.SetControlOwnerClient(first.owners)
	restarted.SetServiceContextClient(serviceContext)
	if err := restarted.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	ready, err := state.Get(ctx, created.BindingID)
	if err != nil || ready.ControllerState != "none" {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	serviceContext.setError(errors.New("core unavailable"))
	restarted.runRecoveryPass(ctx)
	time.Sleep(20 * time.Millisecond)
	if runtime.launched != 1 {
		t.Fatalf("native invoked without current service context: launches=%d", runtime.launched)
	}
	commandID, _ := recoveryIdentity(ready.ID, ready.DesiredSourceAcquisitionID)
	if journal, found, err := state.Journal(ctx, commandID); err != nil || found {
		t.Fatalf("recovery reserved before current context: journal=%+v found=%v err=%v", journal, found, err)
	}
}

func TestAutomaticRecoveryWrongMemberConsumesSourceWithoutRetry(t *testing.T) {
	ctx := context.Background()
	first, state, runtime := nativeManagerFixture(t)
	observer := processObserverFixture(t)
	first.processObserver = observer
	first.runtime = processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand}
	serviceContext := &fakeServiceContextClient{value: teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1, IntentionalStopCount: 2}}
	first.SetServiceContextClient(serviceContext)
	if err := first.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	created := successfulProjection(t, first.Spawn(ctx, SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("automatic-wrong-member-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	if err := os.Remove(observer.ProcRoot + "/301/stat"); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewNativeManager(state, first.config, processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand})
	if err != nil {
		t.Fatal(err)
	}
	restarted.processObserver = observer
	restarted.SetControlOwnerClient(first.owners)
	restarted.SetServiceContextClient(serviceContext)
	if err := restarted.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	ready, err := state.Get(ctx, created.BindingID)
	if err != nil || ready.ControllerState != "none" {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	oldSource := ready.DesiredSourceAcquisitionID
	runtime.member = nativeMember2
	writeControllerStat(t, observer, 902)
	restarted.runRecoveryPass(ctx)
	failed := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.ActiveCommandID == "" && binding.RecoveryAttemptConsumed && binding.LastFailure != nil
	})
	if failed.ControllerState != "none" || failed.DesiredSourceAcquisitionID != oldSource || failed.LastFailure.Code != "context_mismatch" || runtime.launched != 2 || runtime.controllers[1].resumeCalls != 1 {
		t.Fatalf("wrong-member recovery=%+v launches=%d resume=%d", failed, runtime.launched, runtime.controllers[1].resumeCalls)
	}
	restarted.runRecoveryPass(ctx)
	time.Sleep(20 * time.Millisecond)
	if runtime.launched != 2 {
		t.Fatalf("consumed wrong-member source retried: launches=%d", runtime.launched)
	}
}
