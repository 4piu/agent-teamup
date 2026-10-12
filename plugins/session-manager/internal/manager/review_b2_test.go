package manager

import (
	"context"
	"encoding/json"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func TestReviewB2AbandonDoesNotRetireBinding(t *testing.T) {
	ctx := context.Background()
	manager, state, _, core := removalManager(t)
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_abandon_scope"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = state.AdmitControl(ctx, store.ControlRequest{ControlID: "ctl_operation_only", Source: "abandon", BindingID: b.ID, TargetCommandID: j.CommandID, OperationVersion: 1, Options: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if core.retired[b.ID] != 0 {
		t.Fatal("operation-scoped abandon retired the binding through the core")
	}
}

func TestReviewB2TrackingReplayDoesNotLoseOriginalCancel(t *testing.T) {
	var contexts commandContexts
	first, doneFirst := contexts.track(context.Background(), "cmd_same")
	defer doneFirst()
	second, doneSecond := contexts.track(context.Background(), "cmd_same")
	defer doneSecond()
	contexts.cancel("cmd_same")
	if first.Err() == nil || second.Err() == nil {
		t.Fatalf("duplicate-command cancellation: first=%v second=%v", first.Err(), second.Err())
	}
}

func TestReviewB2PrecutoffSuccessReplayStaysSucceeded(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _ := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_success_before_cutoff")
	if _, _, err := state.AdmitRemoval(ctx, "ctl_later_remove", b.ID, "operator", keepRemoval, nil); err != nil {
		t.Fatal(err)
	}
	outcome := manager.runTracked(ctx, "cmd_success_before_cutoff", func(ctx context.Context) service.Outcome {
		j, found, err := state.Journal(ctx, "cmd_success_before_cutoff")
		if err != nil || !found {
			t.Fatalf("journal: %v %v", found, err)
		}
		// The fixture's stored result is not a binding projection, so the
		// replay is the stored terminal itself.
		return service.Outcome{Terminal: j.Terminal, Result: j.Result}
	})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("committed pre-cutoff success replay became %+v", outcome)
	}
}

type reviewCancelCore struct {
	*fakeControlCore
	recordCalls int
}

func (c *reviewCancelCore) RecordCancel(context.Context, teamup.CancelRecord) error {
	c.recordCalls++
	return errors.New("core temporarily unavailable")
}

func TestReviewB2RecordCancelFailureRetriesBeforeRelease(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, core := removalManager(t)
	recorder := &reviewCancelCore{fakeControlCore: core}
	manager.controlCore = recorder
	b, j, _, err := state.CreateSpawn(store.WithCoreAuthority(ctx, 1), holdsSpawn("cmd_cancel_record_retry"))
	if err != nil {
		t.Fatal(err)
	}
	outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: j.CommandID}})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("cancel: %+v", outcome)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		_ = manager.RunRemovalPass(ctx)
	}
	controlID, _ := operatorControlID(cancelCommandID)
	if recorder.recordCalls < 2 || !holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatalf("failed record-cancel was lost: attempts=%d holdOpen=%v", recorder.recordCalls, holds.isOpen(store.ControlHoldID(controlID)))
	}
}

func TestReviewB2CancelReplayAfterReleaseReturnsDecision(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _ := removalManager(t)
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_cancel_replay"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, j.CommandID, "failed", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	request := CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: j.CommandID}}
	first := manager.Cancel(ctx, request)
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	second := manager.Cancel(ctx, request)
	if first.Terminal != "succeeded" || second.Terminal != "succeeded" {
		t.Fatalf("cancel replay changed after cleanup: first=%+v second=%+v", first, second)
	}
}

func TestReviewB2SharedProcessHasOneCleanupAttempt(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _ := removalManager(t)
	manager.processObserver = processObserverFixture(t)
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_shared_process"))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := manager.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, b.ID, j.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	a, _, err := state.AdmitRemoval(ctx, "ctl_shared_a", b.ID, "dismissal", keepRemoval, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := state.AdmitRemoval(ctx, "ctl_shared_b", b.ID, "operator", keepRemoval, nil)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error { entered <- struct{}{}; <-release; return syscall.EPERM }
	done := make(chan struct{}, 2)
	go func() { _, _ = manager.proveRemoval(ctx, a); done <- struct{}{} }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("first cleanup did not enter")
	}
	go func() { _, _ = manager.proveRemoval(ctx, other); done <- struct{}{} }()
	duplicated := false
	select {
	case <-entered:
		duplicated = true
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-done
	<-done
	if duplicated {
		t.Fatal("two obligations entered native termination for the same process concurrently")
	}
}
