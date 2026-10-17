package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const (
	reconcileThread = "0199a213-81c0-7800-8aa1-bbab2a035a53"
	capturedStore   = "/fixture/captured-codex-home"
)

// inspectionRuntime launches scripted read-only inspections. It has no
// effect method at all: an observation cannot submit native work.
type inspectionRuntime struct {
	CodexRuntime
	t        *testing.T
	observer nativeprocess.Observer
	mu       sync.Mutex
	threads  []codex.Thread
	launches int
	reads    int
	readErr  error
	stores   []string
	current  string
}

// NativeStore is the store the runtime would launch against now.
func (runtime *inspectionRuntime) NativeStore() string { return runtime.current }

func (runtime *inspectionRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}

func (runtime *inspectionRuntime) LaunchInspection(_ context.Context, _ config.Profile, nativeStore string) (CodexInspection, error) {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.launches++
	runtime.stores = append(runtime.stores, nativeStore)
	if err := os.MkdirAll(filepath.Join(runtime.observer.ProcRoot, "301"), 0o700); err != nil {
		runtime.t.Fatal(err)
	}
	writeControllerStat(runtime.t, runtime.observer, 900)
	return &scriptedInspection{runtime: runtime, done: make(chan struct{})}, nil
}

type scriptedInspection struct {
	runtime *inspectionRuntime
	done    chan struct{}
	once    sync.Once
}

func (inspection *scriptedInspection) Close(context.Context) error {
	inspection.once.Do(func() { close(inspection.done) })
	return nil
}
func (inspection *scriptedInspection) Done() <-chan struct{} { return inspection.done }
func (inspection *scriptedInspection) ProcessID() int        { return 301 }
func (inspection *scriptedInspection) Preflight(context.Context, codex.PreflightOptions) (codex.PreflightObservation, error) {
	return codex.PreflightObservation{}, nil
}
func (inspection *scriptedInspection) Read(context.Context, string, bool) (codex.Thread, error) {
	runtime := inspection.runtime
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.reads++
	if runtime.readErr != nil {
		return codex.Thread{}, runtime.readErr
	}
	thread := runtime.threads[0]
	if len(runtime.threads) > 1 {
		runtime.threads = runtime.threads[1:]
	}
	return thread, nil
}

type recordingReports struct {
	mu      sync.Mutex
	sent    []teamup.Report
	failing int
	// application is the receipt answered; "applied" when empty.
	application string
}

func (reports *recordingReports) ReportResult(_ context.Context, _ string, report teamup.Report) (string, error) {
	reports.mu.Lock()
	defer reports.mu.Unlock()
	reports.sent = append(reports.sent, report)
	if reports.failing > 0 {
		reports.failing--
		return "", errors.New("core unavailable")
	}
	if reports.application != "" {
		return reports.application, nil
	}
	return "applied", nil
}

func reconcileManager(t *testing.T) (*NativeManager, *store.Store, *fakeHolds, *inspectionRuntime, *recordingReports) {
	t.Helper()
	manager, state, holds := holdsTestManager(t)
	manager.processObserver = processObserverFixture(t)
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error {
		return os.RemoveAll(filepath.Join(manager.processObserver.ProcRoot, "301"))
	}
	runtime := &inspectionRuntime{t: t, observer: manager.processObserver}
	manager.runtime = runtime
	// Every attempt is due at once; backoff timing itself is pinned separately.
	manager.config = config.Document{ReconciliationInitialBackoff: "1ns", ReconciliationMaxBackoff: "1ns"}
	reports := &recordingReports{}
	manager.reportSender = reports
	return manager, state, holds, runtime, reports
}

