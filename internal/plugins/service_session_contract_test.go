package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// room.md §§2–4: admission belongs to the service, dispatch to one session.
func TestCommandAcceptedSurvivesSessionAndUnknownIsFinal(t *testing.T) {
	fixture, host, first := newServiceCommandFixture(t)
	ctx := context.Background()
	submit := func(key string) ServiceCommand {
		t.Helper()
		v, err := host.SubmitServiceCommand(ctx, fixture.actor, first.ServiceID, SubmitServiceCommandRequest{OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"session"}`), IdempotencyKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return v.Command
	}
	dispatched := submit("dispatched-session")
	if _, err := fixture.repository.ClaimServiceCommand(ctx, first.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	accepted := submit("accepted-next-session")
	if err := fixture.repository.RevokeServiceSession(ctx, first.ServiceID, "process_exit"); err != nil {
		t.Fatal(err)
	}
	unknown, err := fixture.repository.GetServiceCommand(ctx, fixture.actor, dispatched.ID)
	if err != nil || unknown.State != ServiceCommandOutcomeUnknown || unknown.TerminalCode != "session_ended" || unknown.TerminalSummary != "The service stopped before it finished this command." {
		t.Errorf("lost dispatch: %+v, %v", unknown, err)
	}
	next, err := fixture.repository.IssueServiceSession(ctx, first.PluginID, LaunchRecovery)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := fixture.repository.ClaimServiceCommand(ctx, next.Issued.Handle)
	if err != nil || claimed == nil || claimed.ID != accepted.ID {
		t.Errorf("next session claim: %+v, %v", claimed, err)
	}
	if _, err := fixture.repository.ReportServiceCommandResult(ctx, next.Issued.Handle, dispatched.ID, ReportServiceCommandRequest{Outcome: ServiceCommandSucceeded, Result: json.RawMessage(`{"echoed":"session"}`)}); !errors.Is(err, ErrServiceCommandNotThisSession) {
		t.Errorf("new session result error=%v, want not_this_session", err)
	}
}

func TestFirstReadyResetsAllResourcesOnceWithoutWireGeneration(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, first := changeTestSession(t, fixture)
	ctx := context.Background()
	publish := func(a ServiceSession, revision int64) {
		t.Helper()
		if _, err := fixture.repository.publishServiceChanges(ctx, a, permissiveChangeDeclaration, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "bnd_a", Revision: revision}}}); err != nil {
			t.Fatal(err)
		}
	}
	publish(auth, 9)
	if err := fixture.repository.RevokeServiceSession(ctx, first.ServiceID, "process_exit"); err != nil {
		t.Fatal(err)
	}
	next, err := fixture.repository.IssueServiceSession(ctx, first.PluginID, LaunchRecovery)
	if err != nil {
		t.Fatal(err)
	}
	live, err := fixture.repository.AuthenticateService(ctx, next.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.markServiceReady(ctx, live); err != nil {
		t.Fatal(err)
	}
	var tombstone int
	if err := fixture.store.DB().QueryRow(`SELECT tombstone FROM service_resources WHERE service_id=? AND resource_id='bnd_a'`, next.ServiceID).Scan(&tombstone); err != nil || tombstone != 1 {
		t.Errorf("first ready did not tombstone resource: %d, %v", tombstone, err)
	}
	publish(live, 1)
	if err := fixture.repository.markServiceReady(ctx, live); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.DB().QueryRow(`SELECT tombstone FROM service_resources WHERE service_id=? AND resource_id='bnd_a'`, next.ServiceID).Scan(&tombstone); err != nil || tombstone != 0 {
		t.Errorf("later ready reset current resources: %d, %v", tombstone, err)
	}
	if n := queryPluginCount(t, fixture.store, `SELECT count(*) FROM durable_events WHERE event_type='service.resources.reset'`); n != 2 {
		t.Errorf("reset count=%d", n)
	}
	context, err := fixture.repository.ServiceContext(ctx, next.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(context)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if _, exists := document["service_generation"]; exists {
		t.Error("service context exposes removed generation")
	}
}
