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

func TestAT187ClaudeAutomaticRecoveryWithSavedModelAndDefaultEffort(t *testing.T) {
	ctx := authorizedContext()
	manager, state, fake := claudeManagerFixture(t)
	current := teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1, IntentionalStopCount: 2}
	manager.SetServiceContextClient(&fakeServiceContextClient{value: current})
	if err := manager.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	profile := manager.config.Profiles["claude"]
	profile.ReasoningEffort = ""
	manager.config.Profiles["claude"] = profile
	manager.claudeRuntime = &at187ArgumentRuntime{ClaudeRuntime: fake}
	spawned := successfulProjection(t, manager.spawnClaude(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("at187-recovery-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}, profile))
	// Recovery eligibility requires an existing locator. Preserve that rule:
	// the saved profile is model-only, but exact-conversation resume uses no
	// model or effort override, just as it did before this repair.
	fake.launches[0].processClosed()
	runtime := &at187ArgumentRuntime{ClaudeRuntime: fake}
	restarted, err := NewMultiHarnessManager(state, manager.config, &fakeRuntime{}, runtime)
	if err != nil {
		t.Fatal(err)
	}
	restarted.processObserver = manager.processObserver
	restarted.SetControlOwnerClient(manager.owners)
	restarted.SetServiceContextClient(&fakeServiceContextClient{value: current})
	if err := restarted.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.InitializeServiceContext(ctx); err != nil {
		t.Fatal(err)
	}
	binding, err := state.Get(ctx, spawned.BindingID)
	if err != nil || !binding.DesiredRunning || binding.NativeLocator == "" || binding.ControllerState != "none" {
		t.Fatalf("recovery input=%+v err=%v", binding, err)
	}
	restarted.recoverBinding(ctx, binding, current)
	recovered, err := state.Get(ctx, spawned.BindingID)
	if err != nil || recovered.ControllerState != "ready" || recovered.MemberID != *spawned.MemberID || recovered.NativeLocator != *spawned.NativeConversationID || fake.launchedNew != 1 || fake.launchedResume != 1 || len(runtime.profiles) != 1 || runtime.profiles[0].Model != "" || runtime.profiles[0].ReasoningEffort != "" {
		t.Fatalf("recovered=%+v profiles=%+v err=%v", recovered, runtime.profiles, err)
	}
	if recovered.RequestedSettings.Model == nil || *recovered.RequestedSettings.Model != "haiku" || recovered.RequestedSettings.ReasoningEffort != nil || recovered.EffectiveSettings.ReasoningEffort != nil {
		t.Fatalf("settings changed=%+v", recovered)
	}
	commandID, _ := recoveryIdentity(binding.ID, binding.DesiredSourceAcquisitionID)
	journal, found, err := state.Journal(ctx, commandID)
	if err != nil || !found || journal.Origin != store.JournalOriginManagerRecovery || journal.Terminal != "succeeded" {
		t.Fatalf("journal=%+v found=%v err=%v", journal, found, err)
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

// Crash cut: a recovery journal commits before its reservation hold is
// opened, and the core's authority registration names that hold. A restart
// after the journal and before the PUT reopens the hold before any
// registration or effect; a journal that already finished is not reopened.
func TestRestartReopensTheReservationHoldOfAnUnfinishedRecovery(t *testing.T) {
	restarted, state, _, _, _, _ := recoveryWithoutDispatchAuthority(t)
	holds := newFakeHolds()
	restarted.holds = &workHolds{client: holds}
	current, err := restarted.refreshServiceContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := state.ListRecoveryCandidates(context.Background())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("recovery candidates = %+v err=%v", candidates, err)
	}
	binding := candidates[0]
	commandID, digest := recoveryIdentity(binding.ID, binding.DesiredSourceAcquisitionID)
	// The journal is committed; the process dies before the hold PUT.
	if _, _, _, err = restarted.reserveMutation(context.Background(), MutationRequest{
		CommandID: commandID, InputDigest: digest, Operation: "controller.acquire",
		Input:  operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision},
		origin: store.JournalOriginManagerRecovery, source: binding.DesiredSourceAcquisitionID, service: &current,
	}); err != nil {
		t.Fatal(err)
	}
	if holds.isOpen(reservationHoldID(commandID)) {
		t.Fatal("the hold was open before the crash cut")
	}
	if err := restarted.restoreWorkHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !holds.isOpen(reservationHoldID(commandID)) {
		t.Fatal("restart did not reopen the unfinished recovery's reservation hold")
	}
	// Once the journal is terminal the hold is settled, not reopened.
	if _, err := state.Complete(context.Background(), commandID, "failed", store.Patch{FailureCode: "interrupted", FailureSummary: "the recovery was interrupted"}); err != nil {
		t.Fatal(err)
	}
	later := newFakeHolds()
	restarted.holds = &workHolds{client: later}
	if err := restarted.restoreWorkHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	if later.isOpen(reservationHoldID(commandID)) {
		t.Fatal("a finished recovery's hold was reopened")
	}
}
