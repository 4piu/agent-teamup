package manager

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestPauseControlLocksArePerBindingAndCancelledWaitersAreRemoved(t *testing.T) {
	manager := &NativeManager{}
	unlockA, err := manager.lockPauseAction(context.Background(), "worker-A")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	blocked := make(chan error, 1)
	go func() {
		unlock, err := manager.lockPauseAction(ctx, "worker-A")
		if unlock != nil {
			unlock()
		}
		blocked <- err
	}()
	otherCtx, cancelOther := context.WithTimeout(context.Background(), time.Second)
	defer cancelOther()
	unlockB, err := manager.lockPauseAction(otherCtx, "worker-B")
	if err != nil {
		unlockA()
		t.Fatalf("other binding blocked: %v", err)
	}
	unlockB()
	if err := <-blocked; !errors.Is(err, context.DeadlineExceeded) {
		unlockA()
		t.Fatalf("same-binding waiter=%v", err)
	}
	manager.mu.Lock()
	remaining := len(manager.pauseActions)
	manager.mu.Unlock()
	if remaining != 1 {
		unlockA()
		t.Fatalf("cancelled waiter leaked: entries=%d", remaining)
	}
	unlockA()
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if len(manager.pauseActions) != 0 {
		t.Fatalf("idle locks retained: %v", manager.pauseActions)
	}
}

func TestBackgroundPauseReleasesOtherBindingAndJoinsCancelledLockWaiter(t *testing.T) {
	manager, state, _, _, pausingA := pausingCodexTask(t)
	runtime := manager.runtime.(*fakeRuntime)
	runtime.controllers = append(runtime.controllers, &fakeNativeController{threadID: nativeThread2})
	runtime.member = nativeMember2
	createdB := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: "cmd_9123456789abcdefghjkmnpqrs", InputDigest: testDigest("second-pause-worker"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	waitForCodexObserver(t, runtime.controllers[1])
	manager.SetPauseFenceClient(&fakePauseFence{})
	successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_a123456789abcdefghjkmnpqrs", InputDigest: testDigest("second-worker-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: createdB.BindingID, ExpectedRevision: createdB.Revision},
	}))
	unlockA, err := manager.lockPauseAction(context.Background(), pausingA.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockA()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { manager.RunPauseReconciler(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitForStoredBinding(t, state, createdB.BindingID, func(binding store.Binding) bool { return binding.PauseState == "paused" })
	currentA, err := state.Get(context.Background(), pausingA.BindingID)
	if err != nil || currentA.PauseState != "pausing" {
		t.Fatalf("blocked worker changed: %+v %v", currentA, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Pause reconciler failed to join cancelled waiter")
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if len(manager.pauseInFlight) != 0 {
		t.Fatalf("Pause jobs leaked: %v", manager.pauseInFlight)
	}
}

func TestCompetingStopRequestsHaveOneNativeEffect(t *testing.T) {
	manager, _, controller, _, pausing := pausingCodexTask(t)
	started, release := make(chan struct{}), make(chan struct{})
	controller.mu.Lock()
	controller.interruptStarted, controller.interruptRelease = started, release
	controller.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	firstDone, secondDone := make(chan service.Outcome, 1), make(chan service.Outcome, 1)
	go func() { firstDone <- manager.Mutate(ctx, stopRequest(pausing)) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first interrupt did not start")
	}
	second := stopRequest(pausing)
	second.CommandID = "cmd_b123456789abcdefghjkmnpqrs"
	second.InputDigest = testDigest("competing-stop")
	go func() { secondDone <- manager.Mutate(ctx, second) }()
	close(release)
	first, other := <-firstDone, <-secondDone
	if first.Terminal != "succeeded" || other.Terminal != "failed" || other.Code != "revision_conflict" {
		t.Fatalf("competing outcomes: %+v %+v", first, other)
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if controller.interruptCalls != 1 {
		t.Fatalf("native interrupts=%d", controller.interruptCalls)
	}
}

func TestCompletedResumeReturnsOriginalReceiptAfterLiveBindingChanges(t *testing.T) {
	manager, state, _, _, pausing := pausingCodexTask(t)
	successfulProjection(t, manager.Mutate(context.Background(), stopRequest(pausing)))
	manager.reconcilePauses(context.Background())
	paused, err := state.Get(context.Background(), pausing.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	request := MutationRequest{CommandID: "cmd_d123456789abcdefghjkmnpqrs", InputDigest: testDigest("resume-receipt"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: paused.ID, ExpectedRevision: paused.Revision}}
	original := successfulProjection(t, manager.Mutate(context.Background(), request))
	runtime := manager.runtime.(*fakeRuntime)
	waitForCodexObserver(t, runtime.controllers[1])
	current, err := state.Get(context.Background(), paused.ID)
	if err != nil {
		t.Fatal(err)
	}
	model, observedAt := "changed-after-resume", "2026-10-03T21:00:00Z"
	if _, err = state.ReconcileLiveObservation(context.Background(), current.ID, current.Revision, "working", &store.Settings{Model: &model, ObservedAt: &observedAt}); err != nil {
		t.Fatal(err)
	}
	repeated := successfulProjection(t, manager.finishPausedAcquire(context.Background(), request.CommandID, paused.ID))
	if !reflect.DeepEqual(original, repeated) {
		t.Fatalf("completed resume changed its receipt: original=%+v repeated=%+v", original, repeated)
	}
}

func TestStopTaskProgressesWhileUnrelatedPauseControlIsHeld(t *testing.T) {
	manager, _, controller, _, pausing := pausingCodexTask(t)
	unlockOther, err := manager.lockPauseAction(context.Background(), "another-worker")
	if err != nil {
		t.Fatal(err)
	}
	defer unlockOther()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := manager.Mutate(ctx, stopRequest(pausing))
	if result.Terminal != "succeeded" || controller.interruptCalls != 1 {
		t.Fatalf("unrelated pause blocked exact Stop: result=%+v calls=%d", result, controller.interruptCalls)
	}
}
