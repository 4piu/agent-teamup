package manager

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// orderedCancelCore adds the record-cancel finalizer to the fake core and
// keeps one ordered log of what reached it.
type orderedCancelCore struct {
	*fakeControlCore
	logMu   sync.Mutex
	events  []string
	records []teamup.CancelRecord
	// attempts are every cleanup report sent, including ones answered with an error.
	attempts []teamup.CleanupReport
}

func (core *orderedCancelCore) RecordCancel(_ context.Context, record teamup.CancelRecord) error {
	core.logMu.Lock()
	defer core.logMu.Unlock()
	core.events = append(core.events, "record")
	core.records = append(core.records, record)
	return nil
}

func (core *orderedCancelCore) ReportControlCleanup(ctx context.Context, controlID string, report teamup.CleanupReport) (string, error) {
	core.logMu.Lock()
	core.events = append(core.events, "report:"+report.Kind+":"+report.Outcome)
	core.attempts = append(core.attempts, report)
	core.logMu.Unlock()
	return core.fakeControlCore.ReportControlCleanup(ctx, controlID, report)
}

// A not-applicable cancel names its obligation in the record, and the core
// learns its cleanup (immediately final, no links) only after that record.
// The hold ends with the acknowledged report, and no spawn proof is sent.
func TestNotApplicableCancelRecordsItsObligationThenReportsAndReleases(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, base := removalManager(t)
	core := &orderedCancelCore{fakeControlCore: base}
	manager.controlCore = core
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_spawn_na_report"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{FailureCode: "failed", FailureSummary: "definite failure"}); err != nil {
		t.Fatal(err)
	}
	outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: journal.CommandID}})
	result, _ := outcome.Result.(map[string]any)
	controlID, _ := result["control_id"].(string)
	if result["decision"] != "not_applicable" || !outcome.CoreCompletes {
		t.Fatalf("cancel = %+v", outcome)
	}
	if len(core.records) != 1 || core.records[0].Decision != "not_applicable" || core.records[0].Obligation == nil ||
		*core.records[0].Obligation != (teamup.ObligationHandover{ID: controlID, Revision: 1, HoldID: store.ControlHoldID(controlID)}) {
		t.Fatalf("record-cancel = %+v", core.records)
	}
	if !holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatal("the not-applicable cancel's hold was released before its report")
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(core.events, ","); got != "record,report:cancel:not_applicable" {
		t.Fatalf("order of what reached the core = %s", got)
	}
	report, _ := core.result(controlID)
	if report.Kind != "cancel" || report.Revision != 1 || report.Outcome != "not_applicable" || len(report.Links) != 0 || report.Key != "rpt_ctl_"+controlID+"_r1" {
		t.Fatalf("report = %+v", report)
	}
	if holds.isOpen(store.ControlHoldID(controlID)) {
		t.Fatal("the hold outlived the acknowledged report")
	}
	for _, sent := range base.reports {
		t.Fatalf("a not-applicable cancel sent a command report: %+v", sent)
	}
}