// lostEnroll leaves a Codex enroll outcome_unknown after its onboarding
// turn was submitted and its member recorded.
func lostEnroll(t *testing.T, state *store.Store, command string) store.Binding {
	t.Helper()
	ctx := authorizedContext()
	profile := config.Profile{Adapter: config.CodexAdapterID, CodexBinary: "/usr/bin/codex", Model: "fixture-model", ReasoningEffort: "low", Sandbox: "danger-full-access"}
	account := "sha256:" + testDigest("reconcile-account")
	snapshot, err := encodeCodexProfileSnapshot(profile, account, capturedStore)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _, err := state.CreateEnroll(store.WithCoreAuthority(ctx, 2), store.EnrollRequest{CommandID: command, InputDigest: testDigest(command), ProfileID: "default",
		AdapterID: config.CodexAdapterID, AdapterVersion: config.CodexPinnedVersion, SubjectNamespace: codex.SubjectNamespace,
		ProfileSnapshot: snapshot, NativeLocator: reconcileThread, RequestedSettings: requestedSettings(profile, account)})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{"reserved", "resume_requested"}, {"resume_requested", "resume_observed"}} {
		if err := state.Advance(ctx, command, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.RecordCorrelation(ctx, command, "resume_observed", "onboarding_requested", "teamup-onboarding:"+command); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordMemberEvidence(ctx, command, "mem_00000000000000000000000009"); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, command, "outcome_unknown", store.Patch{FailureCode: "state_unknown", FailureSummary: "the onboarding reply was lost"}); err != nil {
		t.Fatal(err)
	}
	return b
}

func onboardingThread(command, status string) codex.Thread {
	items := json.RawMessage(`[{"type":"userMessage","clientId":"teamup-onboarding:` + command + `"}]`)
	return codex.Thread{ID: reconcileThread, Status: codex.ThreadStatus{Type: "idle"}, Turns: []codex.Turn{{ID: "turn-1", Status: status, Items: items}}}
}

// absent → present → running → completed: the record stays pending, with
// no resubmission, until the correlated turn completes; then it is proved
// once and its own report is sent beside the unknown report.
func TestReconcileOnboardingStaysPendingUntilTheTurnCompletes(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, runtime, reports := reconcileManager(t)
	const command = "cmd_reconcile_onboarding"
	lostEnroll(t, state, command)
	runtime.threads = []codex.Thread{{ID: reconcileThread, Status: codex.ThreadStatus{Type: "idle"}}, onboardingThread(command, "inProgress"), onboardingThread(command, "completed")}
	for pass := 0; pass < 2; pass++ {
		manager.ReconcilePass(ctx)
		record, _, _ := state.OperationReconciliation(ctx, command)
		if record.State != store.ReconcilePending {
			t.Fatalf("pass %d: %+v", pass, record)
		}
	}
	manager.ReconcilePass(ctx)
	record, _, err := state.OperationReconciliation(ctx, command)
	if err != nil || record.State != store.ReconcileResolved || record.Classification != store.ProvedSuccess {
		t.Fatalf("record = %+v %v", record, err)
	}
	var evidence map[string]any
	if err := json.Unmarshal(record.Evidence, &evidence); err != nil || evidence["turn_id"] != "turn-1" || evidence["member_id"] != "mem_00000000000000000000000009" {
		t.Fatalf("evidence = %s %v", record.Evidence, err)
	}
	if runtime.launches != 3 || runtime.reads != 3 {
		t.Fatalf("launches=%d reads=%d", runtime.launches, runtime.reads)
	}
	manager.ReconcilePass(ctx)
	tuples, _ := state.CommandReports(ctx, command)
	if len(tuples) != 2 || tuples[0].Kind != "ordinary" || tuples[0].Body.Terminal != "outcome_unknown" ||
		tuples[1].Kind != "reconciliation" || tuples[1].Body.Terminal != "succeeded" || tuples[1].EffectEpoch != 2 {
		t.Fatalf("tuples = %+v", tuples)
	}
	for _, tuple := range tuples {
		if tuple.State != "acknowledged" {
			t.Fatalf("tuple %s not acknowledged", tuple.Key)
		}
	}
	if len(reports.sent) != 2 || reports.sent[1].EffectAuthority == nil || reports.sent[1].EffectAuthority.Epoch != 2 {
		t.Fatalf("sent = %+v", reports.sent)
	}
	for id, open := range holds.open {
		if open {
			t.Fatalf("hold %s left open", id)
		}
	}
}

