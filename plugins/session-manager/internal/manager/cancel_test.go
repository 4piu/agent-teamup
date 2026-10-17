package manager

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const cancelCommandID = "cmd_0000000000000000000000000c"

// worker.cancel admits a cutoff, cancels the hung spawn at once, and the
// removal path then proves and releases the cancel's hold.
func TestCancelPreemptsAHungSpawn(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_spawn_to_cancel"))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	finished := make(chan service.Outcome, 1)
	go func() {
		finished <- manager.runTracked(ctx, journal.CommandID, func(ctx context.Context) service.Outcome {
			close(started)
			<-ctx.Done()
			return service.Outcome{Terminal: "succeeded"}
		})
	}()
	<-started
	outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: journal.CommandID}})
	result, _ := outcome.Result.(map[string]any)
	if outcome.Terminal != "succeeded" || result["decision"] != "admitted" {
		t.Fatalf("cancel = %+v", outcome)
	}
	select {
	case spawn := <-finished:
		if spawn.Code != "cut_off" {
			t.Fatalf("cancelled spawn = %+v", spawn)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancel did not cancel the hung spawn")
	}
	controlID := result["control_id"].(string)
	if !holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatal("the admitted cancel has no hold")
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, err := state.BindingControl(ctx, controlID)
	if err != nil || control.State != "released" || control.Outcome != "cleaned" {
		t.Fatalf("cancel control after the pass = %+v %v", control, err)
	}
	if holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatal("the finished cancel kept its hold")
	}
	// A cleaned cancel proves the cancellation to the core, once, against the
	// spawn's captured authority and the cancel's own obligation and hold.
	core.mu.Lock()
	defer core.mu.Unlock()
	if len(core.reports) != 1 || core.reportedTo[0] != journal.CommandID {
		t.Fatalf("cancellation reports = %+v to %v", core.reports, core.reportedTo)
	}
	proof := core.reports[0]
	if proof.Kind != "cancellation" || proof.Outcome != "cancelled" || proof.Key != "rpt_can_"+controlID ||
		proof.EffectAuthority == nil || proof.EffectAuthority.CommandID != journal.CommandID || proof.EffectAuthority.Epoch != 1 ||
		proof.Obligation == nil || proof.Obligation.ID != controlID || proof.Obligation.Revision != 1 || proof.Obligation.HoldID != store.ControlHoldID(controlID) {
		t.Fatalf("cancellation proof = %+v", proof)
	}
}

// A cancel of a spawn that already succeeded here is not_applicable: the
// spawn keeps its result and the cancel's hold is released.
func TestCancelOfAFinishedSpawnIsNotApplicable(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, _ := removalManager(t)
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_spawn_done"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{FailureCode: "failed", FailureSummary: "definite failure"}); err != nil {
		t.Fatal(err)
	}
	outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: journal.CommandID}})
	result, _ := outcome.Result.(map[string]any)
	if result["decision"] != "not_applicable" {
		t.Fatalf("cancel = %+v", outcome)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if holds.isOpen(store.ControlHoldID(result["control_id"].(string))) {
		t.Fatal("a not_applicable cancel kept its hold")
	}
	if after, _ := state.Get(ctx, b.ID); after.BindingState == "removing" || after.BindingState == "removed" {
		t.Fatalf("a not_applicable cancel removed the binding: %s", after.BindingState)
	}
}

