package manager

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"strings"
)

type reviewB5R2ClosingRuntime struct {
	*inspectionRuntime
	closes int
}
type reviewB5R2ClosingInspection struct {
	CodexInspection
	runtime *reviewB5R2ClosingRuntime
}

func (r *reviewB5R2ClosingRuntime) LaunchInspection(ctx context.Context, p config.Profile, store string) (CodexInspection, error) {
	i, err := r.inspectionRuntime.LaunchInspection(ctx, p, store)
	if i == nil {
		return nil, err
	}
	return &reviewB5R2ClosingInspection{i, r}, err
}
func (i *reviewB5R2ClosingInspection) Close(ctx context.Context) error {
	i.runtime.closes++
	return i.CodexInspection.Close(ctx)
}
func TestReviewB5R2CaptureFailureDoesNotCloseOutsideReservation(t *testing.T) {
	ctx := authorizedContext()
	m, s, _, runtime, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_r2_unreserved_close"
	lostEnroll(t, s, cmd)
	r, _, _ := s.OperationReconciliation(ctx, cmd)
	wrapped := &reviewB5R2ClosingRuntime{inspectionRuntime: runtime}
	m.runtime = wrapped
	m.processObserver.BootIDPath = filepath.Join(t.TempDir(), "missing-boot-id")
	if err := m.withCodexInspection(ctx, r, func(CodexInspection) error { return nil }); err == nil {
		t.Fatal("expected capture failure")
	}
	if wrapped.closes != 0 {
		t.Fatalf("capture failure invoked potentially signalling Close %d times with no exact-process stop reservation", wrapped.closes)
	}
}

