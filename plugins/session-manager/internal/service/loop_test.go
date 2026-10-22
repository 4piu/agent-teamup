package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type fakeClient struct {
	mu               sync.Mutex
	command          *teamup.Command
	commands         []teamup.Command
	publishes        int
	reports          []string
	pending          []PendingReport
	settled          []string
	reportErr        error
	settleErr        error
	failPublishAfter int
	recorded         map[string]PendingReport
}

// RecordReport keeps the first tuple stored for a command, like the store.
func (client *fakeClient) RecordReport(_ context.Context, item PendingReport) (PendingReport, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.recorded == nil {
		client.recorded = map[string]PendingReport{}
	}
	if stored, found := client.recorded[item.CommandID]; found {
		return stored, nil
	}
	client.recorded[item.CommandID] = item
	return item, nil
}

func TestPublishedCatalogMatchesCurrentManagerOperations(t *testing.T) {
	want := map[string]int{
		"worker.spawn-options":     1,
		"worker.spawn":             3,
		"worker.clear":             1,
		"worker.compact":           1,
		"worker.enroll":            4,
		"worker.enroll-candidates": 1,
		"worker.list":              1,
		"worker.processes":         1,
		"worker.inspect":           1,
		"worker.configure-options": 1,
		"worker.configure":         1,
		"controller.acquire":       1,
		"controller.release":       1,
		"controller.pause":         1,
		"controller.stop-task":     1,
		"worker.remove":            2,
		"worker.cancel":            1,
		"worker.close-unresolved":  1,
		// The conversation reads also admit the coordinator the core resolves.
		"worker.turns":             1,
		"worker.conversation":      1,
		"worker.conversation-item": 1,
		"worker.message":           1,
		"worker.message-cancel":    1,
		"worker.message-discard":   1,
		"worker.message-resend":    1,
		"worker.message-steer":     1,
	}
	got := catalog()
	if len(got) != len(want) {
		t.Fatalf("catalog has %d operations, want %d", len(got), len(want))
	}
	for _, operation := range got {
		version, exists := want[operation.ID]
		wantCallers := []string{"operator"}
		if strings.HasPrefix(operation.ID, "worker.turns") || strings.HasPrefix(operation.ID, "worker.conversation") || strings.HasPrefix(operation.ID, "worker.message") || operation.ID == "worker.processes" || operation.ID == "worker.spawn" || operation.ID == "worker.enroll" || operation.ID == "worker.remove" || operation.ID == "worker.clear" || operation.ID == "worker.compact" {
			wantCallers = []string{"operator", "coordinator"}
		}
		if !exists || operation.Version != version || strings.Join(operation.AllowedCallers, ",") != strings.Join(wantCallers, ",") {
			t.Fatalf("unexpected operation: %+v", operation)
		}
		delete(want, operation.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing operations: %+v", want)
	}
}

func (client *fakeClient) Publish(_ context.Context, ready bool, operations []teamup.PublishedOperation) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.publishes++
	if !ready || len(operations) != 26 {
		return errors.New("bad catalog")
	}
	if client.failPublishAfter > 0 && client.publishes >= client.failPublishAfter {
		return errors.New("heartbeat failed")
	}
	return nil
}
func (client *fakeClient) Claim(context.Context) (*teamup.Command, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.commands) > 0 {
		command := client.commands[0]
		client.commands = client.commands[1:]
		return &command, nil
	}
	command := client.command
	client.command = nil
	return command, nil
}
func (client *fakeClient) ReportResult(_ context.Context, id string, report teamup.Report) (string, error) {
	client.record(report.Outcome + ":" + id)
	if err := client.reportError(); err != nil {
		return "", err
	}
	return "applied", nil
}

// ordinaryPending builds the durable ordinary tuple a command owes.
func ordinaryPending(commandID string, outcome Outcome) PendingReport {
	return PendingReport{CommandID: commandID, Key: "rpt_ord_" + commandID, Kind: "ordinary", Outcome: outcome}
}

func (client *fakeClient) record(value string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.reports = append(client.reports, value)
}

func (client *fakeClient) reportError() error {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.reportErr
}