// The admitted cancel reports its cleanup after the record, and the spawn's
// cancellation proof still follows; the cancel command itself is never
// reported as an ordinary result.
func TestAdmittedCancelReportsCleanupAfterTheRecordAndKeepsTheSpawnProof(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, base := removalManager(t)
	core := &orderedCancelCore{fakeControlCore: base}
	manager.controlCore = core
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_spawn_admitted_report"))
	if err != nil {
		t.Fatal(err)
	}
	outcome := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: journal.CommandID}})
	result, _ := outcome.Result.(map[string]any)
	controlID, _ := result["control_id"].(string)
	if result["decision"] != "admitted" || !outcome.CoreCompletes {
		t.Fatalf("cancel = %+v", outcome)
	}
	if _, err := state.Complete(ctx, journal.CommandID, "outcome_unknown", store.Patch{FailureCode: "cut_off", FailureSummary: "cancelled"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(core.events, ","); got != "record,report:cancel:cleaned" {
		t.Fatalf("order of what reached the core = %s", got)
	}
	if core.records[0].Obligation == nil || core.records[0].Decision != "admitted" {
		t.Fatalf("record-cancel = %+v", core.records)
	}
	report, _ := core.result(controlID)
	if report.Kind != "cancel" || report.Outcome != "cleaned" || report.Revision != 1 {
		t.Fatalf("report = %+v", report)
	}
	if len(base.reports) != 1 || base.reports[0].Kind != "cancellation" || base.reportedTo[0] != journal.CommandID {
		t.Fatalf("command reports = %+v to %v", base.reports, base.reportedTo)
	}
}

// Refusals where no decision can be recorded still end the cancel command
// with an ordinary failed report: the core never completes it.
func TestCancelRefusalsBeforeAnyRecordAreReportedFailed(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, base := removalManager(t)
	manager.controlCore = &orderedCancelCore{fakeControlCore: base}
	b, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_spawn_refused_report"))
	if err != nil {
		t.Fatal(err)
	}
	notFound := manager.Cancel(ctx, CancelRequest{CommandID: "cmd_0123456789abcdefghjkmnpqrs", Input: operations.CancelInput{BindingID: b.ID, CommandID: "cmd_unknown_target"}})
	if notFound.Terminal != "failed" || notFound.Code != "binding_not_found" || notFound.CoreCompletes {
		t.Fatalf("unknown target = %+v", notFound)
	}
	first := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: journal.CommandID}})
	if first.Terminal != "succeeded" || !first.CoreCompletes {
		t.Fatalf("admitted = %+v", first)
	}
	conflict := manager.Cancel(ctx, CancelRequest{CommandID: cancelCommandID, Input: operations.CancelInput{BindingID: b.ID, CommandID: "cmd_another_target"}})
	if conflict.Terminal != "failed" || conflict.Code != "invalid_command" || conflict.CoreCompletes {
		t.Fatalf("a different request under the same cancel = %+v", conflict)
	}
}

// A report that failed to reach the core is rebuilt from the journal and sent
// again under the same key with the same body, so a restart or a lost answer
// can never produce a second, different result for the revision.
func TestCleanupReportIsRebuiltIdenticallyAfterAFailedSend(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, base := removalManager(t)
	core := &orderedCancelCore{fakeControlCore: base}
	manager.controlCore = core
	b := managedRemovalBinding(t, state, "cmd_report_rebuild")
	core.controls = []ServiceControl{{ControlID: "ctl_rebuild", BindingID: b.ID, Options: keepRemoval}}
	base.reportErr = errConnectionReset
	_ = manager.RunRemovalPass(ctx)
	if _, reported := core.result("ctl_rebuild"); reported {
		t.Fatal("a failed send stored a result")
	}
	base.reportErr = nil
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(core.attempts) < 2 || core.attempts[0].Key != core.attempts[len(core.attempts)-1].Key ||
		!equalReports(core.attempts[0], core.attempts[len(core.attempts)-1]) {
		t.Fatalf("attempts differ: %+v", core.attempts)
	}
	control, _, _ := state.BindingControl(ctx, "ctl_rebuild")
	if control.State != "released" {
		t.Fatalf("control = %+v", control)
	}
}

func equalReports(a, b teamup.CleanupReport) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func dismissalDeleting(controlID, bindingID string) ServiceControl {
	return ServiceControl{ControlID: controlID, BindingID: bindingID, Options: json.RawMessage(`{"delete_native_session":true}`)}
}

// A dismissal that asked for the conversation's deletion reports the
// deleted item with no subject once the route proved the absence.
func TestProvedDeleteIsReportedAsADeletedItem(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core, runtime := disposalManager(t, true)
	runtime.proves = []bool{true}
	b := ownedCodexWorker(t, state, "cmd_report_deleted")
	core.controls = []ServiceControl{dismissalDeleting("ctl_report_deleted", b.ID)}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	report, reported := core.result("ctl_report_deleted")
	native, hasNative := nativeLink(report)
	if !reported || report.Kind != "dismissal" || report.Outcome != "cleaned" || !hasNative ||
		native.Action != "delete" || native.Disposition != "satisfied" || native.ItemState != "deleted" || native.Subject != nil || native.Reason != "" {
		t.Fatalf("report = %+v", report)
	}
}

