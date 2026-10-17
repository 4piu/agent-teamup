package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// An abandon of a command this manager never saw has nothing to stop: it
// finishes cleaned with no native effect, reports, and releases its hold,
// without retiring any binding.
func TestAbandonOfAnUnseenCommandFinishesWithoutRetirement(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	const controlID = "ctl_abandon_unseen"
	if err := manager.openHold(ctx, store.ControlHoldID(controlID)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := state.AdmitControl(ctx, store.ControlRequest{ControlID: controlID, Source: "abandon", TargetCommandID: "cmd_never_seen",
		OperationVersion: 1, Options: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, err := state.BindingControl(ctx, controlID)
	if err != nil || control.State != "released" || control.Outcome != "cleaned" {
		t.Fatalf("abandon = %+v %v", control, err)
	}
	if result, reported := core.result(controlID); !reported || result.Kind != "abandon" || result.Outcome != "cleaned" {
		t.Fatalf("abandon report = %+v %v", result, reported)
	} else if _, hasNative := nativeLink(result); hasNative {
		t.Fatalf("an abandon of an unseen command reported a conversation: %+v", result)
	}
	if len(core.retired) != 0 || holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatalf("retired=%v holdOpen=%v", core.retired, holds.isOpen(store.ControlHoldID(controlID)))
	}
}

// An abandon stops the process its own command recorded, and never one that
// another command of the same binding recorded; the binding stays.
func TestAbandonStopsOnlyItsOwnCommandsProcess(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core := removalManager(t)
	manager.processObserver = processObserverFixture(t)
	signals := 0
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error {
		signals++
		return os.RemoveAll(filepath.Join(manager.processObserver.ProcRoot, "301"))
	}
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_abandon_own"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, j.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.SetNativeIdentity(ctx, j.CommandID, "codex", "thread-abandon-own"); err != nil {
		t.Fatal(err)
	}
	identity, err := manager.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, b.ID, j.CommandID, identity); err != nil {
		t.Fatal(err)
	}
	// An abandon of another command on the same binding leaves the process.
	if _, _, _, err := state.AdmitControl(ctx, store.ControlRequest{ControlID: "ctl_abandon_other", Source: "abandon", BindingID: b.ID,
		TargetCommandID: "cmd_abandon_other", OperationVersion: 1, Options: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if signals != 0 {
		t.Fatalf("an abandon of another command signalled this command's process %d times", signals)
	}
	if _, _, _, err := state.AdmitControl(ctx, store.ControlRequest{ControlID: "ctl_abandon_own", Source: "abandon",
		TargetCommandID: j.CommandID, OperationVersion: 1, Options: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{FailureCode: "cut_off", FailureSummary: "abandoned"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, err := state.BindingControl(ctx, "ctl_abandon_own")
	if err != nil || control.State != "released" || control.Outcome != "cleaned" || signals != 1 {
		t.Fatalf("abandon = %+v %v, signals=%d", control, err, signals)
	}
	// The abandon stops exactly its own command's process and reports that
	// link satisfied; the binding it keeps is not part of the obligation.
	result, _ := core.result("ctl_abandon_own")
	stopped := false
	for _, link := range result.Links {
		stopped = stopped || (link.Resource == "process" && link.Action == "stop" && link.Disposition == "satisfied")
	}
	if result.Outcome != "cleaned" || !stopped {
		t.Fatalf("the abandon's report = %+v", result)
	}
	binding, err := state.Get(ctx, b.ID)
	if err != nil || binding.BindingState == "removing" || binding.BindingState == "removed" || core.retired[b.ID] != 0 {
		t.Fatalf("the abandon touched its binding: %+v %v retired=%d", binding, err, core.retired[b.ID])
	}
}

// An admitted cancel replays its stored decision after its cleanup finished
// and its hold was released, without reopening the hold.
func TestAdmittedCancelReplaysAfterRelease(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, _ := removalManager(t)
	b, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_cancel_admitted_replay"))
	if err != nil {
		t.Fatal(err)
	}
	request := CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: j.CommandID}}
	first := manager.Cancel(ctx, request)
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	controlID, _ := operatorControlID(cancelCommandID)
	if control, _, _ := state.BindingControl(ctx, controlID); control.State != "released" {
		t.Fatalf("cancel = %+v", control)
	}
	second := manager.Cancel(ctx, request)
	result, _ := second.Result.(map[string]any)
	if first.Terminal != "succeeded" || second.Terminal != "succeeded" || result["decision"] != "admitted" {
		t.Fatalf("replay = %+v, first %+v", second, first)
	}
	if holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatal("the replay reopened the released hold")
	}
	conflicting := request
	conflicting.Input.BindingID = "bnd_other"
	if outcome := manager.Cancel(ctx, conflicting); outcome.Terminal == "succeeded" {
		t.Fatalf("a different request under the same cancel ID = %+v", outcome)
	}
}

type flakyCancelRecorder struct {
	*fakeControlCore
	failures, calls int
}

func (r *flakyCancelRecorder) RecordCancel(context.Context, teamup.CancelRecord) error {
	r.calls++
	if r.calls <= r.failures {
		return errors.New("core temporarily unavailable")
	}
	return nil
}

// The record-cancel handshake is durable: a failure keeps the hold, and the
// next pass that succeeds marks the decision reported and releases it.
func TestCancelDecisionHandshakeRetriesThenReleases(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	recorder := &flakyCancelRecorder{fakeControlCore: core, failures: 2}
	manager.controlCore = recorder
	b, j, _, err := state.CreateSpawn(store.WithCoreAuthority(ctx, 1), holdsSpawn("cmd_cancel_handshake"))
	if err != nil {
		t.Fatal(err)
	}
	if outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: j.CommandID}}); outcome.Terminal != "succeeded" {
		t.Fatalf("cancel = %+v", outcome)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	controlID, _ := operatorControlID(cancelCommandID)
	_ = manager.RunRemovalPass(ctx)
	control, _, _ := state.BindingControl(ctx, controlID)
	if control.DecisionReported || control.State != "final" || !holds.isOpen(store.ControlHoldID(controlID)) ||
		!strings.Contains(control.PendingReason, "recording the cancel decision") {
		t.Fatalf("after a failed handshake: %+v holdOpen=%v", control, holds.isOpen(store.ControlHoldID(controlID)))
	}
	// The cleanup report follows the recorded decision; it never precedes it.
	if _, reported := core.result(controlID); reported {
		t.Fatal("the cleanup was reported before the core recorded the cancel decision")
	}
	// The general sweep keeps the hold while the decision is unacknowledged.
	if err := manager.sweepWorkHolds(ctx); err != nil || !holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatalf("sweep before the handshake: %v holdOpen=%v", err, holds.isOpen(store.ControlHoldID(controlID)))
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, _ = state.BindingControl(ctx, controlID)
	if !control.DecisionReported || control.State != "released" || holds.isOpen(store.ControlHoldID(controlID)) || recorder.calls != 3 {
		t.Fatalf("after the handshake: %+v calls=%d", control, recorder.calls)
	}
	if report, reported := core.result(controlID); !reported || report.Kind != "cancel" || report.Revision != 1 {
		t.Fatalf("cancel cleanup report = %+v %v", report, reported)
	}
}

