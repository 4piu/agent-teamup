package manager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestReviewB5StartupCannotInferNeverLaunched(t *testing.T) {
	ctx := context.Background()
	m, s, h, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_crash"
	lostEnroll(t, s, cmd)
	r, _, err := s.OperationReconciliation(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.BeginInspection(ctx, cmd, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.openHold(ctx, inspectionHoldID(a.ID)); err != nil {
		t.Fatal(err)
	}
	// Crash after exec.Start, before MarkInspectionLaunched. The launch is
	// marked possible durably before exec (adapted to the fix: without the
	// mark the row provably never launched, pinned below).
	if err = s.MarkInspectionLaunching(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	m.settleInterruptedInspections(ctx)
	got, _, err := s.Inspection(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "closed" || !h.isOpen(inspectionHoldID(a.ID)) {
		t.Fatalf("startup invented process absence: inspection=%+v hold=%v", got, h.isOpen(inspectionHoldID(a.ID)))
	}
}

func TestReviewB5CaptureFailureKeepsInspectionUnresolved(t *testing.T) {
	ctx := context.Background()
	m, s, h, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_capture"
	lostEnroll(t, s, cmd)
	r, _, _ := s.OperationReconciliation(ctx, cmd)
	// The scripted controller exists, but kernel identity cannot be captured.
	m.processObserver.BootIDPath = filepath.Join(t.TempDir(), "unreadable-boot")
	if err := m.withCodexInspection(ctx, r, func(CodexInspection) error { return nil }); err == nil {
		t.Fatal("expected capture failure")
	}
	open, err := s.OpenInspections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || !h.isOpen(inspectionHoldID(open[0].ID)) {
		t.Fatalf("capture failure was classified closed: open=%+v holds=%v", open, h.open)
	}
}

func TestReviewB5InspectionStopRespectsSharedReservation(t *testing.T) {
	ctx := context.Background()
	m, s, _, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_reserved_stop"
	lostEnroll(t, s, cmd)
	r, _, _ := s.OperationReconciliation(ctx, cmd)
	a, err := s.BeginInspection(ctx, cmd, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := m.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(identity)
	if err = s.MarkInspectionLaunched(ctx, a.ID, encoded); err != nil {
		t.Fatal(err)
	}
	c, _, _, err := s.AdmitControl(ctx, store.ControlRequest{ControlID: "ctl_review_b5_reserved", Source: "abandon", TargetCommandID: cmd, OperationVersion: 1, Options: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	key, _ := processResourceKey(identity)
	resource, err := s.LinkResource(ctx, c.ControlID, c.Revision, store.ResourceProcess, key, store.ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginAttempt(ctx, resource, store.ActionStop, "effect"); err != nil {
		t.Fatal(err)
	}
	signals := 0
	m.processObserver.SignalGroup = func(int, syscall.Signal) error {
		signals++
		return os.RemoveAll(filepath.Join(m.processObserver.ProcRoot, "301"))
	}
	m.finishInspection(ctx, a.ID, &identity, nil)
	if signals != 0 {
		t.Fatalf("inspection shutdown bypassed the coordinator: %d signals while another exact stop is in_flight", signals)
	}
}

func TestReviewB5LateInspectionHandleGetsDurableFence(t *testing.T) {
	ctx := context.Background()
	m, s, _, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_late"
	lostEnroll(t, s, cmd)
	r, _, _ := s.OperationReconciliation(ctx, cmd)
	a, err := s.BeginInspection(ctx, cmd, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	c, _, _, err := s.AdmitControl(ctx, store.ControlRequest{ControlID: "ctl_review_b5_late", Source: "abandon", TargetCommandID: cmd, OperationVersion: 1, Options: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	links, err := s.ObligationLinks(ctx, c.ControlID, c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.Disposition == "pending" {
			if err = s.CloseUnresolved(ctx, c.ControlID, c.Revision, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err = s.FinalizeObligation(ctx, c.ControlID, c.Revision, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	identity, err := m.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(identity)
	if err = s.MarkInspectionLaunched(ctx, a.ID, encoded); err != nil {
		t.Fatal(err)
	}
	m.finishInspection(ctx, a.ID, &identity, nil)
	key, _ := processResourceKey(identity)
	fenced, err := s.ResourceFenced(ctx, store.ResourceProcess, key)
	if err != nil {
		t.Fatal(err)
	}
	if !fenced {
		t.Fatal("post-D9 inspection handle bypassed RegisterLateCreator; no durable process fence/evidence retry source")
	}
}

// Without the durable launch mark, the attempt provably never launched: it
// closes and releases its hold.
func TestReviewB5UnmarkedInspectionNeverLaunched(t *testing.T) {
	ctx := context.Background()
	m, s, h, _, _ := reconcileManager(t)
	const cmd = "cmd_review_b5_unmarked"
	lostEnroll(t, s, cmd)
	r, _, _ := s.OperationReconciliation(ctx, cmd)
	a, err := s.BeginInspection(ctx, cmd, r.Target)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.openHold(ctx, inspectionHoldID(a.ID)); err != nil {
		t.Fatal(err)
	}
	m.settleInterruptedInspections(ctx)
	got, _, _ := s.Inspection(ctx, a.ID)
	if got.State != "closed" || h.isOpen(inspectionHoldID(a.ID)) {
		t.Fatalf("unmarked attempt = %+v hold=%v", got, h.isOpen(inspectionHoldID(a.ID)))
	}
}
