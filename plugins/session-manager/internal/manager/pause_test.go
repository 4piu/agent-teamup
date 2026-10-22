package manager

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type fakePauseFence struct {
	fence                    teamup.DeliveryFence
	fenceCalls, releaseCalls int
	recoverCalls             int
	pending                  int
	lostFenceResponse        bool
	lostReleaseResponse      bool
	lostRecoverResponse      bool
	loseReadAfterRelease     bool
	noFenceEffect            bool
	noRecoverEffect          bool
	delayReleaseEffect       bool
	delayedRevision          int64
	delayedToken             string
	getFailures              int
}

func (fake *fakePauseFence) DeliveryFence(_ context.Context, memberID string) (teamup.DeliveryFence, error) {
	if fake.getFailures > 0 {
		fake.getFailures--
		return teamup.DeliveryFence{}, errors.New("temporary core status failure")
	}
	if fake.fence.MemberID == "" {
		fake.fence = teamup.DeliveryFence{MemberID: memberID, State: "released"}
	}
	return fake.fence, nil
}

func TestPauseCompletesWhenDrainFindsNoActivePeer(t *testing.T) {
	manager, state, controller, _, pausing := pausingCodexTask(t)
	manager.mu.Lock()
	control := manager.controls[pausing.BindingID]
	manager.mu.Unlock()
	control.plane.Lifecycle().(*fakeEvidence).drainResult = &codexproxy.DrainResult{Outcome: codexproxy.DrainOutcomeNoPeer}
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()

	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), pausing.BindingID)
	if err != nil || paused.PauseState != "paused" || paused.ControllerState != "none" || controller.closed != 1 {
		t.Fatalf("no-peer pause=%+v closed=%d err=%v", paused, controller.closed, err)
	}
}

func TestPauseNamesActivePeerDrainFailures(t *testing.T) {
	tests := []struct {
		name, want string
		result     codexproxy.DrainResult
		err        error
	}{
		{name: "non-graceful", want: "active peer drain was non-graceful", result: codexproxy.DrainResult{Outcome: codexproxy.DrainOutcomeNonGraceful}},
		{name: "acknowledgement-lost", want: "active peer drain acknowledgement lost", err: errors.New("fixture peer dropped")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager, state, controller, _, pausing := pausingCodexTask(t)
			manager.mu.Lock()
			control := manager.controls[pausing.BindingID]
			manager.mu.Unlock()
			evidence := control.plane.Lifecycle().(*fakeEvidence)
			evidence.drainResult, evidence.drainErr = &test.result, test.err
			controller.mu.Lock()
			controller.readStatus = "idle"
			controller.mu.Unlock()

			manager.reconcilePauses(authorizedContext())
			failed, err := state.Get(authorizedContext(), pausing.BindingID)
			if err != nil || failed.PauseState != "error" || failed.LastFailure == nil ||
				!strings.Contains(failed.LastFailure.Summary, test.want) || controller.closed != 0 {
				t.Fatalf("drain failure=%+v closed=%d err=%v", failed, controller.closed, err)
			}
		})
	}
}

func TestPauseNoPeerStillRequiresPostFenceNativeIdle(t *testing.T) {
	manager, state, controller, _, pausing := pausingCodexTask(t)
	manager.mu.Lock()
	control := manager.controls[pausing.BindingID]
	manager.mu.Unlock()
	evidence := control.plane.Lifecycle().(*fakeEvidence)
	evidence.drainResult = &codexproxy.DrainResult{Outcome: codexproxy.DrainOutcomeNoPeer}
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	evidence.onDrain = func() {
		controller.mu.Lock()
		controller.readStatus = "active"
		controller.readTurns = []codex.Turn{{ID: nativeTurn, Status: "inProgress"}}
		controller.mu.Unlock()
		evidence.onDrain = nil
	}

	manager.reconcilePauses(authorizedContext())
	still, err := state.Get(authorizedContext(), pausing.BindingID)
	if err != nil || still.PauseState != "pausing" || controller.closed != 0 {
		t.Fatalf("post-fence work was closed: binding=%+v closed=%d err=%v", still, controller.closed, err)
	}
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.readTurns = nil
	controller.mu.Unlock()
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), pausing.BindingID)
	if err != nil || paused.PauseState != "paused" || controller.closed != 1 {
		t.Fatalf("later idle did not finish pause: binding=%+v closed=%d err=%v", paused, controller.closed, err)
	}
}

