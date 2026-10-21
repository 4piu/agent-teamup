package manager

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// refusingReports answers every report with the core's invalid_request refusal for the first `refusals` sends.
type refusingReports struct {
	mu       sync.Mutex
	sent     []teamup.Report
	refusals int
}

func (reports *refusingReports) ReportResult(_ context.Context, _ string, report teamup.Report) (string, error) {
	reports.mu.Lock()
	defer reports.mu.Unlock()
	reports.sent = append(reports.sent, report)
	if reports.refusals > 0 {
		reports.refusals--
		return "", &teamup.ResponseError{Status: 400, Code: "invalid_request"}
	}
	return "applied", nil
}

func oversizedSuccess(t *testing.T, state *store.Store, command string) {
	t.Helper()
	body := store.ReportBody{Terminal: "succeeded", Result: json.RawMessage(`{"filler":"` + strings.Repeat("x", 1<<20) + `"}`)}
	if _, err := state.RecordReport(authorizedContext(), command, 0, "ordinary", body); err != nil {
		t.Fatal(err)
	}
}

// The core refusing an oversized success report once replaces it with a small failure that the core then accepts.
func TestRefusedOversizedReportIsReplacedAndThenAccepted(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _, _ := reconcileManager(t)
	reports := &refusingReports{refusals: 1}
	manager.reportSender = reports
	_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_reject_replace"))
	if err != nil {
		t.Fatal(err)
	}
	oversizedSuccess(t, state, j.CommandID)
	for pass := 0; pass < 3; pass++ {
		manager.ReconcilePass(ctx)
	}
	tuple, _, _ := state.OrdinaryReport(ctx, j.CommandID)
	if len(reports.sent) != 2 || tuple.State != "acknowledged" {
		t.Fatalf("sent=%d tuple=%+v", len(reports.sent), tuple)
	}
	if last := reports.sent[1]; last.Outcome != "failed" || last.Code != store.ResultRejectedCode || last.Result != nil {
		t.Fatalf("replacement report = %+v", last)
	}
}

// A refusal of the replacement too ends the report: it is sent exactly twice and never again.
func TestRefusedReplacementEndsTheReport(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _, _ := reconcileManager(t)
	reports := &refusingReports{refusals: 100}
	manager.reportSender = reports
	_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_reject_terminal"))
	if err != nil {
		t.Fatal(err)
	}
	oversizedSuccess(t, state, j.CommandID)
	for pass := 0; pass < 6; pass++ {
		manager.ReconcilePass(ctx)
	}
	tuple, _, _ := state.OrdinaryReport(ctx, j.CommandID)
	if len(reports.sent) != 2 || tuple.State != "rejected_terminal" {
		t.Fatalf("sent=%d tuple=%+v", len(reports.sent), tuple)
	}
}
