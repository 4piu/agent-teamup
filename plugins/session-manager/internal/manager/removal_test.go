package manager

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// fakeControlCore is the core's service-control surface: controls stay
// listed until consumed, consume and retire replay, and a result is kept
// once.
type fakeControlCore struct {
	mu        sync.Mutex
	controls  []ServiceControl
	consumed  map[string]int
	retired   map[string]int
	results   map[string]RemovalResult
	reportErr error
}

func newFakeControlCore(controls ...ServiceControl) *fakeControlCore {
	return &fakeControlCore{controls: controls, consumed: map[string]int{}, retired: map[string]int{}, results: map[string]RemovalResult{}}
}

func (f *fakeControlCore) ListServiceControls(context.Context, string) ([]ServiceControl, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var open []ServiceControl
	for _, control := range f.controls {
		if f.consumed[control.ControlID] == 0 {
			open = append(open, control)
		}
	}
	return open, "", nil
}

func (f *fakeControlCore) ConsumeServiceControl(_ context.Context, controlID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consumed[controlID]++
	return nil
}

func (f *fakeControlCore) RetireServiceBinding(_ context.Context, bindingID string) (BindingRetirement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retired[bindingID]++
	return BindingRetirement{}, nil
}

func (f *fakeControlCore) ReportServiceControlResult(_ context.Context, controlID string, result RemovalResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reportErr != nil {
		return f.reportErr
	}
	if previous, found := f.results[controlID]; found && previous != result {
		return errors.New("control_result_conflict")
	}
	f.results[controlID] = result
	return nil
}

func (f *fakeControlCore) result(controlID string) (RemovalResult, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result, found := f.results[controlID]
	return result, found
}

func removalManager(t *testing.T, controls ...ServiceControl) (*NativeManager, *store.Store, *fakeHolds, *fakeControlCore) {
	t.Helper()
	manager, state, holds := holdsTestManager(t)
	core := newFakeControlCore(controls...)
	manager.controlCore = core
	return manager, state, holds, core
}

func managedRemovalBinding(t *testing.T, state *store.Store, command string) store.Binding {
	t.Helper()
	ctx := context.Background()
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
	member := "member-" + command
	if b, err = state.Complete(ctx, command, "succeeded", store.Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}); err != nil {
		t.Fatal(err)
	}
	return b
}

var keepRemoval = json.RawMessage(`{"delete_native_session":false}`)