func TestUnknownPreparedResumeReconcilesInBackgroundWithoutLateSuccess(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("unknown-resume-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("unknown-resume-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v err=%v", paused, err)
	}
	acquire := store.MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("unknown-resume-acquire"), Operation: "controller.acquire", BindingID: created.BindingID, ExpectedRevision: paused.Revision}
	if _, _, _, err := state.Reserve(authorizedContext(), acquire); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(authorizedContext(), acquire.CommandID, "succeeded", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	fences.getFailures = 1
	fences.noRecoverEffect = true
	outcome := manager.Mutate(authorizedContext(), MutationRequest{CommandID: acquire.CommandID, InputDigest: acquire.InputDigest, Operation: acquire.Operation,
		Input: operations.MutationInput{BindingID: acquire.BindingID, ExpectedRevision: acquire.ExpectedRevision}})
	if outcome.Terminal != "outcome_unknown" {
		t.Fatalf("transient status failure=%+v", outcome)
	}
	intermediate, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || intermediate.PauseState != "resuming" {
		t.Fatalf("premature error=%+v err=%v", intermediate, err)
	}
	fences.noRecoverEffect = false
	manager.reconcilePauses(authorizedContext())
	recovered, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || recovered.PauseState != "error" || fences.fence.State != "fenced" {
		t.Fatalf("background recovery=%+v fence=%+v err=%v", recovered, fences.fence, err)
	}
	journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending || journal.Phase != "terminal" {
		t.Fatalf("late success leaked: journal=%+v err=%v", journal, err)
	}
}

func (fake *fakePauseFence) FenceDeliveries(_ context.Context, memberID string, expected int64, token string) (teamup.DeliveryFence, error) {
	fake.fenceCalls++
	if fake.noFenceEffect {
		return teamup.DeliveryFence{}, errors.New("core unavailable before commit")
	}
	if fake.fence.State != "released" || fake.fence.Revision != expected {
		return teamup.DeliveryFence{}, errors.New("stale fence revision")
	}
	fake.fence = teamup.DeliveryFence{MemberID: memberID, State: "fenced", Revision: expected + 1, OperationToken: token}
	fake.pending = 0 // Core cancels still-pending delivery in the same fence commit.
	if fake.lostFenceResponse {
		return teamup.DeliveryFence{}, errors.New("response lost after commit")
	}
	return fake.fence, nil
}

func TestPauseUnsupportedAdaptersDoNotWriteIntentOrFence(t *testing.T) {
	tests := []struct {
		name, harness, profile string
		fixture                func(*testing.T) (*NativeManager, *store.Store)
	}{
		{"copilot", "copilot", "copilot", func(t *testing.T) (*NativeManager, *store.Store) {
			manager, state, _ := copilotManagerFixture(t)
			return manager, state
		}},
		{"cursor", "cursor", "cursor", func(t *testing.T) (*NativeManager, *store.Store) {
			manager, state, _ := cursorManagerFixture(t)
			return manager, state
		}},
		{"opencode", "opencode", "opencode", func(t *testing.T) (*NativeManager, *store.Store) {
			manager, state, _ := openCodeManagerFixture(t)
			return manager, state
		}},
		{"grok", "candidate", "candidate", func(t *testing.T) (*NativeManager, *store.Store) {
			manager, state, _ := candidateACPManagerFixture(t, config.GrokAdapterID, true)
			return manager, state
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager, state := test.fixture(t)
			fences := &fakePauseFence{}
			manager.SetPauseFenceClient(fences)
			created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("unsupported-" + test.name),
				Input: operations.SpawnInput{HarnessID: test.harness, ProfileID: test.profile},
			}))
			commandID := "cmd_7123456789abcdefghjkmnpqrs"
			outcome := manager.Mutate(authorizedContext(), MutationRequest{CommandID: commandID, InputDigest: testDigest("pause-" + test.name), Operation: "controller.pause",
				Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}})
			if outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" || fences.fenceCalls != 0 {
				t.Fatalf("unsupported Pause changed core: outcome=%+v fenceCalls=%d", outcome, fences.fenceCalls)
			}
			binding, err := state.Get(authorizedContext(), created.BindingID)
			if err != nil || binding.PauseState != "none" || binding.Revision != created.Revision {
				t.Fatalf("unsupported Pause changed binding: %+v err=%v", binding, err)
			}
			if _, found, err := state.Journal(authorizedContext(), commandID); err != nil || found {
				t.Fatalf("unsupported Pause wrote journal: found=%t err=%v", found, err)
			}
		})
	}
}