// D9: an operation that ignores cancellation keeps a dismissal pending; the
// operator closes its captured creator as unresolved, and the dismissal then
// finishes partial, reports and releases its hold, with the creator fenced.
func TestCloseUnresolvedEndsAStuckRemoval(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_never_returns"))
	if err != nil {
		t.Fatal(err)
	}
	core.controls = []ServiceControl{{ControlID: "ctl_stuck", BindingID: b.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, _ := state.BindingControl(ctx, "ctl_stuck")
	if control.State != "pending" || control.PendingReason == "" {
		t.Fatalf("stuck removal = %+v", control)
	}
	links, err := state.ObligationLinks(ctx, "ctl_stuck", control.Revision)
	if err != nil {
		t.Fatal(err)
	}
	var creator string
	for _, link := range links {
		if link.Kind == store.ResourceCapturedCreator && link.Identity == journal.CommandID {
			creator = link.ResourceID
		}
	}
	if creator == "" {
		t.Fatalf("the hung command was not captured: %+v", links)
	}
	closed := manager.CloseUnresolved(ctx, CloseUnresolvedRequest{Input: operations.CloseUnresolvedInput{ControlID: "ctl_stuck", Revision: control.Revision,
		ResourceID: creator, Confirm: operations.CloseUnresolvedConfirmation}})
	if closed.Terminal != "succeeded" {
		t.Fatalf("close = %+v", closed)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, _ = state.BindingControl(ctx, "ctl_stuck")
	if control.State != "released" || control.Outcome != "partial" {
		t.Fatalf("closed removal = %+v", control)
	}
	if _, reported := core.result("ctl_stuck"); !reported {
		t.Fatal("the closed removal was not reported")
	}
	if holds.isOpen(controlHoldID("ctl_stuck")) {
		t.Fatal("the closed removal kept its hold")
	}
	if fenced, _ := state.ResourceFenced(ctx, store.ResourceCapturedCreator, journal.CommandID); !fenced {
		t.Fatal("the closed creator lost its fence")
	}
}

// A cut-off command that returns after its binding's cleanup finished, with a
// live recorded process, gets that process stopped and recorded as late
// evidence: no final result changes.
func TestLateProcessAfterFinalCleanupIsStopped(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	manager.processObserver = nativeprocess.LocalObserver()
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_late_process"))
	if err != nil {
		t.Fatal(err)
	}
	core.controls = []ServiceControl{{ControlID: "ctl_before_late", BindingID: binding.ID, Options: keepRemoval}}
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan service.Outcome, 1)
	go func() {
		finished <- manager.runTracked(ctx, journal.CommandID, func(ctx context.Context) service.Outcome {
			close(started)
			<-release // ignores cancellation, like a stuck native call
			return service.Outcome{Terminal: "succeeded"}
		})
	}()
	<-started
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, _ := state.BindingControl(ctx, "ctl_before_late")
	links, _ := state.ObligationLinks(ctx, "ctl_before_late", control.Revision)
	for _, link := range links {
		if link.Kind == store.ResourceCapturedCreator {
			if err := state.CloseUnresolved(ctx, "ctl_before_late", control.Revision, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if control, _, _ := state.BindingControl(ctx, "ctl_before_late"); control.State != "released" {
		t.Fatalf("closed removal = %+v", control)
	}
	// The stuck call finally returns, having started a process.
	command := exec.Command("/bin/sh", "-c", "sleep 300 & wait")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = command.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL); <-done })
	identity, err := manager.processObserver.Capture(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	close(release)
	if outcome := <-finished; outcome.Code != "cut_off" {
		t.Fatalf("late return = %+v", outcome)
	}
	if absent, err := manager.processObserver.Absent(identity); err != nil || !absent {
		t.Fatalf("late process absent=%v err=%v", absent, err)
	}
	if control, _, _ := state.BindingControl(ctx, "ctl_before_late"); control.Outcome != "partial" {
		t.Fatalf("a final result changed: %+v", control)
	}
	// The stop was new work under its own hold, released after the proof;
	// the closed control's hold was never reopened.
	holds.mu.Lock()
	events := strings.Join(holds.events, "\n")
	holds.mu.Unlock()
	if !strings.Contains(events, "open "+holdPrefixLate) || !strings.Contains(events, "release "+holdPrefixLate) ||
		strings.Count(events, "open "+controlHoldID("ctl_before_late")) != 1 {
		t.Fatalf("hold events:\n%s", events)
	}
	if late, err := state.UnprovedLateResources(ctx); err != nil || len(late) != 0 {
		t.Fatalf("unproved late handles = %+v %v", late, err)
	}
}

// With the core's record-cancel finalizer the core completes the cancel
// command itself, so an admitted or not-applicable decision is not also an
// ordinary result; a refusal where no decision can be recorded still is.
func TestCancelOutcomeIsCompletedByTheCoreOnlyWhenItRecordsTheDecision(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _ := removalManager(t)
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_spawn_core_completes"))
	if err != nil {
		t.Fatal(err)
	}
	manager.controlCore = &recordingCancelCore{fakeControlCore: manager.controlCore.(*fakeControlCore)}
	admitted := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: journal.CommandID}})
	if admitted.Terminal != "succeeded" || !admitted.CoreCompletes {
		t.Fatalf("admitted cancel = %+v", admitted)
	}
	refused := manager.Cancel(ctx, CancelRequest{CommandID: "cmd_0123456789abcdefghjkmnpqrs", Input: operations.CancelInput{BindingID: "bnd_missing", CommandID: "cmd_unknown_target"}})
	if refused.Terminal != "failed" || refused.CoreCompletes {
		t.Fatalf("a refusal must be reported: %+v", refused)
	}
	// Without a recorder the decision stays local and the result is reported.
	plain, state2, _, _ := removalManager(t)
	b2, journal2, _, err := state2.CreateSpawn(ctx, holdsSpawn("cmd_spawn_local_decision"))
	if err != nil {
		t.Fatal(err)
	}
	local := plain.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b2.ID, CommandID: journal2.CommandID}})
	if local.Terminal != "succeeded" || local.CoreCompletes {
		t.Fatalf("a cancel with no recorder = %+v", local)
	}
}

// recordingCancelCore adds the record-cancel finalizer to the fake core.
type recordingCancelCore struct{ *fakeControlCore }

func (core *recordingCancelCore) RecordCancel(context.Context, teamup.CancelRecord) error { return nil }
