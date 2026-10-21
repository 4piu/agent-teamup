package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestServiceCommandAdmissionClaimAndResult(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	request := SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1,
		Arguments:      json.RawMessage(`{"value":"hello"}`),
		IdempotencyKey: "invoke-one", CorrelationID: "task-1",
	}
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, request)
	if err != nil {
		t.Fatal(err)
	}
	if created.Replayed || created.Command.State != ServiceCommandAccepted || created.Command.Revision != 1 {
		t.Fatalf("created command = %#v", created)
	}
	if created.Command.AcceptedSequence < 1 {
		t.Fatalf("accepted sequence=%d", created.Command.AcceptedSequence)
	}
	var storedSequence int64
	var target string
	if err := fixture.store.DB().QueryRow(`SELECT c.accepted_event_sequence,e.target_service_id FROM plugin_service_commands c JOIN durable_events e ON e.sequence=c.accepted_event_sequence WHERE c.command_id=?`, created.Command.ID).Scan(&storedSequence, &target); err != nil || storedSequence != created.Command.AcceptedSequence || target != bootstrap.ServiceID {
		t.Fatalf("accepted event=%d/%q err=%v", storedSequence, target, err)
	}

	replayed, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, request)
	if err != nil || !replayed.Replayed || replayed.Command.ID != created.Command.ID || replayed.Command.AcceptedSequence != created.Command.AcceptedSequence {
		t.Fatalf("replayed command = %#v, %v", replayed, err)
	}
	conflict := request
	conflict.Arguments = json.RawMessage(`{"value":"different"}`)
	if _, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, conflict); !errors.Is(err, ErrServiceCommandIdempotencyConflict) {
		t.Fatalf("idempotency conflict = %v", err)
	}

	claimed, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle)
	if err != nil || claimed == nil || claimed.ID != created.Command.ID || claimed.State != ServiceCommandDispatched {
		t.Fatalf("claimed command = %#v, %v", claimed, err)
	}
	if next, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle); err != nil || next != nil {
		t.Fatalf("second claim = %#v, %v", next, err)
	}
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":7}`)}); !errors.Is(err, ErrServiceCommandInvalid) {
		t.Fatalf("schema-invalid result = %v", err)
	}
	finished, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"hello"}`)})
	if err != nil || finished.State != ServiceCommandSucceeded || string(finished.Result) != `{"echoed":"hello"}` {
		t.Fatalf("finished command = %#v, %v", finished, err)
	}
	replayedFinish, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"hello"}`)})
	if err != nil || replayedFinish.Revision != finished.Revision {
		t.Fatalf("finish replay = %#v, %v", replayedFinish, err)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM plugin_service_commands"); got != 1 {
		t.Fatalf("command count = %d", got)
	}
	if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM durable_events WHERE affected_entity_type = 'service_command'"); got != 3 {
		t.Fatalf("command event count = %d, want 3", got)
	}
}