func (fake *fakePauseFence) ReleaseDeliveries(_ context.Context, memberID string, expected int64, token string) (teamup.DeliveryFence, error) {
	fake.releaseCalls++
	if fake.fence.State != "fenced" || fake.fence.Revision != expected || fake.fence.OperationToken != token {
		return teamup.DeliveryFence{}, errors.New("wrong fence release")
	}
	if fake.delayReleaseEffect {
		fake.delayedRevision, fake.delayedToken = expected, token
		return teamup.DeliveryFence{}, errors.New("release response lost before delayed commit")
	}
	fake.fence = teamup.DeliveryFence{MemberID: memberID, State: "released", Revision: expected + 1, OperationToken: token}
	if fake.loseReadAfterRelease {
		fake.getFailures = 1
	}
	if fake.lostReleaseResponse {
		return teamup.DeliveryFence{}, errors.New("release response lost after commit")
	}
	return fake.fence, nil
}

func (fake *fakePauseFence) RecoverDeliveries(_ context.Context, memberID string, oldRevision int64, oldToken, recoveryToken string) (teamup.DeliveryFence, error) {
	fake.recoverCalls++
	if fake.noRecoverEffect {
		return teamup.DeliveryFence{}, errors.New("core recovery unavailable before commit")
	}
	if fake.fence.State == "fenced" && fake.fence.OperationToken == recoveryToken &&
		(fake.fence.Revision == oldRevision+1 || fake.fence.Revision == oldRevision+2) {
		return fake.fence, nil
	}
	if fake.fence.OperationToken != oldToken {
		return teamup.DeliveryFence{}, errors.New("stale recovery token")
	}
	switch {
	case fake.fence.State == "fenced" && fake.fence.Revision == oldRevision:
		fake.fence = teamup.DeliveryFence{MemberID: memberID, State: "fenced", Revision: oldRevision + 1, OperationToken: recoveryToken}
	case fake.fence.State == "released" && fake.fence.Revision == oldRevision+1:
		fake.fence = teamup.DeliveryFence{MemberID: memberID, State: "fenced", Revision: oldRevision + 2, OperationToken: recoveryToken}
	default:
		return teamup.DeliveryFence{}, errors.New("stale recovery revision")
	}
	fake.pending = 0
	if fake.lostRecoverResponse {
		return teamup.DeliveryFence{}, errors.New("recovery response lost after commit")
	}
	return fake.fence, nil
}

func (fake *fakePauseFence) commitDelayedRelease() bool {
	if fake.delayedToken == "" || fake.fence.State != "fenced" ||
		fake.fence.Revision != fake.delayedRevision || fake.fence.OperationToken != fake.delayedToken {
		return false
	}
	fake.fence.State, fake.fence.Revision = "released", fake.fence.Revision+1
	return true
}