// An abandon whose captured flight an operator closed (D9) reports the
// closed facts as unresolved and the conversation as unknown, never as
// resolved or no_effect.
func TestAbandonClosedByOperatorReportsUnresolved(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core := removalManager(t)
	_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_abandon_closed"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, j.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := state.AdmitControl(ctx, store.ControlRequest{ControlID: "ctl_abandon_closed", Source: "abandon", TargetCommandID: j.CommandID,
		OperationVersion: 1, Options: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	_ = manager.RunRemovalPass(ctx)
	if control, _, _ := state.BindingControl(ctx, "ctl_abandon_closed"); control.State != "pending" {
		t.Fatalf("an abandon with an unreturned flight = %+v", control)
	}
	links, err := state.ObligationLinks(ctx, "ctl_abandon_closed", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.Kind == store.ResourceCapturedCreator {
			if err := state.CloseUnresolved(ctx, "ctl_abandon_closed", 1, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	result, reported := core.result("ctl_abandon_closed")
	closed := false
	for _, link := range result.Links {
		closed = closed || link.Disposition == "unresolved_by_operator"
	}
	if !reported || result.Kind != "abandon" || result.Outcome != "partial" || !closed {
		t.Fatalf("closed abandon report = %+v %v", result, reported)
	}
	if control, _, _ := state.BindingControl(ctx, "ctl_abandon_closed"); control.Outcome != "partial" {
		t.Fatalf("closed abandon outcome = %+v", control)
	}
}

// A success committed before a cutoff keeps its result on replay, while a
// live process it recorded is still handed to the coordinator (fenced).
func TestPreCutoffSuccessReplayStillHandsOffItsProcess(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _ := removalManager(t)
	manager.processObserver = processObserverFixture(t)
	const command = "cmd_success_with_process"
	b, _, _, err := state.CreateSpawn(ctx, holdsSpawn(command))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, command, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.SetNativeIdentity(ctx, command, "codex", "thread-"+command); err != nil {
		t.Fatal(err)
	}
	identity, err := manager.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RecordNativeProcess(ctx, b.ID, command, identity); err != nil {
		t.Fatal(err)
	}
	member := "member-" + command
	if _, err := state.Complete(ctx, command, "succeeded", store.Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := state.AdmitRemoval(ctx, "ctl_after_success_process", b.ID, "operator", keepRemoval, nil); err != nil {
		t.Fatal(err)
	}
	outcome := manager.runTracked(ctx, "cmd_success_with_process", func(ctx context.Context) service.Outcome {
		j, _, _ := state.Journal(ctx, "cmd_success_with_process")
		return service.Outcome{Terminal: j.Terminal, Result: j.Result}
	})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("replay = %+v", outcome)
	}
	key, err := processResourceKey(identity)
	if err != nil {
		t.Fatal(err)
	}
	if fenced, err := state.ResourceFenced(ctx, store.ResourceProcess, key); err != nil || !fenced {
		t.Fatalf("the recorded process was not handed off: %v %v", fenced, err)
	}
}

// An abandon from the core outbox is admitted as operation scope on its
// exact command (its null binding is not filled in from the wire), consumed
// with the exact handover tuple, and its cleanup never retires the binding.
// A consume answer lost after the cleanup released its hold is replayed with
// the stored tuple, without reopening that hold.
func TestAbandonFromTheOutboxHandsOverExactly(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b, j, _, err := state.CreateSpawn(store.WithCoreAuthority(ctx, 1), holdsSpawn("cmd_outbox_abandon"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	const controlID = "ctl_outbox_abandon"
	core.controls = []ServiceControl{{ControlID: controlID, TargetKind: "operation", Kind: "abandon", Options: json.RawMessage(`{}`),
		TargetCommandID: j.CommandID, EffectEpochCaptured: 1, EffectEpochAfter: 2}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	want := teamup.ObligationHandover{ID: controlID, Revision: 1, HoldID: store.ControlHoldID(controlID)}
	control, _, err := state.BindingControl(ctx, controlID)
	if err != nil || control.Scope != "operation" || control.TargetCommandID != j.CommandID || control.State != "released" ||
		core.handovers[controlID] != want || core.retired[b.ID] != 0 {
		t.Fatalf("abandon = %+v %v handover=%+v retired=%d", control, err, core.handovers[controlID], core.retired[b.ID])
	}
	var options struct {
		Captured int64 `json:"effect_epoch_captured"`
		After    int64 `json:"effect_epoch_after"`
	}
	if err := json.Unmarshal(control.Options, &options); err != nil || options.Captured != 1 || options.After != 2 {
		t.Fatalf("abandon options = %s %v", control.Options, err)
	}
	// The consume answer was lost: the core lists the control again.
	core.mu.Lock()
	core.consumed[controlID] = 0
	core.mu.Unlock()
	opens := strings.Count(strings.Join(holds.events, "\n"), "open "+store.ControlHoldID(controlID))
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if core.consumed[controlID] != 1 || core.handovers[controlID] != want ||
		strings.Count(strings.Join(holds.events, "\n"), "open "+store.ControlHoldID(controlID)) != opens {
		t.Fatalf("replayed consume: consumed=%d handover=%+v events=%v", core.consumed[controlID], core.handovers[controlID], holds.events)
	}
}

// A cancel whose record-cancel answer is lost keeps its hold through a
// restart's hold restore and sweep; the replayed handshake then releases it.
func TestCancelHandshakeSurvivesRestartAndLostAnswers(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	recorder := &flakyCancelRecorder{fakeControlCore: core, failures: 2}
	manager.controlCore = recorder
	b, j, _, err := state.CreateSpawn(store.WithCoreAuthority(ctx, 1), holdsSpawn("cmd_cancel_restart"))
	if err != nil {
		t.Fatal(err)
	}
	if outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: j.CommandID}}); outcome.Terminal != "succeeded" {
		t.Fatalf("cancel = %+v", outcome)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	controlID, _ := operatorControlID(cancelCommandID)
	_ = manager.RunRemovalPass(ctx)
	if err := manager.restoreWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if err := manager.sweepWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if control, _, _ := state.BindingControl(ctx, controlID); control.DecisionReported || !holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatalf("after restart without the handshake: %+v holdOpen=%v", control, holds.isOpen(store.ControlHoldID(controlID)))
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if control, _, _ := state.BindingControl(ctx, controlID); !control.DecisionReported || control.State != "released" || holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatalf("after the handshake: %+v", control)
	}
}
