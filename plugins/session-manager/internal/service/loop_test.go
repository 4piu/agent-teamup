package service

import (
	"context"
	"errors"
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
	observedCommand  *teamup.Command
	inspectErr       error
}

func (client *fakeClient) InspectCommand(_ context.Context, commandID string) (teamup.Command, error) {
	if client.inspectErr != nil {
		return teamup.Command{}, client.inspectErr
	}
	if client.observedCommand != nil {
		return *client.observedCommand, nil
	}
	return teamup.Command{ID: commandID, State: "dispatched"}, nil
}

func TestPublishedCatalogMatchesCurrentManagerOperations(t *testing.T) {
	want := map[string]int{
		"worker.spawn-options":     1,
		"worker.spawn":             3,
		"worker.enroll":            4,
		"worker.enroll-candidates": 1,
		"worker.list":              1,
		"worker.inspect":           1,
		"worker.configure-options": 1,
		"worker.configure":         1,
		"controller.acquire":       1,
		"controller.release":       1,
		"controller.pause":         1,
		"controller.stop-task":     1,
		"worker.remove":            1,
		"worker.cancel":            1,
		"worker.close-unresolved":  1,
	}
	got := catalog()
	if len(got) != len(want) {
		t.Fatalf("catalog has %d operations, want %d", len(got), len(want))
	}
	for _, operation := range got {
		version, exists := want[operation.ID]
		if !exists || operation.Version != version || len(operation.AllowedCallers) != 1 || operation.AllowedCallers[0] != "operator" {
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
	if !ready || len(operations) != 15 {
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

func TestRunRecoversDurableTerminalAfterReportLossWithoutReplayingHandler(t *testing.T) {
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
	if err := Run(context.Background(), client, handler, client, Options{HeartbeatInterval: time.Second, ClaimInterval: 10 * time.Millisecond}); !errors.Is(err, reportLost) {
		t.Fatalf("first run error=%v", err)
	}
	if handled != 1 {
		t.Fatalf("handler calls=%d", handled)
	}

	client.mu.Lock()
	client.reportErr = nil
	client.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, client, handler, client, Options{HeartbeatInterval: time.Second, ClaimInterval: 10 * time.Millisecond})
	}()
	deadline := time.Now().Add(time.Second)
	for {
		client.mu.Lock()
		settled := len(client.settled) == 1 && len(client.pending) == 0
		client.mu.Unlock()
		if settled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("restart did not settle the pending report")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if handled != 1 {
		t.Fatalf("recovery replayed handler: calls=%d", handled)
	}
	client.mu.Lock()
	reportsAfterRecovery := len(client.reports)
	client.mu.Unlock()
	if err := recoverPendingReports(context.Background(), client, client); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.reports) != reportsAfterRecovery {
		t.Fatalf("settled historical result was replayed: before=%d after=%d", reportsAfterRecovery, len(client.reports))
	}
}

func TestPendingReportErrorsRemainVisibleAndUnsettled(t *testing.T) {
	const commandID = "cmd_0123456789abcdefghjkmnpqrs"
	outcome := Outcome{Terminal: "failed", Code: "definite", Summary: "no effect"}
	conflict := errors.New("resource conflict")
	client := &fakeClient{pending: []PendingReport{ordinaryPending(commandID, outcome)}, reportErr: conflict}
	if err := recoverPendingReports(context.Background(), client, client); !errors.Is(err, conflict) {
		t.Fatalf("conflict error=%v", err)
	}
	if len(client.settled) != 0 || len(client.pending) != 1 {
		t.Fatalf("conflict was settled: settled=%v pending=%v", client.settled, client.pending)
	}

	visible := errors.New("transport unavailable")
	client = &fakeClient{pending: []PendingReport{ordinaryPending(commandID, outcome)}, reportErr: visible}
	if err := recoverPendingReports(context.Background(), client, client); !errors.Is(err, visible) {
		t.Fatalf("other report error=%v", err)
	}
	if len(client.settled) != 0 || len(client.pending) != 1 {
		t.Fatalf("failed attempt was settled: settled=%v pending=%v", client.settled, client.pending)
	}
}

func TestPendingReportSendsUnknownAsOrdinaryTuple(t *testing.T) {
	// P3b B5: an outcome_unknown terminal now owes a durable ordinary tuple
	// like any other terminal, so recovery sends it once and settles it.
	client := &fakeClient{pending: []PendingReport{ordinaryPending("cmd_0123456789abcdefghjkmnpqrs",
		Outcome{Terminal: "outcome_unknown", Code: "lost", Summary: "uncertain"})}}
	if err := recoverPendingReports(context.Background(), client, client); err != nil {
		t.Fatal(err)
	}
	if len(client.reports) != 1 || client.reports[0] != "outcome_unknown:cmd_0123456789abcdefghjkmnpqrs" || len(client.settled) != 1 || len(client.pending) != 0 {
		t.Fatalf("uncertain tuple not sent and settled: reports=%v settled=%v", client.reports, client.settled)
	}
}

type reservationReports struct{ *fakeClient }

func (r reservationReports) ListPendingReservationReports(ctx context.Context, limit int) ([]PendingReport, error) {
	return r.ListPendingReports(ctx, limit)
}

func (r reservationReports) MarkReservationReportSettled(ctx context.Context, commandID string) error {
	return r.MarkReportSettled(ctx, "rpt_ord_"+commandID, "applied")
}

func TestPreJournalReportsRecoverUncertaintyWithoutNativeReplay(t *testing.T) {
	for _, terminal := range []string{"failed", "outcome_unknown"} {
		client := &fakeClient{pending: []PendingReport{ordinaryPending("cmd_prejournal", Outcome{Terminal: terminal, Code: "launch_interrupted", Summary: "fixture"})}}
		if err := recoverPendingReservationReports(context.Background(), client, reservationReports{client}); err != nil {
			t.Fatal(err)
		}
		if len(client.reports) != 1 || len(client.settled) != 1 || len(client.pending) != 0 {
			t.Fatalf("report not settled exactly once: %+v", client)
		}
		if err := recoverPendingReservationReports(context.Background(), client, reservationReports{client}); err != nil {
			t.Fatal(err)
		}
		if len(client.reports) != 1 {
			t.Fatal("settled report replayed")
		}
	}
}

func TestPreJournalReportFailureKeepsItsDurableObligation(t *testing.T) {
	transport := errors.New("lost report response")
	client := &fakeClient{reportErr: transport, pending: []PendingReport{ordinaryPending("cmd_prejournal", Outcome{Terminal: "outcome_unknown", Code: "launch_interrupted", Summary: "fixture"})}}
	if err := recoverPendingReservationReports(context.Background(), client, reservationReports{client}); !errors.Is(err, transport) {
		t.Fatalf("report error=%v", err)
	}
	if len(client.pending) != 1 || len(client.settled) != 0 {
		t.Fatal("uncertain report was forgotten")
	}
}

func TestPreJournalUncertaintyNeverRefinesAnExistingCoreOutcome(t *testing.T) {
	for _, state := range []string{"outcome_unknown", "succeeded", "failed", "cancelled", "accepted"} {
		client := &fakeClient{observedCommand: &teamup.Command{ID: "cmd_prejournal", State: state}, pending: []PendingReport{ordinaryPending("cmd_prejournal", Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "fixture"})}}
		err := recoverPendingReservationReports(context.Background(), client, reservationReports{client})
		if len(client.reports) != 0 {
			t.Fatalf("sent unknown over %s: %v", state, client.reports)
		}
		if state == "outcome_unknown" {
			if err != nil || len(client.settled) != 1 {
				t.Fatalf("existing uncertainty not covered: %v", err)
			}
		} else if err == nil || len(client.settled) != 0 {
			t.Fatalf("conflict %s hidden: %v", state, err)
		}
	}
}

type changingCommandClient struct {
	*fakeClient
	states []string
}

func (client *changingCommandClient) InspectCommand(_ context.Context, commandID string) (teamup.Command, error) {
	state := client.states[0]
	client.states = client.states[1:]
	return teamup.Command{ID: commandID, State: state}, nil
}

func TestPreJournalSessionLossBetweenObservationAndReport(t *testing.T) {
	for _, after := range []string{"outcome_unknown", "succeeded", "failed"} {
		fake := &fakeClient{reportErr: &teamup.ResponseError{Status: 409, Code: "resource_conflict"}, pending: []PendingReport{ordinaryPending("cmd_prejournal", Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "fixture"})}}
		client := &changingCommandClient{fakeClient: fake, states: []string{"dispatched", after}}
		err := recoverPendingReservationReports(context.Background(), client, reservationReports{fake})
		if len(fake.reports) != 1 || len(client.states) != 0 {
			t.Fatalf("did not verify the reporting race: reports=%v states=%v", fake.reports, client.states)
		}
		if after == "outcome_unknown" {
			if err != nil || len(fake.settled) != 1 {
				t.Fatalf("core uncertainty not covered: %v", err)
			}
		} else if err == nil || len(fake.settled) != 0 {
			t.Fatalf("different core outcome hidden: %v", err)
		}
	}
}