func TestServiceCommandAdmissionMatchesPublishedStartingAvailability(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	host.mu.Lock()
	host.processes[bootstrap.PluginID].state = RuntimeStarting
	host.mu.Unlock()
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"bootstrap-race"}`),
		IdempotencyKey: "starting-ready",
	})
	if err != nil || created.Command.State != ServiceCommandAccepted {
		t.Fatalf("starting ready admission = %#v, %v", created, err)
	}
}

func TestServiceCommandReportFormsAreExclusive(t *testing.T) {
	for _, test := range []struct {
		name    string
		request ReportServiceCommandRequest
	}{
		{name: "success needs result", request: ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded}},
		{name: "success forbids failure", request: ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{}`), FailureCode: "failed", FailureSummary: "failed"}},
		{name: "failure needs fields", request: ReportServiceCommandRequest{Outcome: ServiceCommandFailed}},
		{name: "failure forbids explicit null result", request: ReportServiceCommandRequest{Outcome: ServiceCommandFailed, Result: json.RawMessage(`null`), FailureCode: "failed", FailureSummary: "failed"}},
		{name: "unknown needs fields", request: ReportServiceCommandRequest{Outcome: ServiceCommandOutcomeUnknown}},
		{name: "unknown forbids result", request: ReportServiceCommandRequest{Outcome: ServiceCommandOutcomeUnknown, Result: json.RawMessage(`{}`), FailureCode: "native_unknown", FailureSummary: "native outcome is unknown"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := prepareServiceCommandResult(test.request); !errors.Is(err, ErrServiceCommandInvalid) {
				t.Fatalf("prepare report error = %v", err)
			}
		})
	}
	for _, request := range []ReportServiceCommandRequest{
		{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{}`)},
		{Outcome: ServiceCommandFailed, FailureCode: "failed", FailureSummary: "failed"},
		{Outcome: ServiceCommandOutcomeUnknown, FailureCode: "native_unknown", FailureSummary: "native outcome is unknown"},
	} {
		if _, err := prepareServiceCommandResult(request); err != nil {
			t.Fatalf("valid report %#v: %v", request, err)
		}
	}
}

func TestServiceCommandAcceptsExplicitUnknownAndOneLateProof(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"uncertain"}`),
		IdempotencyKey: "explicit-unknown",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle)
	if err != nil || claimed == nil || claimed.ID != created.Command.ID {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	report := ReportServiceCommandRequest{
		Outcome: ServiceCommandOutcomeUnknown, FailureCode: "native_result_unknown",
		FailureSummary: "native request started but its result was not observed",
	}
	unknown, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID, report)
	if err != nil || unknown.State != ServiceCommandOutcomeUnknown || unknown.TerminalCode != report.FailureCode {
		t.Fatalf("unknown report = %#v, %v", unknown, err)
	}
	replayed, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID, report)
	if err != nil || replayed.Revision != unknown.Revision {
		t.Fatalf("unknown replay = %#v, %v", replayed, err)
	}
	conflict := report
	conflict.FailureSummary = "different uncertainty"
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID, conflict); !errors.Is(err, ErrServiceCommandStateConflict) {
		t.Fatalf("conflicting unknown report = %v", err)
	}
	proved, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"uncertain"}`)})
	if err != nil || proved.State != ServiceCommandSucceeded || proved.Revision != unknown.Revision+1 {
		t.Fatalf("late proof = %#v, %v", proved, err)
	}
}

func TestServiceCommandCancellationAndQueries(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	created, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"later"}`),
		IdempotencyKey: "cancel-one",
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := fixture.repository.CancelServiceCommand(ctx, fixture.actor, created.Command.ID)
	if err != nil || cancelled.State != ServiceCommandCancelled {
		t.Fatalf("cancelled command = %#v, %v", cancelled, err)
	}
	replayed, err := fixture.repository.CancelServiceCommand(ctx, fixture.actor, created.Command.ID)
	if err != nil || replayed.Revision != cancelled.Revision {
		t.Fatalf("cancel replay = %#v, %v", replayed, err)
	}
	if claimed, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle); err != nil || claimed != nil {
		t.Fatalf("claim after cancel = %#v, %v", claimed, err)
	}
	read, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, created.Command.ID)
	if err != nil || read.State != ServiceCommandCancelled {
		t.Fatalf("read command = %#v, %v", read, err)
	}
	page, err := fixture.repository.ListServiceCommands(ctx, fixture.actor, 0, 1)
	if err != nil || len(page.Commands) != 1 || page.Commands[0].ID != created.Command.ID || page.HasMore {
		t.Fatalf("command page = %#v, %v", page, err)
	}
}

