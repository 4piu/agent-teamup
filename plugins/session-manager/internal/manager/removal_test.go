package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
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
	handovers map[string]teamup.ObligationHandover
	retired   map[string]int
	results   map[string]teamup.CleanupReport
	reportErr error
	// reports are the command reports the manager sent, in order.
	reports    []teamup.Report
	reportedTo []string
}

// ReportResult records a command report and acknowledges it.
func (f *fakeControlCore) ReportResult(_ context.Context, commandID string, report teamup.Report) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, report)
	f.reportedTo = append(f.reportedTo, commandID)
	return "applied", nil
}

func newFakeControlCore(controls ...ServiceControl) *fakeControlCore {
	return &fakeControlCore{controls: controls, consumed: map[string]int{}, handovers: map[string]teamup.ObligationHandover{}, retired: map[string]int{}, results: map[string]teamup.CleanupReport{}}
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

func (f *fakeControlCore) ConsumeServiceControl(_ context.Context, controlID string, handover teamup.ObligationHandover) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A changed handover tuple conflicts, like the core's consume.
	if previous, found := f.handovers[controlID]; found && previous != handover {
		return errors.New("control_handover_conflict")
	}
	f.handovers[controlID] = handover
	f.consumed[controlID]++
	return nil
}

func (f *fakeControlCore) RetireServiceBinding(_ context.Context, bindingID string) (BindingRetirement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retired[bindingID]++
	return BindingRetirement{}, nil
}

// ReportControlCleanup stores the revision's one result by its key. The same
// key and body replays as the stored application; a different body under a
// different key is the recorded conflict.
func (f *fakeControlCore) ReportControlCleanup(_ context.Context, controlID string, report teamup.CleanupReport) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reportErr != nil {
		return "", f.reportErr
	}
	if previous, found := f.results[controlID]; found && previous.Revision == report.Revision {
		if reflect.DeepEqual(previous.Links, report.Links) && previous.Outcome == report.Outcome && previous.Kind == report.Kind {
			if previous.Key == report.Key {
				return "applied", nil
			}
			return "duplicate", nil
		}
		return "", errors.New("control_result_conflict")
	}
	f.results[controlID] = report
	return "applied", nil
}

// result is the control's stored cleanup report.
func (f *fakeControlCore) result(controlID string) (teamup.CleanupReport, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result, found := f.results[controlID]
	return result, found
}

// nativeLink returns the report's native conversation link, if it has one.
func nativeLink(report teamup.CleanupReport) (teamup.CleanupLink, bool) {
	for _, link := range report.Links {
		if link.Resource == "native_session" {
			return link, true
		}
	}
	return teamup.CleanupLink{}, false
}

func removalManager(t *testing.T, controls ...ServiceControl) (*NativeManager, *store.Store, *fakeHolds, *fakeControlCore) {
	t.Helper()
	manager, state, holds := holdsTestManager(t)
	core := newFakeControlCore(controls...)
	manager.controlCore = core
	manager.reportSender = core
	return manager, state, holds, core
}

