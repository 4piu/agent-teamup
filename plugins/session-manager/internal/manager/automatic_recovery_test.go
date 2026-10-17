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
	ctx := authorizedContext()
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
		closeCtx, cancel := context.WithTimeout(authorizedContext(), time.Second)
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
	ctx := authorizedContext()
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
	ctx := authorizedContext()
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

// recoveryWithoutDispatchAuthority builds the state of TestAutomaticRecovery...:
// a spawned worker whose controller was lost, handed back to byoc, with the
// recovery pass run from a context that carries no dispatch authority, as the
// manager's own pass does.
func recoveryWithoutDispatchAuthority(t *testing.T) (restarted *NativeManager, state *store.Store, owners *fakeControlOwnerClient, runtime *fakeRuntime, bindingID, oldSource string) {
	t.Helper()
	ctx := authorizedContext()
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
		CommandID: testCommand, InputDigest: testDigest("recovery-authority-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	before, err := state.Get(ctx, created.BindingID)
	if err != nil || !before.DesiredRunning {
		t.Fatalf("intent=%+v err=%v", before, err)
	}
	if err := os.Remove(observer.ProcRoot + "/301/stat"); err != nil {
		t.Fatal(err)
	}
	restarted, err = NewNativeManager(state, first.config, processTestRuntime{CodexRuntime: runtime, state: state, t: t, commandID: testCommand})
	if err != nil {
		t.Fatal(err)
	}
	restarted.processObserver = observer
	owners = first.owners.(*fakeControlOwnerClient)
	restarted.SetControlOwnerClient(owners)
	restarted.SetServiceContextClient(serviceContext)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(authorizedContext(), time.Second)
		defer cancel()
		_ = restarted.CloseOwned(closeCtx)
	})
	if err := restarted.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	writeControllerStat(t, observer, 901)
	return restarted, state, owners, runtime, created.BindingID, before.DesiredSourceAcquisitionID
}

// A recovery is its own effect creator: it registers with the core before any
// native or room effect, stores the epoch it was issued, and carries that
// tuple (not the spawn's) on confirm, claim and its report.
func TestAutomaticRecoveryRegistersItsOwnAuthorityBeforeAnyEffect(t *testing.T) {
	restarted, state, owners, runtime, bindingID, oldSource := recoveryWithoutDispatchAuthority(t)
	launchedBefore := runtime.launched
	owners.recoveryEpoch = 6
	restarted.runRecoveryPass(context.Background())
	waitForStoredBinding(t, state, bindingID, func(binding store.Binding) bool {
		return binding.ControllerState == "ready" && binding.DesiredSourceAcquisitionID != oldSource
	})
	commandID, _ := recoveryIdentity(bindingID, oldSource)
	if len(owners.recoveryRequests) != 1 {
		t.Fatalf("recovery registrations = %+v", owners.recoveryRequests)
	}
	registration := owners.recoveryRequests[0]
	binding, err := state.Get(context.Background(), bindingID)
	if err != nil {
		t.Fatal(err)
	}
	link, err := state.BindingRegistration(context.Background(), bindingID)
	if err != nil || registration.CommandID != commandID || registration.BindingID != bindingID || registration.HoldID != "res:"+commandID ||
		registration.MemberID != link.MemberID || registration.MemberEpoch != link.MemberEpoch || registration.SourceOwner.ControlMode != "byoc" ||
		registration.ServiceContext.ServiceID != "svc_00000000000000000000000000" || registration.ServiceContext.EnablementRevision != 1 || registration.ServiceContext.IntentionalStopCount != 2 {
		t.Fatalf("registration = %+v link=%+v binding=%+v err=%v", registration, link, binding, err)
	}
	if runtime.launched != launchedBefore+1 {
		t.Fatalf("recovery launches = %d", runtime.launched-launchedBefore)
	}
	if epoch, found, err := state.CoreAuthorityEpoch(context.Background(), commandID); err != nil || !found || epoch != 6 {
		t.Fatalf("journal epoch = %d found=%v err=%v", epoch, found, err)
	}
	claimed := false
	for _, request := range owners.claimRequests {
		if request.AcquisitionID == store.AcquisitionID(store.Journal{CommandID: commandID, TargetRevision: registration.BindingRevision}) {
			claimed = request.EffectAuthority == (teamup.EffectAuthority{CommandID: commandID, Epoch: 6})
		}
	}
	if !claimed {
		t.Fatalf("the recovery claim did not carry the recovery's own authority: %+v", owners.claimRequests)
	}
	reports, err := state.CommandReports(context.Background(), commandID)
	if err != nil || len(reports) != 1 || reports[0].Kind != "recovery" || reports[0].EffectEpoch != 6 || reports[0].Body.Terminal != "succeeded" {
		t.Fatalf("recovery reports = %+v err=%v", reports, err)
	}
}

// A refused or unreachable registration leaves the recovery with no authority:
// nothing is launched, and the recovery ends failed without a report.
func TestAutomaticRecoveryWithoutAuthorityLaunchesNothing(t *testing.T) {
	restarted, state, owners, runtime, bindingID, oldSource := recoveryWithoutDispatchAuthority(t)
	launchedBefore := runtime.launched
	owners.recoveryErr = &teamup.ResponseError{Status: 409, Code: "recovery_authority_conflict", Message: "the source owner changed"}
	restarted.runRecoveryPass(context.Background())
	commandID, _ := recoveryIdentity(bindingID, oldSource)
	var journal store.Journal
	deadline := time.Now().Add(5 * time.Second)
	for {
		found := false
		var err error
		if journal, found, err = state.Journal(context.Background(), commandID); err != nil {
			t.Fatal(err)
		} else if found && journal.Terminal != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recovery journal never finished: %+v", journal)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if journal.Terminal != "failed" || runtime.launched != launchedBefore {
		t.Fatalf("journal=%+v launches=%d", journal, runtime.launched-launchedBefore)
	}
	if _, found, err := state.CoreAuthorityEpoch(context.Background(), commandID); err != nil || found {
		t.Fatalf("an authority was recorded without a registration: found=%v err=%v", found, err)
	}
	if reports, err := state.CommandReports(context.Background(), commandID); err != nil || len(reports) != 0 {
		t.Fatalf("a recovery that never registered reported: %+v err=%v", reports, err)
	}
}