func TestServiceCommandDescendingPagingKeepsAscendingBehavior(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	ids := make([]string, 0, 3)
	for _, key := range []string{"desc-one", "desc-two", "desc-three"} {
		result, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"x"}`), IdempotencyKey: key})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, result.Command.ID)
	}
	ascending, err := fixture.repository.ListServiceCommands(ctx, fixture.actor, 0, 2)
	if err != nil || len(ascending.Commands) != 2 || ascending.Commands[0].ID != ids[0] || !ascending.HasMore {
		t.Fatalf("ascending=%#v err=%v", ascending, err)
	}
	first, err := fixture.repository.ListServiceCommandsOrdered(ctx, fixture.actor, ServiceCommandListOptions{Desc: true, Limit: 2})
	if err != nil || len(first.Commands) != 2 || first.Commands[0].ID != ids[2] || first.Commands[1].ID != ids[1] || !first.HasMore || first.NextBeforeCreationSequence == nil {
		t.Fatalf("descending=%#v err=%v", first, err)
	}
	second, err := fixture.repository.ListServiceCommandsOrdered(ctx, fixture.actor, ServiceCommandListOptions{Desc: true, BeforeSequence: *first.NextBeforeCreationSequence, Limit: 2})
	if err != nil || len(second.Commands) != 1 || second.Commands[0].ID != ids[0] || second.HasMore {
		t.Fatalf("second=%#v err=%v", second, err)
	}
}

func TestServiceCommandDescendingPageAtMigratedScale(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	if _, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"seed"}`), IdempotencyKey: "scale-seed"}); err != nil {
		t.Fatal(err)
	}
	rows, err := fixture.store.DB().Query("PRAGMA table_info(plugin_service_commands)")
	if err != nil {
		t.Fatal(err)
	}
	var columns []string
	for rows.Next() {
		var cid, notnull, pk int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
			t.Fatal(err)
		}
		if name != "creation_sequence" && name != "command_id" && name != "idempotency_key" {
			columns = append(columns, name)
		}
	}
	rows.Close()
	quoted := strings.Join(columns, ",")
	statement := fmt.Sprintf("INSERT INTO plugin_service_commands(command_id,idempotency_key,%s) SELECT ?,?,%s FROM plugin_service_commands LIMIT 1", quoted, quoted)
	tx, err := fixture.store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := tx.Prepare(statement)
	if err != nil {
		t.Fatal(err)
	}
	for index := 1; index < 25000; index++ {
		if _, err := prepared.Exec(fmt.Sprintf("cmd_%026d", index), fmt.Sprintf("scale-%d", index)); err != nil {
			t.Fatal(err)
		}
	}
	prepared.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	page, err := fixture.repository.ListServiceCommandsOrdered(ctx, fixture.actor, ServiceCommandListOptions{Desc: true, Limit: 200})
	if err != nil || len(page.Commands) != 200 || page.Commands[0].CreationSequence != 25000 || !page.HasMore {
		t.Fatalf("page=%#v err=%v", page, err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("descending page took %s", elapsed)
	}
	var plan string
	if err := fixture.store.DB().QueryRow("EXPLAIN QUERY PLAN SELECT creation_sequence FROM plugin_service_commands WHERE creation_sequence < ? ORDER BY creation_sequence DESC LIMIT 200", 25001).Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(plan), "primary key") {
		t.Fatalf("query plan %q", plan)
	}
}