func TestUnknownResumeRefenceKeepsLiveControllerOwnedAndInspectable(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{lostReleaseResponse: true, loseReadAfterRelease: true}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("unknown-live-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("unknown-live-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v err=%v", paused, err)
	}
	acquire := MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("unknown-live-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: paused.Revision}}
	outcome := manager.Mutate(authorizedContext(), acquire)
	if outcome.Terminal != "outcome_unknown" || fences.fence.State != "released" {
		t.Fatalf("lost release observation=%+v fence=%+v", outcome, fences.fence)
	}
	manager.reconcilePauses(authorizedContext())
	recovered, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || recovered.PauseState != "error" || recovered.ControllerState != "ready" ||
		!manager.pauseControllerReady(recovered) || fences.fence.State != "fenced" {
		t.Fatalf("live controller was lost or mislabeled: %+v fence=%+v err=%v", recovered, fences.fence, err)
	}
	journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("uncertain command became a late success: %+v err=%v", journal, err)
	}
	manager.mu.Lock()
	owned := manager.controls[created.BindingID]
	delete(manager.controls, created.BindingID) // Simulate process death without its old monitor racing restart.
	manager.mu.Unlock()
	if owned == nil {
		t.Fatal("exact controller was not retained by manager")
	}
	if err := owned.controller.Close(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewNativeManager(state, manager.config, manager.runtime)
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetControlOwnerClient(manager.owners)
	restarted.SetPauseFenceClient(fences)
	if err = restarted.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	afterRestart, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || afterRestart.PauseState != "error" || afterRestart.ControllerState != "unknown" ||
		afterRestart.AttachmentState != "unknown" || fences.fence.State != "fenced" {
		t.Fatalf("restart did not invalidate held control: %+v fence=%+v err=%v", afterRestart, fences.fence, err)
	}
}

func TestDelayedReleaseCannotUnfenceRecoveredResume(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{delayReleaseEffect: true}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("delayed-release-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("delayed-release-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v err=%v", paused, err)
	}
	acquire := MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("delayed-release-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: paused.Revision}}
	outcome := manager.Mutate(authorizedContext(), acquire)
	if outcome.Terminal != "outcome_unknown" || fences.fence.State != "fenced" || fences.delayedToken != paused.PauseToken {
		t.Fatalf("delayed release incorrectly settled: outcome=%+v fence=%+v", outcome, fences.fence)
	}
	still, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || still.PauseState != "resuming" {
		t.Fatalf("old-fence GET terminalized worker early: %+v err=%v", still, err)
	}
	fences.noRecoverEffect = true
	manager.reconcilePauses(authorizedContext())
	still, err = state.Get(authorizedContext(), created.BindingID)
	if err != nil || still.PauseState != "resuming" || fences.fence.OperationToken != paused.PauseToken {
		t.Fatalf("unconfirmed recovery treated old fence as barrier: %+v fence=%+v err=%v", still, fences.fence, err)
	}
	fences.noRecoverEffect = false
	manager.reconcilePauses(authorizedContext())
	recovered, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || recovered.PauseState != "error" || recovered.PauseFenceRevision != paused.PauseFenceRevision+1 ||
		recovered.PauseToken != store.ResumeRecoveryToken(acquire.CommandID) || fences.recoverCalls != 2 ||
		fences.fence.State != "fenced" || fences.commitDelayedRelease() {
		t.Fatalf("delayed release bypassed recovery barrier: binding=%+v fence=%+v err=%v", recovered, fences.fence, err)
	}
	journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("delayed release changed original receipt: %+v err=%v", journal, err)
	}
}

func TestPauseReceiptWaitsForCoreFenceAndBusyTaskFinishesLater(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	fences := &fakePauseFence{lostFenceResponse: true, lostReleaseResponse: true}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("pause-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	waitForCodexObserver(t, runtime.controllers[0])
	runtime.controllers[0].mu.Lock()
	runtime.controllers[0].readStatus = "active"
	runtime.controllers[0].mu.Unlock()
	request := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}
	pausing := successfulProjection(t, manager.Mutate(authorizedContext(), request))
	if pausing.PauseState != "pausing" || pausing.ControllerState != "ready" || fences.fence.State != "fenced" || fences.fenceCalls != 1 ||
		runtime.controllers[0].closed != 0 {
		t.Fatalf("prompt receipt=%+v fence=%+v closed=%d", pausing, fences.fence, runtime.controllers[0].closed)
	}
	manager.reconcilePauses(authorizedContext())
	still, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || still.PauseState != "pausing" || runtime.controllers[0].closed != 0 {
		t.Fatalf("active task stopped: %+v err=%v", still, err)
	}
	runtime.controllers[0].mu.Lock()
	runtime.controllers[0].readStatus = "idle"
	runtime.controllers[0].mu.Unlock()
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" || paused.ControllerState != "none" || runtime.controllers[0].closed != 1 ||
		fences.fence.State != "fenced" {
		t.Fatalf("background release=%+v fence=%+v err=%v", paused, fences.fence, err)
	}
	acquire := MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-resume"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: paused.Revision}}
	ready := successfulProjection(t, manager.Mutate(authorizedContext(), acquire))
	if ready.PauseState != "none" || ready.ControllerState != "ready" || fences.fence.State != "released" || fences.releaseCalls != 1 ||
		ready.NativeConversationID == nil || *ready.NativeConversationID != *created.NativeConversationID {
		t.Fatalf("exact resume=%+v fence=%+v releases=%d", ready, fences.fence, fences.releaseCalls)
	}
}

func TestPauseUnconfirmedFenceHasNoSuccessReceiptAndReconciles(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{noFenceEffect: true}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("pause-unknown-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	request := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-unknown"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}
	outcome := manager.Mutate(authorizedContext(), request)
	if outcome.Terminal != "outcome_unknown" || outcome.Result != nil {
		t.Fatalf("unconfirmed pause receipt=%+v", outcome)
	}
	intent, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || intent.PauseState != "fencing" || fences.fence.State != "released" {
		t.Fatalf("intent=%+v fence=%+v err=%v", intent, fences.fence, err)
	}
	fences.noFenceEffect = false
	manager.reconcilePauses(authorizedContext())
	confirmed, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || confirmed.PauseState != "pausing" || fences.fence.State != "fenced" {
		t.Fatalf("reconciled fence=%+v fence=%+v err=%v", confirmed, fences.fence, err)
	}
	journal, _, err := state.Journal(authorizedContext(), request.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("uncertain command rewritten as success: %+v %v", journal, err)
	}
}

func TestPausedAcquireBusyPreservesFenceAndNativeIdentity(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("pause-busy-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	request := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-busy"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}
	successfulProjection(t, manager.Mutate(authorizedContext(), request))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v %v", paused, err)
	}
	runtime.controllers = append(runtime.controllers, &fakeNativeController{resumeErr: &codex.ControllerError{
		Kind: codex.ErrorBusy, Method: "thread/resume", Message: "pinned thread has an active writer", DefiniteNoEffect: true,
	}})
	acquire := MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-busy-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: paused.Revision}}
	outcome := manager.Mutate(authorizedContext(), acquire)
	if outcome.Terminal != "failed" || outcome.Code != "busy" {
		t.Fatalf("busy acquire=%+v", outcome)
	}
	still, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || still.PauseState != "paused" || still.NativeLocator != *created.NativeConversationID || fences.fence.State != "fenced" || fences.releaseCalls != 0 {
		t.Fatalf("failed acquire changed paused worker: %+v fence=%+v err=%v", still, fences.fence, err)
	}
}

