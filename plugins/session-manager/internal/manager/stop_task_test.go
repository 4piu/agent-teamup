package manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const stopCommand = "cmd_8123456789abcdefghjkmnpqrs"
const otherTurn = "00000000-0000-7000-8000-000000000005"

func pausingCodexTask(t *testing.T) (*NativeManager, *store.Store, *fakeNativeController, *fakePauseFence, store.PublicBinding) {
	t.Helper()
	manager, state, runtime := nativeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("stop-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.mu.Lock()
	controller.readStatus = "active"
	controller.readTurns = []codex.Turn{{ID: nativeTurn, Status: "inProgress"}}
	controller.mu.Unlock()
	pausing := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("stop-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	if pausing.PauseState != "pausing" || fences.fence.State != "fenced" {
		t.Fatalf("pause=%+v fence=%+v", pausing, fences.fence)
	}
	return manager, state, controller, fences, pausing
}

func stopRequest(binding store.PublicBinding) MutationRequest {
	return MutationRequest{CommandID: stopCommand, InputDigest: testDigest("stop-command"), Operation: "controller.stop-task",
		Input: operations.MutationInput{BindingID: binding.BindingID, ExpectedRevision: binding.Revision}}
}

func TestStopTaskSucceedsOnlyForExactInterruptedTurnAndReplaysAfterPauseRelease(t *testing.T) {
	manager, state, controller, fences, pausing := pausingCodexTask(t)
	request := stopRequest(pausing)
	result := successfulProjection(t, manager.Mutate(context.Background(), request))
	if result.PauseState != "pausing" || result.Revision != pausing.Revision+2 || result.TurnState != "unknown" ||
		controller.interruptCalls != 1 || controller.interruptThread != nativeThread || controller.interruptTurn != nativeTurn ||
		fences.fence.State != "fenced" || controller.closed != 0 {
		t.Fatalf("result=%+v controller=%+v fence=%+v", result, controller, fences.fence)
	}
	journal, found, err := state.Journal(context.Background(), stopCommand)
	if err != nil || !found || journal.CorrelationKey != nativeTurn || journal.Terminal != "succeeded" || !journal.ReportPending {
		t.Fatalf("journal=%+v found=%t err=%v", journal, found, err)
	}
	manager.reconcilePauses(context.Background())
	paused, err := state.Get(context.Background(), pausing.BindingID)
	if err != nil || paused.PauseState != "paused" || controller.closed != 1 || fences.fence.State != "fenced" {
		t.Fatalf("release=%+v err=%v closed=%d fence=%+v", paused, err, controller.closed, fences.fence)
	}
	replay := successfulProjection(t, manager.Mutate(context.Background(), request))
	if replay.Revision != result.Revision || replay.PauseState != "pausing" || controller.interruptCalls != 1 {
		t.Fatalf("replay=%+v calls=%d", replay, controller.interruptCalls)
	}
}

func TestStopTaskRejectsAmbiguousTargetAndUncertainTerminal(t *testing.T) {
	tests := []struct {
		name                   string
		prepare                func(*fakeNativeController)
		wantTerminal, wantCode string
		wantCalls              int
	}{
		{"no active turn", func(c *fakeNativeController) { c.readStatus = "idle" }, "failed", "turn_active", 0},
		{"two active turns", func(c *fakeNativeController) {
			c.readTurns = []codex.Turn{{ID: nativeTurn, Status: "inProgress"}, {ID: otherTurn, Status: "inProgress"}}
		}, "failed", "state_unknown", 0},
		{"wrong terminal", func(c *fakeNativeController) {
			c.interruptReceipt = &codex.InterruptReceipt{ThreadID: nativeThread, TurnID: otherTurn, Status: "interrupted"}
		}, "outcome_unknown", "state_unknown", 1},
		{"lost response", func(c *fakeNativeController) {
			c.interruptErr = &codex.ControllerError{Kind: codex.ErrorTransport, Method: "turn/interrupt", OutcomeUnknown: true}
		}, "outcome_unknown", "state_unknown", 1},
		{"native mismatch", func(c *fakeNativeController) {
			c.interruptErr = &codex.ControllerError{Kind: codex.ErrorRPC, Method: "turn/interrupt", DefiniteNoEffect: true}
		}, "failed", "turn_active", 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager, state, controller, fences, pausing := pausingCodexTask(t)
			controller.mu.Lock()
			test.prepare(controller)
			controller.mu.Unlock()
			request := stopRequest(pausing)
			outcome := manager.Mutate(context.Background(), request)
			if outcome.Terminal != test.wantTerminal || outcome.Code != test.wantCode || outcome.Result != nil || controller.interruptCalls != test.wantCalls || fences.fence.State != "fenced" {
				t.Fatalf("outcome=%+v calls=%d fence=%+v", outcome, controller.interruptCalls, fences.fence)
			}
			replay := manager.Mutate(context.Background(), request)
			if replay.Terminal != outcome.Terminal || replay.Code != outcome.Code || controller.interruptCalls != test.wantCalls {
				t.Fatalf("replay=%+v calls=%d", replay, controller.interruptCalls)
			}
			journal, _, err := state.Journal(context.Background(), request.CommandID)
			if err != nil || journal.Terminal != test.wantTerminal || journal.ReportPending != (test.wantTerminal == "failed") {
				t.Fatalf("journal=%+v err=%v", journal, err)
			}
		})
	}
}