func TestServiceCommandLossIsCancelledOrUnknownAndAcceptsBoundedLateProof(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	accepted, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"not-started"}`),
		IdempotencyKey: "loss-accepted",
	})
	if err != nil {
		t.Fatal(err)
	}
	dispatched, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"started"}`),
		IdempotencyKey: "loss-dispatched",
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle)
	if err != nil || claimed == nil || claimed.ID != accepted.Command.ID {
		t.Fatalf("first claim = %#v, %v", claimed, err)
	}
	// Claim in FIFO order, so cancel the first dispatched command by finishing
	// it and then claim the command whose uncertain transition is under test.
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandFailed, FailureCode: "fixture_failure", FailureSummary: "finished first command"}); err != nil {
		t.Fatal(err)
	}
	claimed, err = fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle)
	if err != nil || claimed == nil || claimed.ID != dispatched.Command.ID {
		t.Fatalf("second claim = %#v, %v", claimed, err)
	}
	third, err := host.SubmitServiceCommand(ctx, fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"still-accepted"}`),
		IdempotencyKey: "loss-third",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "test_loss"); err != nil {
		t.Fatal(err)
	}
	unknown, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, dispatched.Command.ID)
	if err != nil || unknown.State != ServiceCommandOutcomeUnknown {
		t.Fatalf("unknown command = %#v, %v", unknown, err)
	}
	cancelled, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, third.Command.ID)
	if err != nil || cancelled.State != ServiceCommandCancelled {
		t.Fatalf("cancelled-on-loss command = %#v, %v", cancelled, err)
	}

	restarted, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	late, err := fixture.repository.ReportServiceCommandResult(ctx, restarted.Issued.Handle, unknown.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"started"}`)})
	if err != nil || late.State != ServiceCommandSucceeded || late.Revision != unknown.Revision+1 {
		t.Fatalf("late proof = %#v, %v", late, err)
	}
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, restarted.Issued.Handle, unknown.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandFailed, FailureCode: "too_late", FailureSummary: "conflicting proof"}); !errors.Is(err, ErrServiceCommandStateConflict) {
		t.Fatalf("conflicting late proof = %v", err)
	}
}