func TestPauseCrashBeforeAndAfterFenceNeverClaimsTaskCompleted(t *testing.T) {
	for _, afterFence := range []bool{false, true} {
		name := "before-fence"
		if afterFence {
			name = "after-fence"
		}
		t.Run(name, func(t *testing.T) {
			manager, state, runtime := nativeManagerFixture(t)
			fences := &fakePauseFence{}
			manager.SetPauseFenceClient(fences)
			created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("pause-crash-spawn"),
				Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
			}))
			request := store.MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-crash"), Operation: "controller.pause", BindingID: created.BindingID, ExpectedRevision: created.Revision}
			if afterFence {
				outcome := manager.Mutate(authorizedContext(), MutationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: request.Operation,
					Input: operations.MutationInput{BindingID: request.BindingID, ExpectedRevision: request.ExpectedRevision}})
				successfulProjection(t, outcome)
			} else {
				if _, _, _, err := state.ReservePause(authorizedContext(), request); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate manager process loss without an old monitor claiming
			// the controller exited after a completed native task.
			manager.mu.Lock()
			delete(manager.controls, created.BindingID)
			manager.mu.Unlock()
			_ = runtime.controllers[0].Close(authorizedContext())
			restarted, err := NewNativeManager(state, manager.config, runtime)
			if err != nil {
				t.Fatal(err)
			}
			restarted.SetControlOwnerClient(manager.owners)
			restarted.SetPauseFenceClient(fences)
			if err = restarted.ReconcileRestart(authorizedContext()); err != nil {
				t.Fatal(err)
			}
			if !afterFence {
				restarted.reconcilePauses(authorizedContext())
				restarted.reconcilePauses(authorizedContext())
			}
			binding, err := state.Get(authorizedContext(), created.BindingID)
			if err != nil || binding.PauseState != "error" || binding.ControllerState != "unknown" ||
				binding.TurnState != "unknown" || fences.fence.State != "fenced" {
				t.Fatalf("recovered pause=%+v fence=%+v err=%v", binding, fences.fence, err)
			}
		})
	}
}