// A definite no-effect is reported on the delete link, partial.
func TestDefiniteNoEffectDeleteIsReportedAsNotPerformed(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core, runtime := disposalManager(t, true)
	runtime.effects = []error{ErrDispositionNotPerformed}
	b := ownedCodexWorker(t, state, "cmd_report_not_performed")
	core.controls = []ServiceControl{dismissalDeleting("ctl_report_not_performed", b.ID)}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	report, reported := core.result("ctl_report_not_performed")
	native, hasNative := nativeLink(report)
	if !reported || report.Outcome != "partial" || !hasNative || native.Action != "delete" || native.Disposition != "not_performed" ||
		native.ItemState != "not_performed" || native.Reason == "" || native.Subject != nil {
		t.Fatalf("report = %+v", report)
	}
}

// A requested delete the harness route cannot perform keeps the conversation:
// the retain link names the refusal and the report is partial, never claiming
// the effect.
func TestRefusedDeleteIsReportedOnTheRetainLink(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, core, runtime := disposalManager(t, false)
	b := ownedCodexWorker(t, state, "cmd_report_refused")
	core.controls = []ServiceControl{dismissalDeleting("ctl_report_refused", b.ID)}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	report, reported := core.result("ctl_report_refused")
	native, hasNative := nativeLink(report)
	if !reported || report.Outcome != "partial" || !hasNative || native.Action != "retain" || native.Disposition != "satisfied" ||
		native.ItemState != "unsupported" || native.Reason != "native_delete_unsupported" || native.Subject != nil || len(runtime.stores) != 0 {
		t.Fatalf("report = %+v launches=%d", report, len(runtime.stores))
	}
}

// An archive or delete request with no exact store scope is journaled as a
// non-fencing request that was not performed, and reported as a native item
// with the requested action, no subject and its reason: unsupported when the
// route has no verified support, refused otherwise. The outcome is partial.
func TestRequestWithoutAnExactConversationIsReportedAsNotPerformed(t *testing.T) {
	for _, test := range []struct {
		name      string
		supported bool
		state     string
		reason    string
	}{
		{"no verified route", false, "unsupported", "native_delete_unsupported"},
		{"verified route, unknown scope", true, "refused", store.ErrStoreScopeUnknown.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := authorizedContext()
			manager, state, _, core := removalManager(t)
			state.SetDispositionSupport(func(string, string) bool { return test.supported })
			b, _, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_report_unscoped"))
			if err != nil {
				t.Fatal(err)
			}
			if err := state.Advance(ctx, "cmd_report_unscoped", "reserved", "thread_start_requested"); err != nil {
				t.Fatal(err)
			}
			if err := state.SetNativeIdentity(ctx, "cmd_report_unscoped", "codex", "thread-unscoped"); err != nil {
				t.Fatal(err)
			}
			member := "member-unscoped"
			if _, err := state.Complete(ctx, "cmd_report_unscoped", "succeeded", store.Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}); err != nil {
				t.Fatal(err)
			}
			core.controls = []ServiceControl{dismissalDeleting("ctl_report_unscoped", b.ID)}
			if err := manager.RunRemovalPass(ctx); err != nil {
				t.Fatal(err)
			}
			report, reported := core.result("ctl_report_unscoped")
			native, hasNative := nativeLink(report)
			if !reported || report.Outcome != "partial" || !hasNative || native.Action != "delete" || native.Disposition != "not_performed" ||
				native.ItemState != test.state || native.Reason != test.reason || native.Subject != nil {
				t.Fatalf("report = %+v", report)
			}
		})
	}
}

var errConnectionReset = &teamup.ResponseError{Status: 503, Code: "service_unavailable", Message: "connection reset"}