// A failed onboarding turn proves the command failed, never that nothing
// happened.
func TestReconcileFailedOnboardingIsProvedFailure(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, runtime, _ := reconcileManager(t)
	const command = "cmd_reconcile_failed_turn"
	lostEnroll(t, state, command)
	runtime.threads = []codex.Thread{onboardingThread(command, "interrupted")}
	manager.ReconcilePass(ctx)
	record, _, _ := state.OperationReconciliation(ctx, command)
	if record.Classification != store.ProvedFailure {
		t.Fatalf("record = %+v", record)
	}
	tuples, _ := state.CommandReports(ctx, command)
	if len(tuples) != 2 || tuples[1].Body.Terminal != "failed" || tuples[1].Body.Code != "onboarding_interrupted" {
		t.Fatalf("tuples = %+v", tuples)
	}
}

// A removal admitted while a read is in flight wins: the observation is
// kept only as late evidence, no proof is applied, and a cancel finds no
// local terminal.
func TestReconcileCutoffDuringTheReadKeepsLateEvidence(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, runtime, _ := reconcileManager(t)
	const command = "cmd_reconcile_cut"
	b := lostEnroll(t, state, command)
	runtime.threads = []codex.Thread{onboardingThread(command, "completed")}
	removed := false
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error {
		if !removed {
			removed = true
			if _, _, err := state.AdmitRemoval(ctx, "ctl_reconcile_cut", b.ID, "operator", keepRemoval, nil); err != nil {
				t.Fatal(err)
			}
		}
		return os.RemoveAll(filepath.Join(manager.processObserver.ProcRoot, "301"))
	}
	manager.ReconcilePass(ctx)
	record, _, _ := state.OperationReconciliation(ctx, command)
	if record.State != store.ReconcileSuperseded || record.Classification != "" || len(record.Evidence) == 0 {
		t.Fatalf("record = %+v", record)
	}
	if tuples, _ := state.CommandReports(ctx, command); len(tuples) != 1 {
		t.Fatalf("a cut-off observation wrote a proof report: %+v", tuples)
	}
}

// An inspection whose hold is refused launches nothing and closes as never
// launched; the record stays pending with its reason.
func TestReconcileRefusedInspectionHoldLaunchesNothing(t *testing.T) {
	ctx := authorizedContext()
	manager, state, holds, runtime, _ := reconcileManager(t)
	const command = "cmd_reconcile_refused"
	lostEnroll(t, state, command)
	runtime.threads = []codex.Thread{onboardingThread(command, "completed")}
	holds.failOpen = errors.New("server draining")
	manager.ReconcilePass(ctx)
	if runtime.launches != 0 {
		t.Fatalf("launched %d inspections without a hold", runtime.launches)
	}
	record, _, _ := state.OperationReconciliation(ctx, command)
	if record.State != store.ReconcilePending || record.Attempts != 1 {
		t.Fatalf("record = %+v", record)
	}
	open, err := state.OpenInspections(ctx)
	if err != nil || len(open) != 0 {
		t.Fatalf("open inspections = %+v %v", open, err)
	}
}

// Report retries have their own schedule: with the core unavailable, a
// blocked record's unknown report keeps retrying across passes.
func TestReconcileReportsRetryIndependentlyOfObservation(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _, reports := reconcileManager(t)
	_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_reconcile_blocked"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{FailureCode: "state_unknown", FailureSummary: "lost before any locator"}); err != nil {
		t.Fatal(err)
	}
	record, _, _ := state.OperationReconciliation(ctx, j.CommandID)
	if record.State != store.ReconcileBlocked || record.Reason == "" {
		t.Fatalf("record = %+v", record)
	}
	reports.failing = 2
	for pass := 0; pass < 3; pass++ {
		manager.ReconcilePass(ctx)
	}
	tuple, _, _ := state.OrdinaryReport(ctx, j.CommandID)
	if len(reports.sent) != 3 || tuple.State != "acknowledged" || tuple.Attempts != 2 {
		t.Fatalf("sent=%d tuple=%+v", len(reports.sent), tuple)
	}
}