func TestPreparedResumeReplayAndRestartCannotPublishUnfencedSuccess(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "same-process-replay"
		if restart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			manager, state, _ := nativeManagerFixture(t)
			fences := &fakePauseFence{}
			manager.SetPauseFenceClient(fences)
			created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("prepared-resume-spawn"),
				Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
			}))
			pause := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("prepared-resume-pause"), Operation: "controller.pause",
				Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}
			successfulProjection(t, manager.Mutate(authorizedContext(), pause))
			manager.reconcilePauses(authorizedContext())
			paused, err := state.Get(authorizedContext(), created.BindingID)
			if err != nil || paused.PauseState != "paused" {
				t.Fatalf("paused=%+v %v", paused, err)
			}
			acquire := store.MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("prepared-resume-acquire"), Operation: "controller.acquire", BindingID: created.BindingID, ExpectedRevision: paused.Revision}
			if _, _, _, err = state.Reserve(authorizedContext(), acquire); err != nil {
				t.Fatal(err)
			}
			if _, err = state.Complete(authorizedContext(), acquire.CommandID, "succeeded", store.Patch{}); err != nil {
				t.Fatal(err)
			}
			journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
			if err != nil || journal.Terminal != "" || journal.Phase != "resume_attached" || journal.ReportPending {
				t.Fatalf("prepared journal leaked success: %+v %v", journal, err)
			}
			if restart {
				restarted, newErr := NewNativeManager(state, manager.config, manager.runtime)
				if newErr != nil {
					t.Fatal(newErr)
				}
				restarted.SetControlOwnerClient(manager.owners)
				restarted.SetPauseFenceClient(fences)
				if err = restarted.ReconcileRestart(authorizedContext()); err != nil {
					t.Fatal(err)
				}
			} else {
				outcome := manager.Mutate(authorizedContext(), MutationRequest{CommandID: acquire.CommandID, InputDigest: acquire.InputDigest, Operation: acquire.Operation,
					Input: operations.MutationInput{BindingID: acquire.BindingID, ExpectedRevision: acquire.ExpectedRevision}})
				if outcome.Terminal != "outcome_unknown" || outcome.Result != nil {
					t.Fatalf("prepared replay=%+v", outcome)
				}
			}
			journal, _, err = state.Journal(authorizedContext(), acquire.CommandID)
			if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending || fences.fence.State != "fenced" ||
				fences.fence.OperationToken != store.ResumeRecoveryToken(acquire.CommandID) || fences.recoverCalls != 1 || fences.releaseCalls != 0 {
				t.Fatalf("prepared resume became success: journal=%+v fence=%+v err=%v", journal, fences.fence, err)
			}
		})
	}
}

func TestPreparedResumeCrashAfterCoreReleaseRefencesBeforeUncertainty(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("release-window-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("release-window-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v err=%v", paused, err)
	}
	acquire := store.MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("release-window-acquire"), Operation: "controller.acquire", BindingID: created.BindingID, ExpectedRevision: paused.Revision}
	if _, _, _, err := state.Reserve(authorizedContext(), acquire); err != nil {
		t.Fatal(err)
	}
	prepared, err := state.Complete(authorizedContext(), acquire.CommandID, "succeeded", store.Patch{})
	if err != nil || prepared.PauseState != "resuming" {
		t.Fatalf("prepared=%+v err=%v", prepared, err)
	}
	if err := manager.reconcilePreparedResume(authorizedContext(), prepared, acquire.CommandID); err == nil || fences.recoverCalls != 0 {
		t.Fatalf("recovery dispatched before durable unknown decision: err=%v calls=%d", err, fences.recoverCalls)
	}
	if _, err := fences.ReleaseDeliveries(authorizedContext(), prepared.MemberID, prepared.PauseFenceRevision, prepared.PauseToken); err != nil {
		t.Fatal(err)
	}
	// One send was admitted after release but before the manager's local
	// finalize. It has not started; recovery must cancel it while re-fencing.
	fences.pending = 1
	fences.lostRecoverResponse = true // Recovery barrier commits, but its response is lost.
	restarted, err := NewNativeManager(state, manager.config, manager.runtime)
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetControlOwnerClient(manager.owners)
	restarted.SetPauseFenceClient(fences)
	if err = restarted.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	recovered, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || recovered.PauseState != "error" || recovered.ControllerState != "unknown" ||
		recovered.PauseToken != store.ResumeRecoveryToken(acquire.CommandID) || recovered.PauseFenceRevision != prepared.PauseFenceRevision+2 ||
		fences.fence.State != "fenced" || fences.fence.OperationToken != recovered.PauseToken || fences.pending != 0 || fences.fenceCalls != 1 || fences.recoverCalls != 1 {
		t.Fatalf("unsafe release recovery: binding=%+v fence=%+v pending=%d fenceCalls=%d recoverCalls=%d err=%v", recovered, fences.fence, fences.pending, fences.fenceCalls, fences.recoverCalls, err)
	}
	journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("release-window journal=%+v err=%v", journal, err)
	}
}