func managedRemovalBinding(t *testing.T, state *store.Store, command string) store.Binding {
	t.Helper()
	ctx := authorizedContext()
	// A scoped snapshot names the native store, so the conversation is an
	// exact cleanup resource a report can name.
	request := holdsSpawn(command)
	request.ProfileSnapshot = json.RawMessage(`{"model":"luna","reasoning_effort":"low","sandbox":"danger-full-access","native_store":"/fixture/codex-home"}`)
	b, _, _, err := state.CreateSpawn(ctx, request)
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
	ctx := authorizedContext()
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
	native, hasNative := nativeLink(result)
	if !reported || result.Kind != "dismissal" || result.Outcome != "cleaned" || result.Revision != 1 || !hasNative ||
		native.Action != "retain" || native.Disposition != "satisfied" || native.ItemState != "retained" ||
		native.Subject == nil || native.Subject.Namespace != "codex" || native.Subject.Value != "thread-cmd_dismissed_worker" {
		t.Fatalf("result = %+v reported=%v", result, reported)
	}
	removed, err := state.Get(ctx, b.ID)
	if err != nil || removed.BindingState != "removed" {
		t.Fatalf("binding = %+v, %v", removed, err)
	}
	if holds.isOpen(controlHoldID("ctl_dismissed")) {
		t.Fatal("the removal hold stayed open after the report")
	}
	// worker.inspect carries the removal detail the core summary omits.
	inspected, err := operations.Inspect(ctx, state, operations.InspectInput{BindingID: &b.ID})
	if err != nil || inspected.BindingState != "removed" || inspected.Removal == nil || len(inspected.Removal.Controls) != 1 ||
		inspected.Removal.Controls[0].State != "released" || inspected.Removal.Controls[0].Source != "dismissal" || len(inspected.Removal.Creators) != 0 {
		t.Fatalf("inspect = %+v, %v", inspected, err)
	}
	if encoded, err := json.Marshal(inspected); err != nil || !json.Valid(encoded) || !strings.Contains(string(encoded), `"binding_id":"`+b.ID+`"`) || !strings.Contains(string(encoded), `"removal":{"controls":`) {
		t.Fatalf("inspect encoding = %s, %v", encoded, err)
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
	ctx := authorizedContext()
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
	// The cut-off spawn makes no further progress and cannot succeed; it ends
	// with an unknown outcome, and only then is the removal provable.
	if err := state.Advance(ctx, "cmd_inflight_spawn", "reserved", "thread_start_requested"); !errors.Is(err, store.ErrCutOff) {
		t.Fatalf("progress after the cutoff = %v", err)
	}
	member := "member-inflight"
	if _, err := state.Complete(ctx, "cmd_inflight_spawn", "succeeded", store.Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}); !errors.Is(err, store.ErrCutOff) {
		t.Fatalf("success after the cutoff = %v", err)
	}
	completed, err := state.Complete(ctx, "cmd_inflight_spawn", "outcome_unknown", store.Patch{FailureCode: "cut_off", FailureSummary: "a removal cut the operation off"})
	if err != nil || completed.BindingState != "removing" {
		t.Fatalf("completion after the cutoff = %+v, %v", completed, err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if result, reported := core.result("ctl_inflight"); !reported || result.Outcome != "cleaned" {
		t.Fatalf("result after the operation = %+v reported=%v", result, reported)
	} else if _, hasNative := nativeLink(result); hasNative {
		t.Fatalf("a no-effect removal reported a conversation: %+v", result)
	}
}

// A control that asked for deletion ends with the owner's final-partial
// result: the conversation is retained and deletion is unsupported.
func TestRemovalWithDeletionRequestedIsFinalPartial(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_delete_requested")
	core.controls = []ServiceControl{{ControlID: "ctl_delete", BindingID: b.ID, Options: json.RawMessage(`{"delete_native_session":true}`)}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	result, reported := core.result("ctl_delete")
	native, hasNative := nativeLink(result)
	if !reported || result.Outcome != "partial" || !hasNative || native.Action != "retain" || native.ItemState != "unsupported" || native.Reason != "native_delete_unsupported" || native.Subject != nil {
		t.Fatalf("result = %+v reported=%v", result, reported)
	}
}

// A control for a binding this manager never created proves no effect.
func TestRemovalOfAnUnknownBindingIsNoEffect(t *testing.T) {
	ctx := authorizedContext()
	manager, _, _, core := removalManager(t, ServiceControl{ControlID: "ctl_unknown", BindingID: "bnd_unknown", Options: keepRemoval})
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	result, reported := core.result("ctl_unknown")
	if _, hasNative := nativeLink(result); !reported || hasNative || result.Outcome != "cleaned" || len(result.Links) != 0 {
		t.Fatalf("result = %+v reported=%v", result, reported)
	}
}

// A lost report response is retried by control ID with the same frozen
// result; cleanup never runs again just to report.
func TestRemovalReportRetryKeepsTheFrozenResult(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_report_retry")
	core.controls = []ServiceControl{{ControlID: "ctl_retry", BindingID: b.ID, Options: keepRemoval}}
	core.reportErr = errors.New("connection reset")
	if err := manager.RunRemovalPass(ctx); err == nil {
		t.Fatal("a failed report was not surfaced")
	}
	control, _, err := state.BindingControl(ctx, "ctl_retry")
	if err != nil || control.State != "final" {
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
	ctx := authorizedContext()
	manager, state, holds, _ := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_restart_hold")
	if _, _, err := state.AdmitRemoval(ctx, "ctl_restart", b.ID, "dismissal", keepRemoval, nil); err != nil {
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
	return manager.Remove(authorizedContext(), RemoveRequest{CommandID: command, InputDigest: "digest-" + command,
		Input: operations.RemoveInput{BindingID: b.ID, ExpectedRevision: revision, Conversation: "keep"}})
}

// An operator remove is admitted at once and replays by command; a stale
// revision is refused. Its cleanup is local: nothing is reported to the core.
func TestOperatorRemoveAdmitsReplaysAndCleansUpLocally(t *testing.T) {
	ctx := authorizedContext()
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
	if err != nil || control.State != "released" || control.Source != "operator" {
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
	ctx := authorizedContext()
	manager, state, _, _ := removalManager(t)
	owners := newFakeControlOwnerClient()
	manager.owners = owners
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_handback"))
	if err != nil {
		t.Fatal(err)
	}
	acquisition := store.AcquisitionID(journal)
	claim := store.ControlClaim{EffectEpoch: 1, CommandID: journal.CommandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Worker",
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
	if err != nil || control.State != "released" {
		t.Fatalf("control = %+v, %v", control, err)
	}
}

// A recorded process group with no live controller (as after a manager
// crash) is terminated by its verified identity and proved absent.
func TestRemovalTerminatesARecordedProcessWithoutAController(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core := removalManager(t)
	manager.processObserver = nativeprocess.LocalObserver()
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_orphan_process"))
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	core.controls = []ServiceControl{{ControlID: "ctl_orphan", BindingID: binding.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if absent, err := manager.processObserver.Absent(identity); err != nil || !absent {
		t.Fatalf("recorded process group absent=%v err=%v", absent, err)
	}
	record, _, err := state.NativeProcess(ctx, binding.ID)
	if err != nil || !record.Exited {
		t.Fatalf("process record = %+v, %v", record, err)
	}
	if _, reported := core.result("ctl_orphan"); !reported {
		t.Fatal("the removal was not reported after termination")
	}
}

// retiringCore returns a current owner snapshot from retirement.
type retiringCore struct {
	*fakeControlCore
	owner *teamup.ControlOwner
}

func (core *retiringCore) RetireServiceBinding(ctx context.Context, bindingID string) (BindingRetirement, error) {
	if _, err := core.fakeControlCore.RetireServiceBinding(ctx, bindingID); err != nil {
		return BindingRetirement{}, err
	}
	return BindingRetirement{MemberID: "mem_00000000000000000000000004", ControlOwner: core.owner}, nil
}

// A control claim whose reply was lost is resolved from the retirement's
// owner snapshot: committed exactly for our acquisition, it is recorded;
// otherwise it is forgotten. A snapshot naming another binding is never used.
func TestRemovalReconcilesAGapClaimFromTheRetirementSnapshot(t *testing.T) {
	for _, committed := range []bool{true, false} {
		t.Run(map[bool]string{true: "committed", false: "not committed"}[committed], func(t *testing.T) {
			ctx := authorizedContext()
			manager, state, _, core := removalManager(t)
			binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_gap_claim"))
			if err != nil {
				t.Fatal(err)
			}
			acquisition := store.AcquisitionID(journal)
			claim := store.ControlClaim{EffectEpoch: 1, CommandID: journal.CommandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Worker",
				BindingID: binding.ID, AcquisitionID: acquisition, ExpectedRevision: binding.Revision}
			if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
				t.Fatal(err)
			}
			if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{}); err != nil {
				t.Fatal(err)
			}
			snapshot := teamup.ControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: binding.ID, AcquisitionID: acquisition, Revision: binding.Revision + 1}
			if !committed {
				snapshot.BindingID = "bnd_some_other_binding"
			}
			manager.controlCore = &retiringCore{fakeControlCore: core, owner: &snapshot}
			if _, _, err := state.AdmitRemoval(ctx, "ctl_gap", binding.ID, "dismissal", keepRemoval, nil); err != nil {
				t.Fatal(err)
			}
			if err := manager.RunRemovalPass(ctx); err != nil {
				t.Fatal(err)
			}
			after, err := state.Get(ctx, binding.ID)
			if err != nil || after.PendingControlClaim != nil {
				t.Fatalf("pending claim after retirement = %+v, %v", after.PendingControlClaim, err)
			}
			if committed != (after.ControlOwner != nil && after.ControlOwner.AcquisitionID == acquisition) {
				t.Fatalf("committed=%v owner=%+v", committed, after.ControlOwner)
			}
		})
	}
}

// An operator removal hands the owner back only after the recorded process
// group is proved gone. A failed termination keeps the owner and records why.
func TestOperatorHandbackWaitsForProcessProof(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _ := removalManager(t)
	owners := newFakeControlOwnerClient()
	manager.owners = owners
	manager.processObserver = nativeprocess.LocalObserver()
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_handback_live"))
	if err != nil {
		t.Fatal(err)
	}
	acquisition := store.AcquisitionID(journal)
	claim := store.ControlClaim{EffectEpoch: 1, CommandID: journal.CommandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Worker",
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
	owners.owners["handback_live"] = teamup.ControlOwnerResult{MemberID: member, Owner: &wire}
	command := exec.Command("/bin/sleep", "300")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	// Reap promptly, as a real parent would, so termination can prove absence.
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
	if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error { return syscall.EPERM }
	current, err := state.Get(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	const controlID = "ctl_0123456789abcdefghjkmnpqrs"
	if outcome := operatorRemove(t, manager, "cmd_0123456789abcdefghjkmnpqrs", current, current.Revision); outcome.Terminal != "succeeded" {
		t.Fatalf("remove = %+v", outcome)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if owners.releaseCalls != 0 {
		t.Fatalf("owner handed back %d times while the process group survived", owners.releaseCalls)
	}
	view, err := state.BindingRemoval(ctx, binding.ID)
	if err != nil || view == nil || len(view.Controls) != 1 || view.Controls[0].State != "pending" ||
		view.Controls[0].PendingReason == nil || !strings.Contains(*view.Controls[0].PendingReason, "terminating the recorded process group") {
		t.Fatalf("removal view = %+v, %v", view, err)
	}
	// Once termination works, the proof completes and only then hands back.
	manager.processObserver = nativeprocess.LocalObserver()
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if owners.releaseCalls != 1 {
		t.Fatalf("release calls after proof = %d", owners.releaseCalls)
	}
	control, _, err := state.BindingControl(ctx, controlID)
	if err != nil || control.State != "released" || control.PendingReason != "" {
		t.Fatalf("control = %+v, %v", control, err)
	}
}

// A binding change that lands while the operator remove opens its hold makes
// the remove stale: no obligation is admitted and the hold is released.
func TestOperatorRemoveRefusesARevisionChangedDuringTheHold(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, _ := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_raced_remove")
	const controlID = "ctl_0123456789abcdefghjkmnpqrv"
	holds.onOpen = func(id string) {
		if id != controlHoldID(controlID) {
			return
		}
		if _, err := state.RecordControllerCleanupFailure(ctx, b.ID, b.Revision, "", "a concurrent operation changed the binding"); err != nil {
			t.Errorf("concurrent change: %v", err)
		}
	}
	outcome := operatorRemove(t, manager, "cmd_0123456789abcdefghjkmnpqrv", b, b.Revision)
	if outcome.Terminal == "succeeded" {
		t.Fatalf("stale remove succeeded: %+v", outcome)
	}
	if _, found, err := state.BindingControl(ctx, controlID); err != nil || found {
		t.Fatalf("stale remove admitted a control: %v %v", found, err)
	}
	if current, err := state.Get(ctx, b.ID); err != nil || current.BindingState == "removing" {
		t.Fatalf("stale remove fenced the binding: %+v %v", current, err)
	}
	holds.mu.Lock()
	defer holds.mu.Unlock()
	if holds.open[controlHoldID(controlID)] || !holds.released[controlHoldID(controlID)] {
		t.Fatalf("refused remove left its hold: open=%v released=%v", holds.open, holds.released)
	}
}

// During a server drain hold listing is refused but hold release is not, so
// a reported removal releases its own hold by ID.
func TestReportedRemovalReleasesItsHoldWithoutListing(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_drain_release")
	core.controls = []ServiceControl{{ControlID: "ctl_drain_release", BindingID: b.ID, Options: keepRemoval}}
	holds.mu.Lock()
	holds.failList = errors.New("server is stopping")
	holds.mu.Unlock()
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, reported := core.result("ctl_drain_release"); !reported {
		t.Fatal("the removal was not reported")
	}
	if holds.isOpen(controlHoldID("ctl_drain_release")) {
		t.Fatal("a reported removal kept its hold while listing was refused")
	}
}

// The exact hold release is a durable step: a failed release keeps the
// control reported with a recorded reason, the next pass retries it, and a
// restart never reopens a reported control's hold.
func TestRemovalHoldReleaseIsRetriedAndNeverReopened(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b := managedRemovalBinding(t, state, "cmd_release_retry")
	core.controls = []ServiceControl{{ControlID: "ctl_release_retry", BindingID: b.ID, Options: keepRemoval}}
	holds.mu.Lock()
	holds.failList = errors.New("server is stopping")
	holds.failRelease = 1
	holds.mu.Unlock()
	if err := manager.RunRemovalPass(ctx); err == nil || !strings.Contains(err.Error(), "release removal hold") {
		t.Fatalf("pass with a failed release = %v", err)
	}
	control, _, err := state.BindingControl(ctx, "ctl_release_retry")
	if err != nil || control.State != "reported" || !strings.Contains(control.PendingReason, "release removal hold") {
		t.Fatalf("control after a failed release = %+v, %v", control, err)
	}
	// A restart restores holds for open controls, but not this reported one.
	holds.mu.Lock()
	before := len(holds.events)
	holds.mu.Unlock()
	if err := manager.restoreWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	holds.mu.Lock()
	for _, event := range holds.events[before:] {
		if event == "open "+controlHoldID("ctl_release_retry") {
			t.Fatalf("restart reopened a reported control's hold: %v", holds.events[before:])
		}
	}
	holds.mu.Unlock()
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, _, err = state.BindingControl(ctx, "ctl_release_retry")
	if err != nil || control.State != "released" || control.PendingReason != "" {
		t.Fatalf("control after the retry = %+v, %v", control, err)
	}
	if holds.isOpen(controlHoldID("ctl_release_retry")) {
		t.Fatal("the removal hold stayed open after the retried release")
	}
}

// committedLostRelease commits the first hold release and then loses its
// response, as a dropped connection would.
type committedLostRelease struct {
	*fakeHolds
	failed bool
}

func (f *committedLostRelease) ReleaseWorkHold(ctx context.Context, id string) (teamup.WorkHold, error) {
	hold, err := f.fakeHolds.ReleaseWorkHold(ctx, id)
	if err != nil {
		return hold, err
	}
	if !f.failed {
		f.failed = true
		return teamup.WorkHold{}, errors.New("DELETE committed, response lost")
	}
	return hold, nil
}

// A release that committed but lost its response survives a store reopen
// as reported with a reason; restore does not reopen the released hold, and
// the retry closes the control.
func TestCommittedHoldReleaseLostThenStoreReopen(t *testing.T) {
	ctx := authorizedContext()
	manager, _, holds, core := removalManager(t)
	path := filepath.Join(t.TempDir(), "restart.sqlite3")
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := openFixtureStore(ctx, path, "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	manager.store = state
	binding := managedRemovalBinding(t, state, "cmd_committed_release")
	const controlID = "ctl_committed_release"
	core.controls = []ServiceControl{{ControlID: controlID, BindingID: binding.ID, Options: keepRemoval}}
	holds.failList = errors.New("server is stopping")
	manager.holds.client = &committedLostRelease{fakeHolds: holds}
	if err := manager.RunRemovalPass(ctx); err == nil {
		t.Fatal("the lost release response was not surfaced")
	}
	if holds.isOpen(controlHoldID(controlID)) {
		t.Fatal("the release did not commit")
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	if state, err = openFixtureStore(ctx, path, "prj_0123456789abcdefghjkmnpqrs"); err != nil {
		t.Fatal(err)
	}
	manager.store = state
	control, found, err := state.BindingControl(ctx, controlID)
	if err != nil || !found || control.State != "reported" || control.PendingReason == "" {
		t.Fatalf("reopened control = %+v %v %v", control, found, err)
	}
	holds.mu.Lock()
	before := len(holds.events)
	holds.mu.Unlock()
	if err := manager.restoreWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	holds.mu.Lock()
	for _, event := range holds.events[before:] {
		if event == "open "+controlHoldID(controlID) {
			t.Errorf("restore reopened the released hold: %v", holds.events[before:])
		}
	}
	holds.mu.Unlock()
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if control, _, err = state.BindingControl(ctx, controlID); err != nil || control.State != "released" || control.PendingReason != "" {
		t.Fatalf("control after the retry = %+v %v", control, err)
	}
}

// Preemption: a hung operation never blocks a dismissal. The removal pass
// cancels the cut-off operation's context; the operation ends outcome_unknown
// with code cut_off (never success); the removal then proves and reports.
func TestRemovalPreemptsAHungOperation(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, core := removalManager(t)
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_hung_spawn"))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	finished := make(chan service.Outcome, 1)
	go func() {
		finished <- manager.runTracked(ctx, journal.CommandID, func(ctx context.Context) service.Outcome {
			close(started)
			<-ctx.Done() // a native call that only ends when cancelled
			return service.Outcome{Terminal: "succeeded"}
		})
	}()
	<-started
	core.controls = []ServiceControl{{ControlID: "ctl_preempt", BindingID: b.ID, Options: keepRemoval}}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var outcome service.Outcome
	select {
	case outcome = <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the removal did not cancel the hung operation")
	}
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "cut_off" {
		t.Fatalf("cut-off operation outcome = %+v", outcome)
	}
	if j, _, _ := state.Journal(ctx, journal.CommandID); j.Terminal != "outcome_unknown" || j.FailureCode != "cut_off" {
		t.Fatalf("cut-off journal = %+v", j)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, reported := core.result("ctl_preempt"); !reported {
		t.Fatal("the removal did not finish after the operation returned")
	}
	if holds.isOpen(controlHoldID("ctl_preempt")) {
		t.Fatal("the finished removal kept its hold")
	}
}