func TestServiceCommandClaimAndCancelSerialize(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"race"}`),
		IdempotencyKey: "claim-cancel-race",
	})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	claimResult := make(chan *ServiceCommand, 1)
	claimError := make(chan error, 1)
	cancelResult := make(chan ServiceCommand, 1)
	cancelError := make(chan error, 1)
	go func() {
		<-start
		command, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
		claimResult <- command
		claimError <- err
	}()
	go func() {
		<-start
		command, err := fixture.repository.CancelServiceCommand(context.Background(), fixture.actor, created.Command.ID)
		cancelResult <- command
		cancelError <- err
	}()
	close(start)
	claimed, claimErr := <-claimResult, <-claimError
	cancelled, cancelErr := <-cancelResult, <-cancelError
	if claimErr == nil && claimed != nil {
		if !errors.Is(cancelErr, ErrServiceCommandStateConflict) || claimed.State != ServiceCommandDispatched {
			t.Fatalf("claim won: claimed=%#v claimErr=%v cancelled=%#v cancelErr=%v", claimed, claimErr, cancelled, cancelErr)
		}
	} else if cancelErr == nil {
		if claimErr != nil || claimed != nil || cancelled.State != ServiceCommandCancelled {
			t.Fatalf("cancel won: claimed=%#v claimErr=%v cancelled=%#v cancelErr=%v", claimed, claimErr, cancelled, cancelErr)
		}
	} else {
		t.Fatalf("no race winner: claim=%#v/%v cancel=%#v/%v", claimed, claimErr, cancelled, cancelErr)
	}
}

func TestServiceCommandStartupReconciliationNeverRedispatches(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"restart"}`),
		IdempotencyKey: "restart-dispatched",
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle); err != nil || claimed == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	manager, err := session.NewManager("replacement-instance", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	entropy := bytes.Repeat([]byte{0xa5}, 256)
	if _, err := NewProjectRepository(fixture.store, fixture.registry, "replacement-instance", ProjectRepositoryConfig{
		Now: fixture.repository.now, Entropy: bytes.NewReader(entropy), ServiceSessionManager: manager,
	}); err != nil {
		t.Fatal(err)
	}
	var state ServiceCommandState
	if err := fixture.store.DB().QueryRow("SELECT state FROM plugin_service_commands WHERE command_id = ?", created.Command.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != ServiceCommandOutcomeUnknown {
		t.Fatalf("state after restart reconciliation = %q", state)
	}
}

func TestServiceCommandPublicProjectionAndAgentReadScope(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	agentA := addServiceCommandAgent(t, fixture, 0x61)
	agentB := addServiceCommandAgent(t, fixture, 0x62)
	created, err := host.SubmitServiceCommand(context.Background(), agentA, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"private"}`),
		IdempotencyKey: "agent-private-command",
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(created.Command)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "service_session_id") || strings.Contains(string(encoded), created.Command.ServiceSessionID) {
		t.Fatalf("public command exposed service session: %s", encoded)
	}
	if _, err := fixture.repository.GetServiceCommand(context.Background(), agentB, created.Command.ID); !errors.Is(err, ErrServiceCommandNotFound) {
		t.Fatalf("cross-agent get = %v", err)
	}
	page, err := fixture.repository.ListServiceCommands(context.Background(), agentB, 0, 10)
	if err != nil || len(page.Commands) != 0 || page.ThroughSequence != 0 || page.HasMore {
		t.Fatalf("cross-agent list = %#v, %v", page, err)
	}
	page, err = fixture.repository.ListServiceCommandsOrdered(context.Background(), agentB, ServiceCommandListOptions{Desc: true, Limit: 10})
	if err != nil || len(page.Commands) != 0 || page.ThroughSequence != 0 || page.HasMore {
		t.Fatalf("cross-agent descending list = %#v, %v", page, err)
	}
	page, err = fixture.repository.ListServiceCommands(context.Background(), agentA, 0, 10)
	if err != nil || len(page.Commands) != 1 || page.Commands[0].ID != created.Command.ID {
		t.Fatalf("requester list = %#v, %v", page, err)
	}
	page, err = fixture.repository.ListServiceCommandsOrdered(context.Background(), agentA, ServiceCommandListOptions{Desc: true, Limit: 10})
	if err != nil || len(page.Commands) != 1 || page.Commands[0].ID != created.Command.ID {
		t.Fatalf("requester descending list = %#v, %v", page, err)
	}
	page, err = fixture.repository.ListServiceCommands(context.Background(), fixture.actor, 0, 10)
	if err != nil || len(page.Commands) != 1 {
		t.Fatalf("operator list = %#v, %v", page, err)
	}
}

func TestServiceCommandTransitionsClampRegressedClock(t *testing.T) {
	fixture, host, bootstrap := newServiceCommandFixture(t)
	created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"clock"}`),
		IdempotencyKey: "clock-dispatched",
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = fixture.now.Add(-time.Hour)
	claimed, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle)
	if err != nil || claimed == nil || claimed.ID != created.Command.ID || claimed.UpdatedAt.Before(created.Command.UpdatedAt) {
		t.Fatalf("regressed-clock claim = %#v, %v", claimed, err)
	}
	finished, err := fixture.repository.ReportServiceCommandResult(context.Background(), bootstrap.Issued.Handle, claimed.ID,
		ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"clock"}`)})
	if err != nil || finished.UpdatedAt.Before(claimed.UpdatedAt) {
		t.Fatalf("regressed-clock report = %#v, %v", finished, err)
	}
	pending, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"fence"}`),
		IdempotencyKey: "clock-fence",
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.now = fixture.now.Add(-time.Hour)
	if err := fixture.repository.RevokeServiceSessionIfCurrent(context.Background(), bootstrap.ServiceID, bootstrap.Issued.Session.ID, "clock_test"); err != nil {
		t.Fatal(err)
	}
	resolved, err := fixture.repository.GetServiceCommand(context.Background(), fixture.actor, pending.Command.ID)
	if err != nil || resolved.State != ServiceCommandCancelled || resolved.UpdatedAt.Before(pending.Command.UpdatedAt) {
		t.Fatalf("regressed-clock fence = %#v, %v", resolved, err)
	}
}