func TestReviewB5R2FailedLaunchIdentityRemainsRetryable(t *testing.T) {
	ctx := authorizedContext()
	m, s, _, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_r2_launch_identity"
	lostEnroll(t, s, cmd)
	r, _, err := s.OperationReconciliation(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.BeginInspection(ctx, cmd, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.MarkInspectionLaunching(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	id, err := m.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	stops := 0
	m.processObserver.SignalGroup = func(int, syscall.Signal) error { stops++; return errors.New("scripted stop failed") }
	// This is also the production FailedLaunchIdentity path: the launcher
	// returns an exact identity but no usable inspection controller.
	m.finishInspection(ctx, a.ID, &id, nil)
	got, _, err := s.Inspection(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := stops
	m.retryInspection(ctx, got)
	if stops == before {
		t.Fatalf("known failed-launch identity lost from inspection retry: evidence=%s stops=%d", got.ProcessEvidence, stops)
	}
}

func TestReviewB5R2InspectionCleanupHasOwnDueWork(t *testing.T) {
	ctx := authorizedContext()
	m, s, _, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_r2_cleanup"
	lostEnroll(t, s, cmd)
	r, _, err := s.OperationReconciliation(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.BeginInspection(ctx, cmd, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(id)
	if err = s.MarkInspectionLaunched(ctx, a.ID, encoded); err != nil {
		t.Fatal(err)
	}
	if err = s.CloseInspection(ctx, a.ID, "unresolved"); err != nil {
		t.Fatal(err)
	}
	// A read can resolve the operation even though shutting down its
	// separately admitted inspection failed. Its report is acknowledged.
	if err = s.ApplyReconciliation(ctx, cmd, store.Unresolved, json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	report, _, err := s.OrdinaryReport(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AcknowledgeReport(ctx, report.Key, "applied"); err != nil {
		t.Fatal(err)
	}
	next, err := s.NextDue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if next.IsZero() {
		t.Fatal("unresolved inspection process is absent from NextDue: RunReconciler can sleep forever")
	}
}

func TestReviewB5R2ReportRecordedAfterTerminalNeedsWake(t *testing.T) {
	ctx, cancel := context.WithCancel(authorizedContext())
	defer cancel()
	m, s, _, _, sender := reconcileManager(t)
	done := make(chan struct{})
	go func() { defer close(done); m.RunReconciler(ctx) }()
	defer func() { cancel(); <-done }()
	// The idle manager has no due work; RecordReport is what the production
	// durableReports wrapper invokes AFTER runTracked has returned/signalled.
	time.Sleep(30 * time.Millisecond)
	if _, err := s.RecordReport(ctx, "cmd_review_b5_r2_late_report", 0, "ordinary", store.ReportBody{Terminal: "failed", Code: "refused", Summary: "pre-journal refusal"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(150 * time.Millisecond)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			sender.mu.Lock()
			n := len(sender.sent)
			sender.mu.Unlock()
			if n > 0 {
				return
			}
		case <-deadline:
			t.Fatal("RecordReport wrote due work but did not wake an idle reconciler; no HTTP retry")
		}
	}
}

// Ported from the service repros: the reconciler now owns every tuple's
// retry, including pre-journal reservation outcomes.

func pendingReservationReport(t *testing.T, state *store.Store, command string, unresolved bool) {
	t.Helper()
	ctx := store.WithCoreAuthority(authorizedContext(), 3)
	var attempt store.ReservationAttempt
	if _, _, err := state.ReserveBinding(ctx, store.BindingReservationRequest{CommandID: command, InputDigest: strings.Repeat("a", 64),
		Operation: "worker.spawn", ProfileID: "default", AdapterID: "codex-app-server", SubjectNamespace: "codex"}); err != nil {
		t.Fatal(err)
	}
	if unresolved {
		if err := state.RegisterReservation(ctx, command, "", 0); err != nil {
			t.Fatal(err)
		}
		var err error
		if attempt, err = state.AttemptReservation(ctx, command); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.FinishReservation(ctx, command, attempt, "interrupted", "fixture", nil); err != nil {
		t.Fatal(err)
	}
	reservation, _, err := state.BindingReservation(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	terminal := "failed"
	if reservation.State == "launch_unresolved" {
		terminal = "outcome_unknown"
	}
	kind := "ordinary"
	if terminal == "outcome_unknown" {
		kind = "reconciliation"
	}
	if _, err := state.RecordReport(ctx, command, reservation.CoreAuthorityEpoch, kind, store.ReportBody{Terminal: terminal, Code: "interrupted", Summary: "fixture"}); err != nil {
		t.Fatal(err)
	}
}

// F6: an uncertain pre-journal launch is persisted and sent as a
// reconciliation from the start, under its own key and with the reservation's
// evidence; no ordinary report goes first. Only the core's receipt for that key
// settles the reservation, and a recorded contradiction on a finished command
// is a receipt too and changes nothing locally.
func TestReviewB5R2UncertainPreJournalLaunchIsSentAsAReconciliationFromTheStart(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _, _ := reconcileManager(t)
	sender := &recordingReports{}
	manager.reportSender = sender
	pendingReservationReport(t, state, "cmd_review_b5_r2_no_receipt", true)
	manager.ReconcilePass(ctx)
	tuples, _ := state.CommandReports(ctx, "cmd_review_b5_r2_no_receipt")
	reservation, _, _ := state.BindingReservation(ctx, "cmd_review_b5_r2_no_receipt")
	if len(sender.sent) != 1 || sender.sent[0].Kind != "reconciliation" || sender.sent[0].Key != store.ReconciliationReportKey("cmd_review_b5_r2_no_receipt") ||
		sender.sent[0].Outcome != "outcome_unknown" || len(tuples) != 1 || tuples[0].Kind != "reconciliation" ||
		tuples[0].State != "acknowledged" || tuples[0].Application != "applied" || reservation.ReportPending {
		t.Fatalf("sent=%+v tuples=%+v reservation pending=%v", sender.sent, tuples, reservation.ReportPending)
	}
	if _, found, _ := state.OrdinaryReport(ctx, "cmd_review_b5_r2_no_receipt"); found {
		t.Fatal("an ordinary report was recorded for an uncertain launch")
	}
	contradicted := &recordingReports{application: "conflict_recorded"}
	manager.reportSender = contradicted
	pendingReservationReport(t, state, "cmd_review_b5_r2_finished", true)
	manager.ReconcilePass(ctx)
	tuples, _ = state.CommandReports(ctx, "cmd_review_b5_r2_finished")
	reservation, _, _ = state.BindingReservation(ctx, "cmd_review_b5_r2_finished")
	if len(contradicted.sent) != 1 || len(tuples) != 1 || tuples[0].State != "acknowledged" || tuples[0].Application != "conflict_recorded" || reservation.State != "launch_unresolved" {
		t.Fatalf("a recorded contradiction changed local state: sent=%d tuples=%+v reservation=%+v", len(contradicted.sent), tuples, reservation)
	}
}

// F5: a reservation outcome created after startup, whose live report failed,
// is retried by the reconciler's persisted schedule after a wake, with its
// captured epoch, and settles with its receipt.
func TestReviewB5R2NewReservationFailureArmsRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(authorizedContext())
	defer cancel()
	manager, state, _, _, _ := reconcileManager(t)
	sender := &recordingReports{failing: 2}
	manager.reportSender = sender
	done := make(chan struct{})
	go func() { defer close(done); manager.RunReconciler(ctx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(20 * time.Millisecond)
	pendingReservationReport(t, state, "cmd_review_b5_r2_reservation", false)
	deadline := time.Now().Add(2 * time.Second)
	for {
		reservation, _, _ := state.BindingReservation(authorizedContext(), "cmd_review_b5_r2_reservation")
		if !reservation.ReportPending {
			break
		}
		if time.Now().After(deadline) {
			sender.mu.Lock()
			t.Fatalf("reservation report never retried to a receipt: sends=%d", len(sender.sent))
		}
		time.Sleep(time.Millisecond)
	}
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.sent) != 3 || sender.sent[2].EffectAuthority == nil || sender.sent[2].EffectAuthority.Epoch != 3 {
		t.Fatalf("sent = %+v", sender.sent)
	}
}