func TestPreparedResumeCrashAfterRecoveryBarrierBeforeLocalWrite(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("barrier-window-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("barrier-window-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v err=%v", paused, err)
	}
	acquire := store.MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("barrier-window-acquire"), Operation: "controller.acquire", BindingID: created.BindingID, ExpectedRevision: paused.Revision}
	if _, _, _, err := state.Reserve(authorizedContext(), acquire); err != nil {
		t.Fatal(err)
	}
	prepared, err := state.Complete(authorizedContext(), acquire.CommandID, "succeeded", store.Patch{})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MarkResumeCommandUnknown(authorizedContext(), acquire.CommandID, "manager_restarted", "exact controller lost before finalize"); err != nil {
		t.Fatal(err)
	}
	// Core commits the barrier, then this manager disappears before its local
	// MarkResumeRecovered write. Restart must replay the deterministic token.
	token := store.ResumeRecoveryToken(acquire.CommandID)
	barrier, err := fences.RecoverDeliveries(authorizedContext(), prepared.MemberID, prepared.PauseFenceRevision, prepared.PauseToken, token)
	if err != nil || barrier.State != "fenced" || barrier.OperationToken != token || barrier.Revision != prepared.PauseFenceRevision+1 {
		t.Fatalf("pre-crash barrier=%+v err=%v", barrier, err)
	}
	restarted, err := NewNativeManager(state, manager.config, manager.runtime)
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetControlOwnerClient(manager.owners)
	restarted.SetPauseFenceClient(fences)
	if err = restarted.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	recovered, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || recovered.PauseState != "error" || recovered.PauseFenceRevision != barrier.Revision ||
		recovered.PauseToken != token || fences.fence != barrier || fences.recoverCalls != 2 {
		t.Fatalf("barrier replay changed core or lost recovery: binding=%+v fence=%+v barrier=%+v calls=%d err=%v", recovered, fences.fence, barrier, fences.recoverCalls, err)
	}
	journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" || journal.ReportPending {
		t.Fatalf("barrier replay produced late success: %+v err=%v", journal, err)
	}
}

func TestRestartKeepsManagerRunningWhileResumeBarrierIsTemporarilyUnavailable(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("restart-retry-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-retry-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause=%+v err=%v", paused, err)
	}
	acquire := store.MutationRequest{CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-retry-acquire"), Operation: "controller.acquire", BindingID: created.BindingID, ExpectedRevision: paused.Revision}
	if _, _, _, err := state.Reserve(authorizedContext(), acquire); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(authorizedContext(), acquire.CommandID, "succeeded", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	fences.noRecoverEffect = true
	restarted, err := NewNativeManager(state, manager.config, manager.runtime)
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetControlOwnerClient(manager.owners)
	restarted.SetPauseFenceClient(fences)
	if err := restarted.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatalf("transient core failure stopped the whole manager: %v", err)
	}
	intermediate, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || intermediate.PauseState != "resuming" || fences.fence.OperationToken != intermediate.PauseToken {
		t.Fatalf("uncertain resume was not retained: binding=%+v fence=%+v err=%v", intermediate, fences.fence, err)
	}
	journal, _, err := state.Journal(authorizedContext(), acquire.CommandID)
	if err != nil || journal.Terminal != "outcome_unknown" {
		t.Fatalf("resume receipt was not settled: journal=%+v err=%v", journal, err)
	}
	fences.noRecoverEffect = false
	restarted.reconcilePauses(authorizedContext())
	recovered, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || recovered.PauseState != "error" || fences.fence.OperationToken != store.ResumeRecoveryToken(acquire.CommandID) {
		t.Fatalf("background retry did not restore the fence: binding=%+v fence=%+v err=%v", recovered, fences.fence, err)
	}
}