func TestStopTaskDoesNotRepeatAnUnknownInterruptInSamePause(t *testing.T) {
	manager, state, controller, _, pausing := pausingCodexTask(t)
	controller.mu.Lock()
	controller.interruptErr = &codex.ControllerError{Kind: codex.ErrorTransport, Method: "turn/interrupt", OutcomeUnknown: true}
	controller.mu.Unlock()
	first := manager.Mutate(context.Background(), stopRequest(pausing))
	if first.Terminal != "outcome_unknown" || controller.interruptCalls != 1 {
		t.Fatalf("first stop=%+v calls=%d", first, controller.interruptCalls)
	}
	controller.mu.Lock()
	controller.interruptErr = nil
	controller.mu.Unlock()
	second := stopRequest(pausing)
	second.CommandID = "cmd_9123456789abcdefghjkmnpqrs"
	second.InputDigest = testDigest("second-stop-after-unknown")
	current, err := state.Get(context.Background(), pausing.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	second.Input.ExpectedRevision = current.Revision
	outcome := manager.Mutate(context.Background(), second)
	if outcome.Terminal != "failed" || outcome.Code != "state_unknown" || controller.interruptCalls != 1 {
		t.Fatalf("second stop=%+v calls=%d", outcome, controller.interruptCalls)
	}
	if _, found, err := state.Journal(context.Background(), second.CommandID); err != nil || found {
		t.Fatalf("duplicate stop was journaled: found=%t err=%v", found, err)
	}
}

func TestStopTaskRequiresMatchingFenceAndCurrentRevisionBeforeNativeEffect(t *testing.T) {
	manager, state, controller, fences, pausing := pausingCodexTask(t)
	stale := stopRequest(pausing)
	stale.Input.ExpectedRevision--
	outcome := manager.Mutate(context.Background(), stale)
	if outcome.Terminal != "failed" || outcome.Code != "revision_conflict" || controller.interruptCalls != 0 {
		t.Fatalf("stale stop=%+v calls=%d", outcome, controller.interruptCalls)
	}
	if _, found, err := state.Journal(context.Background(), stopCommand); err != nil || found {
		t.Fatalf("stale command journaled: found=%t err=%v", found, err)
	}
	fences.fence.OperationToken = "other-fence"
	outcome = manager.Mutate(context.Background(), stopRequest(pausing))
	if outcome.Terminal != "failed" || outcome.Code != "state_unknown" || controller.interruptCalls != 0 {
		t.Fatalf("wrong fence stop=%+v calls=%d", outcome, controller.interruptCalls)
	}
	binding, err := state.Get(context.Background(), pausing.BindingID)
	if err != nil || binding.PauseState != "pausing" || binding.ActiveCommandID != "" {
		t.Fatalf("wrong fence changed Pause: binding=%+v err=%v", binding, err)
	}
}

func TestStopTaskSerializesPauseReleaseUntilExactTerminal(t *testing.T) {
	manager, state, controller, fences, pausing := pausingCodexTask(t)
	started := make(chan struct{})
	release := make(chan struct{})
	controller.mu.Lock()
	controller.interruptStarted = started
	controller.interruptRelease = release
	controller.mu.Unlock()
	stopDone := make(chan service.Outcome, 1)
	go func() { stopDone <- manager.Mutate(context.Background(), stopRequest(pausing)) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("interrupt did not start")
	}
	pauseDone := make(chan struct{})
	go func() { manager.reconcilePauses(context.Background()); close(pauseDone) }()
	select {
	case <-pauseDone:
		t.Fatal("Pause released while exact interrupt was pending")
	case <-time.After(30 * time.Millisecond):
	}
	if controller.closed != 0 || fences.fence.State != "fenced" {
		t.Fatal("controller or fence changed during interrupt")
	}
	close(release)
	select {
	case outcome := <-stopDone:
		if outcome.Terminal != "succeeded" {
			t.Fatalf("stop=%+v", outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not finish")
	}
	select {
	case <-pauseDone:
	case <-time.After(2 * time.Second):
		t.Fatal("pause did not finish")
	}
	binding, err := state.Get(context.Background(), pausing.BindingID)
	if err != nil || binding.PauseState != "paused" || controller.closed != 1 || fences.fence.State != "fenced" {
		t.Fatalf("binding=%+v err=%v closed=%d", binding, err, controller.closed)
	}
}

func TestStopTaskRestartDoesNotRetrySubmittedInterrupt(t *testing.T) {
	for _, submitted := range []bool{false, true} {
		name := "before-submit"
		if submitted {
			name = "after-submit"
		}
		t.Run(name, func(t *testing.T) {
			manager, state, controller, fences, pausing := pausingCodexTask(t)
			request := stopRequest(pausing)
			_, _, _, err := state.ReserveStopTask(context.Background(), store.MutationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID, Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision})
			if err != nil {
				t.Fatal(err)
			}
			if submitted {
				if err := state.PinStopTask(context.Background(), request.CommandID, nativeTurn); err != nil {
					t.Fatal(err)
				}
				if err := state.MarkStopTaskSubmitted(context.Background(), request.CommandID); err != nil {
					t.Fatal(err)
				}
			}
			if err := manager.CloseOwned(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if err := manager.ReconcileRestart(context.Background()); err != nil {
				t.Fatal(err)
			}
			journal, _, err := state.Journal(context.Background(), request.CommandID)
			want := "failed"
			if submitted {
				want = "outcome_unknown"
			}
			if err != nil || journal.Terminal != want || controller.interruptCalls != 0 || fences.fence.State != "fenced" {
				t.Fatalf("journal=%+v err=%v calls=%d fence=%+v", journal, err, controller.interruptCalls, fences.fence)
			}
		})
	}
}