// Claude and the ACP routes cannot observe: the record is blocked with a
// named reason and no inspection is ever launched.
func TestReconcileUnsupportedRouteIsBlocked(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, runtime, _ := reconcileManager(t)
	request := holdsSpawn("cmd_reconcile_claude")
	request.AdapterID = config.ClaudeAdapterID
	_, j, _, err := state.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{FailureCode: "state_unknown", FailureSummary: "lost"}); err != nil {
		t.Fatal(err)
	}
	manager.ReconcilePass(ctx)
	record, _, _ := state.OperationReconciliation(ctx, j.CommandID)
	if record.State != store.ReconcileBlocked || record.Reason != store.ReasonObservationUnsupported || runtime.launches != 0 {
		t.Fatalf("record = %+v launches=%d", record, runtime.launches)
	}
}

// Backoff doubles and saturates without overflow.
func TestBackoffDelaySaturates(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: 5 * time.Second, 1: 10 * time.Second, 6: 320 * time.Second, 7: 10 * time.Minute, 1000: 10 * time.Minute} {
		if got := backoffDelay(attempts, 5*time.Second, 10*time.Minute); got != want {
			t.Fatalf("attempts %d: %v, want %v", attempts, got, want)
		}
	}
	if got := backoffDelay(80, time.Duration(1<<62), time.Duration(1<<62)); got != time.Duration(1<<62) {
		t.Fatalf("saturated delay = %v", got)
	}
}

// Configure and stop-task observations record what is seen, never the old
// call's causation: both resolve unresolved, and a missing stop-task turn
// is looked for again.
func TestReconcileSettingsAndStopTaskObservationsAreUnresolved(t *testing.T) {
	model, effort := "luna", "low"
	requested := store.Settings{Model: &model, ReasoningEffort: &effort}
	record := store.Reconciliation{Target: store.ReconciliationTarget{CorrelationKey: "turn-9", RequestedSettings: &requested}}
	thread := codex.Thread{ID: reconcileThread, Model: &model, ReasoningEffort: &effort, Turns: []codex.Turn{{ID: "turn-9", Status: "interrupted"}}}
	settings, err := observeCodexSettings(record, thread)
	if err != nil || settings.classification != store.Unresolved || settings.report != nil {
		t.Fatalf("matching settings = %+v %v", settings, err)
	}
	stop, err := observeCodexStopTask(record, thread)
	if err != nil || stop.classification != store.Unresolved || stop.report != nil {
		t.Fatalf("interrupted target turn = %+v %v", stop, err)
	}
	thread.Turns = nil
	if missing, err := observeCodexStopTask(record, thread); err != nil || missing.classification != "" || missing.retryReason == "" {
		t.Fatalf("missing target turn = %+v %v", missing, err)
	}
}

// The exact captured store decides every read: after the runtime's store
// changed, the live controller (same locator and correlation) is not
// borrowed, the inspection launches against the captured store, and the
// proof's evidence names it. A binding with no recorded store is blocked.
func TestReconcileReadsOnlyTheCapturedStore(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, runtime, _ := reconcileManager(t)
	const command = "cmd_reconcile_store"
	b := lostEnroll(t, state, command)
	runtime.current = "/fixture/changed-codex-home"
	manager.controls = map[string]*managedControl{b.ID: {controller: nil}}
	if live := manager.liveCodexReader(ctx, store.ReconciliationTarget{BindingID: b.ID, NativeLocator: reconcileThread,
		ProfileSnapshot: b.ProfileSnapshot, NativeStore: capturedStore}); live != nil {
		t.Fatal("a live controller in another store was borrowed")
	}
	runtime.threads = []codex.Thread{onboardingThread(command, "completed")}
	manager.ReconcilePass(ctx)
	record, _, _ := state.OperationReconciliation(ctx, command)
	var evidence map[string]any
	_ = json.Unmarshal(record.Evidence, &evidence)
	if record.Classification != store.ProvedSuccess || len(runtime.stores) != 1 || runtime.stores[0] != capturedStore || evidence["native_store"] != capturedStore {
		t.Fatalf("record=%+v stores=%v", record, runtime.stores)
	}
	_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_reconcile_no_store"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, j.CommandID, "outcome_unknown", store.Patch{FailureCode: "state_unknown", FailureSummary: "lost"}); err != nil {
		t.Fatal(err)
	}
	if record, _, _ := state.OperationReconciliation(ctx, j.CommandID); record.State != store.ReconcileBlocked || record.Reason != store.ReasonStoreUnknown {
		t.Fatalf("no-store record = %+v", record)
	}
}
