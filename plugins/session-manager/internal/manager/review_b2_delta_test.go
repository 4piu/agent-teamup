package manager

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestReviewB2DeltaSweepKeepsUnreportedCancelDecisionHeld(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	recorder := &flakyCancelRecorder{fakeControlCore: core, failures: 100}
	manager.controlCore = recorder
	b, j, _, err := state.CreateSpawn(store.WithCoreAuthority(ctx, 1), holdsSpawn("cmd_cancel_sweep"))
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
	_ = manager.RunRemovalPass(ctx)
	if err := manager.sweepWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	controlID, _ := operatorControlID(cancelCommandID)
	c, _, err := state.BindingControl(ctx, controlID)
	if err != nil {
		t.Fatal(err)
	}
	if !holds.isOpen(store.ControlHoldID(controlID)) && !c.DecisionReported {
		t.Fatalf("sweep released cancel coverage before record-cancel acknowledgment: state=%s reported=%v", c.State, c.DecisionReported)
	}
}

func TestReviewB2DeltaD9CannotInventNativeNoEffect(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core := removalManager(t)
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_d9_unknown_native"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, j.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	core.controls = []ServiceControl{{ControlID: "ctl_d9_native", BindingID: b.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	links, err := state.ObligationLinks(ctx, "ctl_d9_native", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.Kind == store.ResourceCapturedCreator {
			if err := state.CloseUnresolved(ctx, "ctl_d9_native", 1, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	result, reported := core.result("ctl_d9_native")
	if !reported {
		t.Fatal("no report")
	}
	closed := false
	for _, link := range result.Links {
		closed = closed || link.Disposition == "unresolved_by_operator"
	}
	if result.Outcome != "partial" || !closed {
		t.Fatalf("D9 fabricated proof after a potentially committing native start: %+v", result)
	}
}

func TestReviewB2DeltaPostCutoffFailureStillRegistersLateProcess(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core := removalManager(t)
	manager.processObserver = processObserverFixture(t)
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_late_failed"))
	if err != nil {
		t.Fatal(err)
	}
	core.controls = []ServiceControl{{ControlID: "ctl_late_failed", BindingID: b.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	links, err := state.ObligationLinks(ctx, "ctl_late_failed", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.Kind == store.ResourceCapturedCreator {
			if err := state.CloseUnresolved(ctx, "ctl_late_failed", 1, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	identity, err := manager.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	_ = manager.runTracked(ctx, j.CommandID, func(ctx context.Context) service.Outcome {
		if err := state.RecordNativeProcess(ctx, b.ID, j.CommandID, identity); err != nil {
			t.Fatal(err)
		}
		if _, err := state.Complete(ctx, j.CommandID, "failed", store.Patch{FailureCode: "failed", FailureSummary: "native call returned failure"}); err != nil {
			t.Fatal(err)
		}
		return service.Outcome{Terminal: "failed", Code: "failed"}
	})
	key, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	fenced, err := state.ResourceFenced(ctx, store.ResourceProcess, string(key))
	if err != nil {
		t.Fatal(err)
	}
	if !fenced {
		t.Fatal("post-cutoff failure skipped durable late-process registration; no coordinator retry source")
	}
}