// failedTurnBinding spawns a Codex worker, runs a turn that fails (native systemError) and waits until the manager has
// cached the binding's turn state as unknown.
func failedTurnBinding(t *testing.T) (*NativeManager, *store.Store, *fakeNativeController, store.Binding, *fakePauseFence) {
	t.Helper()
	manager, state, runtime := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("pause-failed-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.mu.Lock()
	controller.readStatus = "active"
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > created.Revision && binding.TurnState == "working"
	})
	controller.mu.Lock()
	controller.readStatus = "systemError"
	controller.mu.Unlock()
	controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "failed"}})
	failed := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > working.Revision && binding.TurnState == "unknown"
	})
	if failed.ControllerState != "ready" || failed.BindingState != "managed" {
		t.Fatalf("a failed turn left the binding %+v", failed)
	}
	return manager, state, controller, failed, fences
}

// C-22: a worker whose last turn failed has its turn state cached as unknown. Pause admits it (the controller is ready),
// fences delivery, and its exact native read then completes Pause for systemError.
func TestPauseCompletesForAFailedThread(t *testing.T) {
	manager, state, _, failed, fences := failedTurnBinding(t)
	request := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-failed"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: failed.ID, ExpectedRevision: failed.Revision}}
	successfulProjection(t, manager.Mutate(authorizedContext(), request))
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), failed.ID)
	if err != nil || paused.PauseState != "paused" || fences.fence.State != "fenced" {
		t.Fatalf("a failed thread kept Pause from completing: %+v fence=%+v err=%v", paused, fences.fence, err)
	}
}

// After admission from cached unknown, delivery is fenced before native state is acted on: an unreadable state stays
// fenced and pausing, an active turn waits, and only then does systemError complete Pause.
func TestPauseFromUnknownStaysFencedAndPausingUntilTheExactReadCompletes(t *testing.T) {
	manager, state, controller, failed, fences := failedTurnBinding(t)
	controller.mu.Lock()
	controller.readErr = errors.New("fixture read unavailable")
	controller.mu.Unlock()
	request := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("pause-unreadable"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: failed.ID, ExpectedRevision: failed.Revision}}
	pausing := successfulProjection(t, manager.Mutate(authorizedContext(), request))
	if pausing.PauseState != "pausing" || fences.fence.State != "fenced" {
		t.Fatalf("admission from unknown: %+v fence=%+v", pausing, fences.fence)
	}
	manager.reconcilePauses(authorizedContext())
	still, err := state.Get(authorizedContext(), failed.ID)
	if err != nil || still.PauseState != "pausing" || still.ControllerState != "ready" || fences.fence.State != "fenced" || controller.closed != 0 {
		t.Fatalf("an unreadable state completed or released: %+v fence=%+v closed=%d err=%v", still, fences.fence, controller.closed, err)
	}
	controller.mu.Lock()
	controller.readErr, controller.readStatus = nil, "active"
	controller.mu.Unlock()
	manager.reconcilePauses(authorizedContext())
	waiting, err := state.Get(authorizedContext(), failed.ID)
	if err != nil || waiting.PauseState != "pausing" || controller.closed != 0 {
		t.Fatalf("an active turn did not wait: %+v closed=%d err=%v", waiting, controller.closed, err)
	}
	controller.mu.Lock()
	controller.readStatus = "systemError"
	controller.mu.Unlock()
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), failed.ID)
	if err != nil || paused.PauseState != "paused" || fences.fence.State != "fenced" {
		t.Fatalf("systemError did not complete Pause: %+v err=%v", paused, err)
	}
}