// A dismissal control is handed over (hold, local obligation, consume),
// retired in the core, proved and reported; then its hold is released and
// the server can idle.
func TestDismissalControlEndToEnd(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_dismissed_worker")
	core.controls = []ServiceControl{{ControlID: "ctl_dismissed", BindingID: b.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if core.consumed["ctl_dismissed"] != 1 || core.retired[b.ID] != 1 {
		t.Fatalf("consumed=%v retired=%v", core.consumed, core.retired)
	}
	result, reported := core.result("ctl_dismissed")
	if !reported || result.ControllerProcess != "proved" || result.Deletion != "not_requested" ||
		result.NativeSession.State != "retained" || result.NativeSession.SubjectValue == nil || *result.NativeSession.SubjectValue != "thread-cmd_dismissed_worker" {
		t.Fatalf("result = %+v reported=%v", result, reported)
	}
	removed, err := state.Get(ctx, b.ID)
	if err != nil || removed.BindingState != "removed" {
		t.Fatalf("binding = %+v, %v", removed, err)
	}
	if holds.isOpen(controlHoldID("ctl_dismissed")) {
		t.Fatal("the removal hold stayed open after the report")
	}
	// Another pass is a no-op: nothing is consumed or reported twice.
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if core.consumed["ctl_dismissed"] != 1 || core.retired[b.ID] != 1 {
		t.Fatalf("a second pass repeated core effects: consumed=%v retired=%v", core.consumed, core.retired)
	}
}

// An operation admitted before the cutoff keeps the removal pending, and its
// hold open, until the operation's journal is terminal.
func TestRemovalWaitsForAnInFlightOperation(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, core := removalManager(t)
	b, _, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_inflight_spawn"))
	if err != nil {
		t.Fatal(err)
	}
	core.controls = []ServiceControl{{ControlID: "ctl_inflight", BindingID: b.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, reported := core.result("ctl_inflight"); reported {
		t.Fatal("removal was reported while an operation was in flight")
	}
	if !holds.isOpen(controlHoldID("ctl_inflight")) {
		t.Fatal("the pending removal lost its hold")
	}
	if err := state.Advance(ctx, "cmd_inflight_spawn", "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.SetNativeIdentity(ctx, "cmd_inflight_spawn", "codex", "thread-inflight"); err != nil {
		t.Fatal(err)
	}
	member := "member-inflight"
	completed, err := state.Complete(ctx, "cmd_inflight_spawn", "succeeded", store.Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)})
	if err != nil || completed.BindingState != "removing" {
		t.Fatalf("completion after the cutoff = %+v, %v", completed, err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if result, reported := core.result("ctl_inflight"); !reported || result.NativeSession.State != "retained" {
		t.Fatalf("result after the operation = %+v reported=%v", result, reported)
	}
}

// A control that asked for deletion ends with the owner's final-partial
// result: the conversation is retained and deletion is unsupported.
func TestRemovalWithDeletionRequestedIsFinalPartial(t *testing.T) {
	ctx := context.Background()
	manager, state, _, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_delete_requested")
	core.controls = []ServiceControl{{ControlID: "ctl_delete", BindingID: b.ID, Options: json.RawMessage(`{"delete_native_session":true}`)}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	result, reported := core.result("ctl_delete")
	if !reported || result.Deletion != "unsupported" || result.NativeSession.State != "retained" {
		t.Fatalf("result = %+v reported=%v", result, reported)
	}
}

// A control for a binding this manager never created proves no effect.
func TestRemovalOfAnUnknownBindingIsNoEffect(t *testing.T) {
	ctx := context.Background()
	manager, _, _, core := removalManager(t, ServiceControl{ControlID: "ctl_unknown", BindingID: "bnd_unknown", Options: keepRemoval})
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	result, reported := core.result("ctl_unknown")
	if !reported || result.NativeSession.State != "no_effect" || result.Creators.Count != 0 {
		t.Fatalf("result = %+v reported=%v", result, reported)
	}
}

// A lost report response is retried by control ID with the same frozen
// result; cleanup never runs again just to report.
func TestRemovalReportRetryKeepsTheFrozenResult(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_report_retry")
	core.controls = []ServiceControl{{ControlID: "ctl_retry", BindingID: b.ID, Options: keepRemoval}}
	core.reportErr = errors.New("connection reset")
	if err := manager.RunRemovalPass(ctx); err == nil {
		t.Fatal("a failed report was not surfaced")
	}
	control, _, err := state.BindingControl(ctx, "ctl_retry")
	if err != nil || control.State != "proved" {
		t.Fatalf("control after a failed report = %+v, %v", control, err)
	}
	if !holds.isOpen(controlHoldID("ctl_retry")) {
		t.Fatal("the hold was released before the report")
	}
	core.reportErr = nil
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, reported := core.result("ctl_retry"); !reported || core.retired[b.ID] != 1 {
		t.Fatalf("retry reported=%v retired=%d", reported, core.retired[b.ID])
	}
}

// Restart reopens the hold of every unfinished removal before any effect.
func TestRestartRestoresRemovalHolds(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, _ := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_restart_hold")
	if _, _, err := state.AdmitRemoval(ctx, "ctl_restart", b.ID, "dismissal", keepRemoval); err != nil {
		t.Fatal(err)
	}
	if holds.isOpen(controlHoldID("ctl_restart")) {
		t.Fatal("precondition: hold already open")
	}
	if err := manager.restoreWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if !holds.isOpen(controlHoldID("ctl_restart")) {
		t.Fatal("restart did not reopen the removal hold")
	}
}

func operatorRemove(t *testing.T, manager *NativeManager, command string, b store.Binding, revision int64) service.Outcome {
	t.Helper()
	return manager.Mutate(context.Background(), MutationRequest{CommandID: command, InputDigest: "digest-" + command, Operation: "worker.remove",
		Input: operations.MutationInput{BindingID: b.ID, ExpectedRevision: revision}})
}

// An operator remove is admitted at once and replays by command; a stale
// revision is refused. Its cleanup is local: nothing is reported to the core.
func TestOperatorRemoveAdmitsReplaysAndCleansUpLocally(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_operator_target")
	if outcome := operatorRemove(t, manager, "cmd_0123456789abcdefghjkmnpqrs", b, b.Revision+5); outcome.Code != "revision_conflict" {
		t.Fatalf("stale revision = %+v", outcome)
	}
	outcome := operatorRemove(t, manager, "cmd_0123456789abcdefghjkmnpqrs", b, b.Revision)
	if outcome.Terminal != "succeeded" {
		t.Fatalf("remove = %+v", outcome)
	}
	if replay := operatorRemove(t, manager, "cmd_0123456789abcdefghjkmnpqrs", b, b.Revision); replay.Terminal != "succeeded" {
		t.Fatalf("replay = %+v", replay)
	}
	controlID := "ctl_0123456789abcdefghjkmnpqrs"
	if !holds.isOpen(controlHoldID(controlID)) {
		t.Fatal("the operator remove has no hold")
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, err := state.BindingControl(ctx, controlID)
	if err != nil || control.State != "reported" || control.Source != "operator" {
		t.Fatalf("control = %+v, %v", control, err)
	}
	if _, reported := core.result(controlID); reported {
		t.Fatal("an operator remove was reported to the core")
	}
	if core.retired[b.ID] != 1 {
		t.Fatal("an operator remove did not retire the binding in the core")
	}
	if removed, _ := state.Get(ctx, b.ID); removed.BindingState != "removed" {
		t.Fatalf("binding = %+v", removed)
	}
}

// An operator remove hands the recorded managed owner back by exact
// compare-and-swap after retirement, even with no live controller.
func TestOperatorRemoveHandsTheOwnerBack(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _ := removalManager(t)
	owners := newFakeControlOwnerClient()
	manager.owners = owners
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_handback"))
	if err != nil {
		t.Fatal(err)
	}
	acquisition := store.AcquisitionID(journal)
	claim := store.ControlClaim{CommandID: journal.CommandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Worker",
		BindingID: binding.ID, AcquisitionID: acquisition, ExpectedRevision: binding.Revision}
	if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	member := "mem_00000000000000000000000004"
	owner := store.ControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: binding.ID, AcquisitionID: acquisition, Revision: binding.Revision + 1}
	if _, err := state.RecordControlOwner(ctx, binding.ID, acquisition, member, owner); err != nil {
		t.Fatal(err)
	}
	wire := wireOwner(owner)
	owners.owners["handback"] = teamup.ControlOwnerResult{MemberID: member, Owner: &wire}
	if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	current, err := state.Get(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outcome := operatorRemove(t, manager, "cmd_0123456789abcdefghjkmnpqrt", current, current.Revision); outcome.Terminal != "succeeded" {
		t.Fatalf("remove = %+v", outcome)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if owners.releaseCalls != 1 {
		t.Fatalf("release calls = %d", owners.releaseCalls)
	}
	if released := owners.owners["handback"]; released.Owner == nil || released.Owner.ControlMode != "byoc" {
		t.Fatalf("core owner after handback = %+v", released)
	}
	control, _, err := state.BindingControl(ctx, "ctl_0123456789abcdefghjkmnpqrt")
	if err != nil || control.State != "reported" {
		t.Fatalf("control = %+v, %v", control, err)
	}
}