func TestServiceCommandConcurrentIdempotencyAndFenceRaces(t *testing.T) {
	t.Run("idempotent submit", func(t *testing.T) {
		fixture, host, bootstrap := newServiceCommandFixture(t)
		request := SubmitServiceCommandRequest{
			OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"same"}`),
			IdempotencyKey: "concurrent-idempotency",
		}
		start := make(chan struct{})
		results := make([]SubmitServiceCommandResult, 2)
		errorsByCall := make([]error, 2)
		var wait sync.WaitGroup
		for index := range results {
			wait.Add(1)
			go func() {
				defer wait.Done()
				<-start
				results[index], errorsByCall[index] = host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, request)
			}()
		}
		close(start)
		wait.Wait()
		if errorsByCall[0] != nil || errorsByCall[1] != nil || results[0].Command.ID != results[1].Command.ID ||
			results[0].Replayed == results[1].Replayed {
			t.Fatalf("concurrent results = %#v errors=%v", results, errorsByCall)
		}
		if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM plugin_service_commands"); got != 1 {
			t.Fatalf("command count = %d", got)
		}
	})

	t.Run("submit versus fence", func(t *testing.T) {
		fixture, host, bootstrap := newServiceCommandFixture(t)
		start := make(chan struct{})
		var submitted SubmitServiceCommandResult
		var submitErr, fenceErr error
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			<-start
			submitted, submitErr = host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
				OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"race"}`),
				IdempotencyKey: "submit-fence",
			})
		}()
		go func() {
			defer wait.Done()
			<-start
			fenceErr = fixture.repository.RevokeServiceSessionIfCurrent(context.Background(), bootstrap.ServiceID, bootstrap.Issued.Session.ID, "race_fence")
		}()
		close(start)
		wait.Wait()
		if fenceErr != nil {
			t.Fatal(fenceErr)
		}
		if submitErr == nil {
			resolved, err := fixture.repository.GetServiceCommand(context.Background(), fixture.actor, submitted.Command.ID)
			if err != nil || resolved.State != ServiceCommandCancelled {
				t.Fatalf("admitted race command = %#v, %v", resolved, err)
			}
		} else if !errors.Is(submitErr, ErrServiceCommandUnavailable) {
			t.Fatalf("submit race error = %v", submitErr)
		}
		if got := queryPluginCount(t, fixture.store, "SELECT count(*) FROM plugin_service_commands WHERE state = 'accepted'"); got != 0 {
			t.Fatalf("orphan accepted commands = %d", got)
		}
	})
}