func (client *fakeClient) ListPendingReports(context.Context, int) ([]PendingReport, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	return append([]PendingReport(nil), client.pending...), nil
}

func (client *fakeClient) OrdinaryReport(_ context.Context, commandID string) (PendingReport, bool, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	for _, pending := range client.pending {
		if pending.CommandID == commandID && pending.Kind == "ordinary" {
			return pending, true, nil
		}
	}
	return PendingReport{}, false, nil
}

func (client *fakeClient) MarkReportSettled(_ context.Context, key, _ string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.settleErr != nil {
		return client.settleErr
	}
	client.settled = append(client.settled, key)
	for index, pending := range client.pending {
		if pending.Key == key {
			client.pending = append(client.pending[:index], client.pending[index+1:]...)
			break
		}
	}
	return nil
}

type handlerFunc func(context.Context, teamup.Command) Outcome

func (function handlerFunc) Handle(ctx context.Context, command teamup.Command) Outcome {
	return function(ctx, command)
}

func TestRunHeartbeatsDuringOneLongCommandAndReports(t *testing.T) {
	client := &fakeClient{command: &teamup.Command{ID: "cmd_0123456789abcdefghjkmnpqrs"}}
	ctx, cancel := context.WithCancel(context.Background())
	handler := handlerFunc(func(context.Context, teamup.Command) Outcome {
		time.Sleep(350 * time.Millisecond)
		return Outcome{Terminal: "succeeded", Result: map[string]bool{"ok": true}}
	})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, client, handler, client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		client.mu.Lock()
		reported := len(client.reports) == 1
		publishes := client.publishes
		client.mu.Unlock()
		if reported {
			if publishes < 3 {
				t.Fatalf("only %d publishes during long command", publishes)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command was not reported")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReportMapsAllTerminalKinds(t *testing.T) {
	client := &fakeClient{}
	ctx := context.Background()
	for _, outcome := range []Outcome{
		{Terminal: "succeeded", Result: struct{}{}},
		{Terminal: "failed", Code: "definite", Summary: "no effect"},
		{Terminal: "outcome_unknown", Code: "lost", Summary: "effect uncertain"},
	} {
		if _, err := report(ctx, client, ordinaryPending("cmd_0123456789abcdefghjkmnpqrs", outcome)); err != nil {
			t.Fatal(err)
		}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 3 || client.reports[0][:9] != "succeeded" || client.reports[1][:6] != "failed" || client.reports[2][:15] != "outcome_unknown" {
		t.Fatalf("reports=%#v", client.reports)
	}
}

func TestRunSurfacesHeartbeatFailure(t *testing.T) {
	client := &fakeClient{failPublishAfter: 2}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := Run(ctx, client, handlerFunc(func(context.Context, teamup.Command) Outcome { return Outcome{} }), client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 200 * time.Millisecond})
	if err == nil {
		t.Fatal("heartbeat failure was hidden")
	}
}

func TestInvalidOutcomeIsNotReported(t *testing.T) {
	client := &fakeClient{}
	if _, err := report(context.Background(), client, ordinaryPending("cmd", Outcome{Terminal: "failed"})); err == nil {
		t.Fatal("invalid outcome accepted")
	}
	if len(client.reports) != 0 {
		t.Fatalf("reports=%#v", client.reports)
	}
}

func TestCancellationDuringCommandDoesNotAttemptStaleReport(t *testing.T) {
	client := &fakeClient{command: &teamup.Command{ID: "cmd_0123456789abcdefghjkmnpqrs"}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	handler := handlerFunc(func(ctx context.Context, _ teamup.Command) Outcome {
		cancel()
		<-ctx.Done()
		return Outcome{Terminal: "outcome_unknown", Code: "shutdown", Summary: "service is stopping"}
	})
	go func() {
		done <- Run(ctx, client, handler, client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 0 {
		t.Fatalf("reported through cancelled session: %#v", client.reports)
	}
}

func TestFatalHandlerOutcomeStopsWithoutTerminalReport(t *testing.T) {
	const commandID = "cmd_0123456789abcdefghjkmnpqrs"
	fatal := errors.New("terminal persistence is ambiguous")
	client := &fakeClient{command: &teamup.Command{ID: commandID}}
	err := Run(context.Background(), client, handlerFunc(func(context.Context, teamup.Command) Outcome {
		return Outcome{Fatal: fatal}
	}), client, Options{HeartbeatInterval: time.Second, ClaimInterval: 10 * time.Millisecond})
	if !errors.Is(err, fatal) {
		t.Fatalf("fatal outcome error=%v", err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != 0 || len(client.settled) != 0 {
		t.Fatalf("fatal outcome was reported or settled: reports=%v settled=%v", client.reports, client.settled)
	}
}

func TestReportLossKeepsTheServiceAndItsTupleWithoutReplayingHandler(t *testing.T) {
	const commandID = "cmd_0123456789abcdefghjkmnpqrs"
	reportLost := errors.New("report response lost")
	client := &fakeClient{command: &teamup.Command{ID: commandID}, reportErr: reportLost}
	handled := 0
	handler := handlerFunc(func(context.Context, teamup.Command) Outcome {
		handled++
		outcome := Outcome{Terminal: "succeeded", Result: map[string]bool{"ok": true}}
		client.mu.Lock()
		client.pending = []PendingReport{ordinaryPending(commandID, outcome)}
		client.mu.Unlock()
		return outcome
	})
	// A lost report is transient (B5 R6): the service keeps running and the
	// durable tuple stays pending for a retry.
	firstCtx, stopFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- Run(firstCtx, client, handler, client, Options{HeartbeatInterval: time.Second, ClaimInterval: 10 * time.Millisecond})
	}()
	waitUntil := time.Now().Add(time.Second)
	for {
		client.mu.Lock()
		reported := len(client.reports) >= 1
		client.mu.Unlock()
		if reported {
			break
		}
		if time.Now().After(waitUntil) {
			t.Fatal("the first run never attempted its report")
		}
		time.Sleep(time.Millisecond)
	}
	stopFirst()
	if err := <-firstDone; err != nil {
		t.Fatalf("a lost report stopped the service: %v", err)
	}
	client.mu.Lock()
	stillPending := len(client.pending) == 1 && len(client.settled) == 0
	client.mu.Unlock()
	if handled != 1 || !stillPending {
		t.Fatalf("handler calls=%d pending=%v", handled, stillPending)
	}
	_ = reportLost

	// The pending tuple is retried by the manager's reconciler on its
	// durable schedule (B5), not by restarting this loop.

}

type reservationReports struct{ *fakeClient }

func (r reservationReports) ListPendingReservationReports(ctx context.Context, limit int) ([]PendingReport, error) {
	return r.ListPendingReports(ctx, limit)
}

func (r reservationReports) MarkReservationReportSettled(ctx context.Context, _ string, key, application string) error {
	return r.MarkReportSettled(ctx, key, application)
}

// A command the core completes through its own finalizer is never reported as
// an ordinary result; the next command's report still goes out, so the loop
// keeps serving.
func TestCoreCompletedCommandIsNotReportedAsOrdinary(t *testing.T) {
	client := &fakeClient{commands: []teamup.Command{{ID: "cmd_0123456789abcdefghjkmnpqrs"}, {ID: "cmd_1123456789abcdefghjkmnpqrs"}}}
	ctx, cancel := context.WithCancel(context.Background())
	handler := handlerFunc(func(_ context.Context, command teamup.Command) Outcome {
		return Outcome{Terminal: "succeeded", Result: map[string]bool{"ok": true}, CoreCompletes: command.ID == "cmd_0123456789abcdefghjkmnpqrs"}
	})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, client, handler, client, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		client.mu.Lock()
		reports := append([]string(nil), client.reports...)
		client.mu.Unlock()
		if len(reports) >= 1 {
			if len(reports) != 1 || reports[0] != "succeeded:cmd_1123456789abcdefghjkmnpqrs" {
				t.Fatalf("reports = %v", reports)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("Run ended: %v (reports %v)", err, reports)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the ordinary command was not reported: %v", reports)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	client.mu.Lock()
	if len(client.reports) != 1 {
		t.Fatalf("a core-completed command was reported: %v", client.reports)
	}
	client.mu.Unlock()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
