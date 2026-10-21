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
	// refusal is the answer given while refusals remain; the 400 invalid_request when nil.
	refusal error
}

func (reports *refusingReports) ReportResult(_ context.Context, _ string, report teamup.Report) (string, error) {
	reports.mu.Lock()
	defer reports.mu.Unlock()
	reports.sent = append(reports.sent, report)
	if reports.refusals > 0 {
		reports.refusals--
		if reports.refusal != nil {
			return "", reports.refusal
		}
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

// A 413 content_too_large is handled exactly as a 400: replaced once, accepted when the replacement is; and a report that
// is too large to send at all is replaced without its large body ever being sent.
func TestTooLargeRefusalsReplaceTheReportLikeA400(t *testing.T) {
	for name, refusal := range map[string]error{
		"413 from the room": &teamup.ResponseError{Status: 413, Code: "content_too_large"},
		"too large to send": teamup.ErrReportTooLarge,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := authorizedContext()
			manager, state, _, _, _ := reconcileManager(t)
			reports := &refusingReports{refusals: 1, refusal: refusal}
			manager.reportSender = reports
			_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_too_large_"+strings.ReplaceAll(name, " ", "_")))
			if err != nil {
				t.Fatal(err)
			}
			oversizedSuccess(t, state, j.CommandID)
			for pass := 0; pass < 3; pass++ {
				manager.ReconcilePass(ctx)
			}
			tuple, _, _ := state.OrdinaryReport(ctx, j.CommandID)
			if len(reports.sent) != 2 || tuple.State != "acknowledged" || reports.sent[1].Code != store.ResultRejectedCode || reports.sent[1].Result != nil {
				t.Fatalf("sent=%d tuple=%+v", len(reports.sent), tuple)
			}
		})
	}
}

// Two 413s end the report like two 400s.
func TestTwoTooLargeRefusalsEndTheReport(t *testing.T) {
	ctx := authorizedContext()
	manager, state, _, _, _ := reconcileManager(t)
	reports := &refusingReports{refusals: 100, refusal: &teamup.ResponseError{Status: 413, Code: "content_too_large"}}
	manager.reportSender = reports
	_, j, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_two_413"))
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