func TestServiceCommandReportFenceRaceAndDrain(t *testing.T) {
	t.Run("report versus fence", func(t *testing.T) {
		fixture, host, bootstrap := newServiceCommandFixture(t)
		created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
			OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"race"}`),
			IdempotencyKey: "report-fence",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var reportErr, fenceErr error
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			<-start
			_, reportErr = fixture.repository.ReportServiceCommandResult(context.Background(), bootstrap.Issued.Handle, created.Command.ID,
				ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"race"}`)})
		}()
		go func() {
			defer wait.Done()
			<-start
			fenceErr = fixture.repository.RevokeServiceSessionIfCurrent(context.Background(), bootstrap.ServiceID, bootstrap.Issued.Session.ID, "report_race")
		}()
		close(start)
		wait.Wait()
		if fenceErr != nil {
			t.Fatal(fenceErr)
		}
		resolved, err := fixture.repository.GetServiceCommand(context.Background(), fixture.actor, created.Command.ID)
		if err != nil || resolved.State != ServiceCommandSucceeded && resolved.State != ServiceCommandOutcomeUnknown {
			t.Fatalf("report/fence state = %#v, %v (reportErr=%v)", resolved, err, reportErr)
		}
	})

	t.Run("drain", func(t *testing.T) {
		fixture, host, bootstrap := newServiceCommandFixture(t)
		created, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
			OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"finish"}`),
			IdempotencyKey: "drain-finish",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		if !fixture.repository.BeginDrain() {
			t.Fatal("drain did not begin")
		}
		if _, err := host.SubmitServiceCommand(context.Background(), fixture.actor, bootstrap.ServiceID, SubmitServiceCommandRequest{
			OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"blocked"}`),
			IdempotencyKey: "drain-blocked",
		}); !errors.Is(err, ErrEnablementDraining) {
			t.Fatalf("invoke during drain = %v", err)
		}
		if _, err := fixture.repository.ClaimServiceCommand(context.Background(), bootstrap.Issued.Handle); !errors.Is(err, ErrEnablementDraining) {
			t.Fatalf("claim during drain = %v", err)
		}
		finished, err := fixture.repository.ReportServiceCommandResult(context.Background(), bootstrap.Issued.Handle, created.Command.ID,
			ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"finish"}`)})
		if err != nil || finished.State != ServiceCommandSucceeded {
			t.Fatalf("report during drain = %#v, %v", finished, err)
		}
	})
}

func addServiceCommandAgent(t *testing.T, fixture *projectRepositoryFixture, value byte) session.Session {
	t.Helper()
	memberID := generatePluginTestID(t, "mem", value)
	sessionID := generatePluginTestID(t, "ses", value+16)
	now := fixture.now.UTC()
	if _, err := fixture.store.DB().Exec(`INSERT INTO members(
member_id, kind, display_name, status, revision, created_at_us, updated_at_us
) VALUES(?, 'agent', ?, 'active', 1, ?, ?)`, memberID, "agent-"+memberID[4:8], now.UnixMicro(), now.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`INSERT INTO logical_sessions(
session_id, server_instance_id, role, acting_member_id, adapter_id, adapter_version,
status, issued_at_us, last_renewed_at_us, expires_at_us
) VALUES(?, ?, 'agent', ?, 'fixture', '1', 'active', ?, ?, ?)`,
		sessionID, fixture.actor.ServerInstanceID, memberID, now.UnixMicro(), now.UnixMicro(), now.Add(time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`INSERT INTO agent_members(
member_id, connector_namespace, connector_subject_value, profile, current_session_id
) VALUES(?, 'fixture', ?, 'worker', ?)`, memberID, memberID, sessionID); err != nil {
		t.Fatal(err)
	}
	return session.Session{
		ID: sessionID, ServerInstanceID: fixture.actor.ServerInstanceID,
		Role: session.RoleAgent, ActingMemberID: memberID, Status: session.StatusActive,
		IssuedAt: now, LastRenewedAt: now, ExpiresAt: now.Add(time.Hour),
	}
}

func newServiceCommandFixture(t *testing.T) (*projectRepositoryFixture, *Host, ServiceBootstrap) {
	t.Helper()
	fixture := newProjectRepositoryFixture(t)
	// Command flows create more IDs than the compact shared fixture's repeating
	// deterministic byte stream can supply uniquely.
	fixture.repository.entropy = rand.Reader
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {

		document["operations"] = []any{map[string]any{
			"id": "echo", "version": float64(1), "description": "Echo a value.", "destructive": false,
			"allowed_callers": []any{"operator", "agent"},
			"input_schema": map[string]any{
				"type": "object", "required": []any{"value"}, "additionalProperties": false,
				"properties": map[string]any{"value": map[string]any{"type": "string"}},
			},
			"result_schema": map[string]any{
				"type": "object", "required": []any{"echoed"}, "additionalProperties": false,
				"properties": map[string]any{"echoed": map[string]any{"type": "string"}},
			},
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(context.Background(), projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	host, err := NewHost(fixture.repository, HostConfig{
		ProjectID: fixture.store.ProjectID(), SocketPath: filepath.Join(t.TempDir(), "teamup.sock"),
		Now: func() time.Time { return fixture.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	process := &ownedProcess{
		pluginID: bootstrap.PluginID, serviceID: bootstrap.ServiceID, sessionID: bootstrap.Issued.Session.ID,
		state: RuntimeRunning, operations: cloneOperations(bootstrap.Operations),
	}
	host.processes[bootstrap.PluginID] = process
	ready := true
	if _, err := host.PublishService(context.Background(), bootstrap.Issued.Handle, bootstrap.ServiceID, ServicePublicationRequest{
		Ready: &ready, Operations: []PublishedOperation{{ID: "echo", Version: 1, AllowedCallers: []CallerRole{CallerOperator, CallerAgent}}},
	}); err != nil {
		t.Fatal(err)
	}
	return fixture, host, bootstrap
}

// A command takes a message of the largest configurable size even when JSON
// writes every byte of its text as six, and nothing beyond the bound.
func TestCommandArgumentsBoundFitsTheLargestMessage(t *testing.T) {
	envelope := `{"binding_id":"bnd_00000000000000000000000000","idempotency_key":"k","text":""}`
	worst := strings.Repeat(`\u0001`, settings.MaxMessageBytesCeiling)
	request := func(text string) SubmitServiceCommandRequest {
		return SubmitServiceCommandRequest{OperationID: "worker.message", OperationVersion: 1, IdempotencyKey: "k",
			Arguments: json.RawMessage(strings.Replace(envelope, `"text":""`, `"text":"`+text+`"`, 1))}
	}
	prepared, err := prepareServiceCommandRequest("svc_00000000000000000000000000", request(worst))
	if err != nil {
		t.Fatalf("a worst-case message at the ceiling: %v", err)
	}
	if len(prepared.request.Arguments) > MaxServiceCommandRequestBytes {
		t.Fatalf("canonical arguments take %d bytes, over the %d bound", len(prepared.request.Arguments), MaxServiceCommandRequestBytes)
	}
	over := MaxServiceCommandRequestBytes - len(envelope) + 1
	if _, err := prepareServiceCommandRequest("svc_00000000000000000000000000", request(strings.Repeat("x", over))); !errors.Is(err, ErrServiceCommandInvalid) {
		t.Fatalf("arguments one byte over the bound = %v", err)
	}
	if _, err := prepareServiceCommandRequest("svc_00000000000000000000000000", request(strings.Repeat("x", over-1))); err != nil {
		t.Fatalf("arguments exactly at the bound = %v", err)
	}
}

// Only the session manager's launch carries the message limit; the other
// plugins decode their bootstrap strictly and do not know the field.
func TestBootstrapMessageLimitIsForTheSessionManagerOnly(t *testing.T) {
	limits := settings.Settings{MaxMessageBytes: 5000}
	if got := bootstrapMessageLimit("teamup.session-manager", limits); got != 5000 {
		t.Fatalf("session manager limit = %d", got)
	}
	for _, id := range []string{"teamup.discord-bridge", "teamup.webui", "other.plugin"} {
		if got := bootstrapMessageLimit(id, limits); got != 0 {
			t.Fatalf("%s limit = %d", id, got)
		}
	}
	data, _ := json.Marshal(bootstrapDocument{})
	if strings.Contains(string(data), "max_message_bytes") {
		t.Fatalf("an empty limit is written: %s", data)
	}
}

// Widening the request bound for messages leaves results at their own bound.
func TestCommandResultsKeepTheirTighterBound(t *testing.T) {
	result := func(size int) ReportServiceCommandRequest {
		return ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded,
			Result: json.RawMessage(`{"v":"` + strings.Repeat("x", size-len(`{"v":""}`)) + `"}`)}
	}
	if _, err := prepareServiceCommandResult(result(MaxServiceCommandJSONBytes)); err != nil {
		t.Fatalf("a result at the bound = %v", err)
	}
	if _, err := prepareServiceCommandResult(result(MaxServiceCommandJSONBytes + 1)); !errors.Is(err, ErrServiceCommandInvalid) {
		t.Fatalf("a result one byte over = %v", err)
	}
}
