package manager

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestCopilotReleaseDrainTimeoutPreservesWorkingControllerAndExplicitRetry(t *testing.T) {
	manager, state, runtime := copilotManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("drain-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
	controller, bridge := runtime.controllers[0], runtime.bridges[0]
	drains := 0
	bridge.drainFn = func(ctx context.Context) error {
		drains++
		if drains == 1 {
			// A previously admitted execution starts after release's first idle
			// observation. Its lifetime outlasts this bounded release request.
			controller.active = true
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	outcome := manager.Mutate(ctx, MutationRequest{CommandID: "cmd_drain_timeout", InputDigest: testDigest("timeout"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}})
	cancel()
	if outcome.Terminal != "failed" || outcome.Code != "delivery_drain_incomplete" {
		t.Fatalf("outcome=%+v", outcome)
	}
	binding, err := state.Get(context.Background(), created.BindingID)
	if err != nil || binding.ControllerState != "ready" || binding.TurnState != "working" || binding.ControlOwner == nil || channelClosed(controller.Done()) || channelClosed(bridge.Done()) {
		t.Fatalf("failed release changed ownership/activity: binding=%+v err=%v", binding, err)
	}
	manager.mu.Lock()
	retained := manager.copilotControls[binding.ID]
	manager.mu.Unlock()
	if retained == nil || retained.controller != controller {
		t.Fatal("failed drain dropped retained controller")
	}
	busy := manager.Mutate(context.Background(), MutationRequest{CommandID: "cmd_still_busy", InputDigest: testDigest("still-busy"), Operation: "controller.release", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}})
	if busy.Terminal != "failed" || drains != 1 || channelClosed(controller.Done()) {
		t.Fatalf("busy retry=%+v drains=%d", busy, drains)
	}
	controller.active = false
	idleObserved := false
	controller.waitIdleFn = func(context.Context) error { idleObserved = true; return nil }
	bridge.onClose = func() {
		if drains != 2 || !idleObserved {
			t.Error("bridge teardown preceded complete drain/native idle")
		}
	}
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{CommandID: "cmd_drain_retry", InputDigest: testDigest("retry"), Operation: "controller.release", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
	if released.ControllerState != "none" || !channelClosed(controller.Done()) {
		t.Fatalf("released=%+v", released)
	}
	journal, found, err := state.Journal(context.Background(), "cmd_drain_retry")
	if err != nil || !found || journal.TargetRevision != binding.Revision {
		t.Fatalf("retry changed caller revision: %+v %v", journal, err)
	}
	original, _, err := state.Journal(context.Background(), "cmd_drain_timeout")
	if err != nil || original.Terminal != "failed" || original.FailureCode != "delivery_drain_incomplete" {
		t.Fatalf("old receipt changed=%+v %v", original, err)
	}
}

func TestOpenCodeReleaseDrainsBeforeIdleAndRetriesFailedDrain(t *testing.T) {
	for _, observedTurn := range []string{"idle", "working", "unknown"} {
		t.Run(observedTurn, func(t *testing.T) {
			manager, state, runtime := openCodeManagerFixture(t)
			created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("open-drain"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"}}))
			controller := runtime.controllers[0]
			controller.drainFn = func(context.Context, string) error {
				controller.active = observedTurn == "working"
				if observedTurn == "unknown" {
					controller.activeErr = errors.New("unreadable native activity")
				}
				return context.DeadlineExceeded
			}
			outcome := manager.Mutate(context.Background(), MutationRequest{CommandID: "cmd_open_drain_fail", InputDigest: testDigest("open-fail"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}})
			if outcome.Terminal != "failed" || outcome.Code != "delivery_drain_incomplete" {
				t.Fatalf("outcome=%+v", outcome)
			}
			binding, err := state.Get(context.Background(), created.BindingID)
			if err != nil || binding.ControllerState != "ready" || binding.TurnState != observedTurn || binding.ControlOwner == nil || channelClosed(controller.Done()) {
				t.Fatalf("failed release changed ownership/activity: binding=%+v err=%v", binding, err)
			}
			manager.mu.Lock()
			retained := manager.openCodeControls[binding.ID]
			manager.mu.Unlock()
			if retained == nil || retained.controller != controller {
				t.Fatal("failed drain dropped controller handle")
			}
			controller.active, controller.activeErr = false, nil
			controller.drainFn = nil
			controller.releaseEvents = nil
			released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{CommandID: "cmd_open_drain_retry", InputDigest: testDigest("open-retry"), Operation: "controller.release", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
			if released.ControllerState != "none" || !reflect.DeepEqual(controller.releaseEvents, []string{"drain", "idle", "close"}) {
				t.Fatalf("release ordering=%v released=%+v", controller.releaseEvents, released)
			}
		})
	}
}

func TestSharedACPReleasePathsRequireSuccessfulDrain(t *testing.T) {
	for _, adapter := range []string{"copilot", "cursor", config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID} {
		t.Run(adapter, func(t *testing.T) {
			var manager *NativeManager
			var state *store.Store
			var bridge *fakeCopilotBridge
			var done <-chan struct{}
			var created store.PublicBinding
			switch adapter {
			case "copilot":
				var runtime *fakeCopilotRuntime
				manager, state, runtime = copilotManagerFixture(t)
				created = successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest(adapter), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
				bridge, done = runtime.bridges[0], runtime.controllers[0].Done()
			case "cursor":
				var runtime *fakeCursorRuntime
				manager, state, runtime = cursorManagerFixture(t)
				created = successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest(adapter), Input: operations.SpawnInput{HarnessID: "cursor", ProfileID: "cursor"}}))
				bridge, done = runtime.bridges[0], runtime.controllers[0].Done()
			default:
				var runtime *fakeCandidateACPRuntime
				manager, state, runtime = candidateACPManagerFixture(t, adapter, true)
				created = successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest(adapter), Input: operations.SpawnInput{HarnessID: "candidate", ProfileID: "candidate"}}))
				bridge, done = runtime.bridges[0], runtime.controllers[0].Done()
			}
			drains := 0
			bridge.drainFn = func(context.Context) error { drains++; return errors.New("local drain interrupted") }
			failed := manager.Mutate(context.Background(), MutationRequest{CommandID: "cmd_shared_drain_fail", InputDigest: testDigest("shared-fail"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}})
			if failed.Terminal != "failed" || failed.Code != "delivery_drain_incomplete" || drains != 1 || channelClosed(done) || channelClosed(bridge.Done()) {
				t.Fatalf("failed=%+v drains=%d", failed, drains)
			}
			binding, err := state.Get(context.Background(), created.BindingID)
			if err != nil {
				t.Fatal(err)
			}
			bridge.drainFn = func(context.Context) error { drains++; return nil }
			bridge.onClose = func() {
				if drains != 2 {
					t.Errorf("bridge closed before successful second drain: %d", drains)
				}
			}
			released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{CommandID: "cmd_shared_drain_retry", InputDigest: testDigest("shared-retry"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: binding.Revision}}))
			if released.ControllerState != "none" || !channelClosed(done) {
				t.Fatalf("released=%+v", released)
			}
		})
	}
}
