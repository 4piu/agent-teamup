package manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// crashedClaudeWorker spawns a Claude worker through a gate on a fake clock, crashes it, and returns it offline and idle.
func crashedClaudeWorker(t *testing.T) (*NativeManager, *store.Store, *fakeClaudeRuntime, *fakeLaunchClock, store.Binding) {
	t.Helper()
	manager, state, runtime := claudeManagerFixture(t)
	clock := newFakeLaunchClock()
	manager.launchGate = newLaunchGate(3*time.Second, clock)
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-gap"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
	}))
	runtime.launches[0].crash()
	deadline := time.Now().Add(2 * time.Second)
	for {
		current, err := state.Get(authorizedContext(), managed.BindingID)
		if err == nil && current.ControllerState == "none" {
			return manager, state, runtime, clock, current
		}
		if time.Now().After(deadline) {
			t.Fatalf("the crash was not reconciled: %+v %v", current, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func resumeAsync(ctx context.Context, manager *NativeManager, binding store.Binding, command string) <-chan service.Outcome {
	done := make(chan service.Outcome, 1)
	go func() {
		done <- manager.Mutate(ctx, MutationRequest{
			CommandID: command, InputDigest: testDigest(command), Operation: "controller.acquire",
			Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision},
		})
	}()
	return done
}

func waitForGate(t *testing.T, gate *launchGate, n int) {
	t.Helper()
	queued(t, gate, n)
}

// C-3, C-4 (Q3 a): a second Claude launch inside the gap waits at the gate with the worker untouched, and goes one gap
// after the first.
func TestClaudeResumeWaitsForTheGapBeforeReservingAnything(t *testing.T) {
	manager, state, runtime, clock, binding := crashedClaudeWorker(t)
	done := resumeAsync(authorizedContext(), manager, binding, "cmd_2123456789abcdefghjkmnpqrs")
	waitForGate(t, manager.launchGate, 1)
	current, err := state.Get(authorizedContext(), binding.ID)
	if err != nil || current.Revision != binding.Revision || current.ActiveCommandID != "" || current.ControllerState != "none" || runtime.launchedResume != 0 {
		t.Fatalf("while waiting: binding=%+v err=%v resumes=%d", current, err, runtime.launchedResume)
	}
	if _, found, _ := state.Journal(authorizedContext(), "cmd_2123456789abcdefghjkmnpqrs"); found {
		t.Fatal("a journal exists for a launch that has not reached its turn")
	}
	select {
	case outcome := <-done:
		t.Fatalf("resumed inside the gap: %+v", outcome)
	case <-time.After(30 * time.Millisecond):
	}
	clock.Advance(3 * time.Second)
	if outcome := <-done; outcome.Terminal != "succeeded" || runtime.launchedResume != 1 {
		t.Fatalf("outcome=%+v resumes=%d", outcome, runtime.launchedResume)
	}
	_ = manager.CloseOwned(authorizedContext())
}

// C-4: a launch cancelled while it waits leaves the worker exactly as it was (no journal, no reservation, no launch), uses
// no slot, and the next launch still goes one gap after the first.
func TestCancelledClaudeLaunchLeavesNothingBehindAndUsesNoSlot(t *testing.T) {
	manager, state, runtime, clock, binding := crashedClaudeWorker(t)
	ctx, cancel := context.WithCancel(authorizedContext())
	done := resumeAsync(ctx, manager, binding, "cmd_3123456789abcdefghjkmnpqrs")
	waitForGate(t, manager.launchGate, 1)
	cancel()
	if outcome := <-done; outcome.Terminal != "failed" || outcome.Code != "cancelled" {
		t.Fatalf("cancelled outcome = %+v", outcome)
	}
	current, err := state.Get(authorizedContext(), binding.ID)
	if err != nil || current.Revision != binding.Revision || current.ActiveCommandID != "" || runtime.launchedResume != 0 {
		t.Fatalf("after the cancel: binding=%+v err=%v resumes=%d", current, err, runtime.launchedResume)
	}
	if _, found, _ := state.Journal(authorizedContext(), "cmd_3123456789abcdefghjkmnpqrs"); found {
		t.Fatal("a cancelled wait left a journal")
	}
	retry := resumeAsync(authorizedContext(), manager, current, "cmd_4123456789abcdefghjkmnpqrs")
	waitForGate(t, manager.launchGate, 1)
	clock.Advance(3 * time.Second)
	if outcome := <-retry; outcome.Terminal != "succeeded" {
		t.Fatalf("the launch after a cancelled one = %+v", outcome)
	}
	_ = manager.CloseOwned(authorizedContext())
}

// C-3: the spawn path shares the gate: a second spawn inside the gap waits with nothing created, then goes one gap later.
func TestClaudeSpawnsShareTheLaunchGap(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	clock := newFakeLaunchClock()
	manager.launchGate = newLaunchGate(3*time.Second, clock)
	successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-gap-1"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
	}))
	second := make(chan service.Outcome, 1)
	go func() {
		second <- manager.Spawn(authorizedContext(), SpawnRequest{
			CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-gap-2"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
		})
	}()
	waitForGate(t, manager.launchGate, 1)
	if runtime.launchedNew != 1 {
		t.Fatalf("launches while waiting = %d", runtime.launchedNew)
	}
	if bindings, _, err := state.List(authorizedContext(), "", 10); err != nil || len(bindings) != 1 {
		t.Fatalf("a waiting spawn created a binding: %d %v", len(bindings), err)
	}
	clock.Advance(3 * time.Second)
	if outcome := <-second; outcome.Terminal != "succeeded" || runtime.launchedNew != 2 {
		t.Fatalf("second spawn = %+v launches=%d", outcome, runtime.launchedNew)
	}
	_ = manager.CloseOwned(authorizedContext())
}

// A launch that fails still counts: the next launch waits a full gap after the failed one started, as the launch it
// would have been is a try on the same account.
func TestFailedClaudeLaunchStillAdvancesTheGap(t *testing.T) {
	manager, state, runtime, clock, binding := crashedClaudeWorker(t)
	runtime.nextLaunchErr = errors.New("claude would not start")
	first := resumeAsync(authorizedContext(), manager, binding, "cmd_8123456789abcdefghjkmnpqrs")
	waitForGate(t, manager.launchGate, 1)
	clock.Advance(3 * time.Second) // the gap after the spawn
	if outcome := <-first; outcome.Terminal == "succeeded" || runtime.launchedResume != 1 {
		t.Fatalf("the failing launch = %+v resumes=%d", outcome, runtime.launchedResume)
	}
	current, err := state.Get(authorizedContext(), binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	second := resumeAsync(authorizedContext(), manager, current, "cmd_9123456789abcdefghjkmnpqrs")
	waitForGate(t, manager.launchGate, 1)
	clock.Advance(2 * time.Second)
	select {
	case outcome := <-second:
		t.Fatalf("the launch after a failed one did not wait the full gap: %+v", outcome)
	case <-time.After(50 * time.Millisecond):
	}
	clock.Advance(time.Second)
	select {
	case <-second: // The worker the failed launch left may not be launchable again; the point is only when it was let through.
	case <-time.After(2 * time.Second):
		t.Fatal("the launch a full gap after the failed one was never let through")
	}
	_ = manager.CloseOwned(authorizedContext())
}
