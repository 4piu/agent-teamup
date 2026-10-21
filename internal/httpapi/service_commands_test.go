package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

const fixtureCommandID = "cmd_00000000000000000000000000"

type fixtureServiceCommands struct {
	handle      string
	command     plugins.ServiceCommand
	submit      plugins.SubmitServiceCommandRequest
	claimEmpty  bool
	report      plugins.ReportServiceCommandRequest
	cancelledID string
	reportErr   error
	application string
	listOptions plugins.ServiceCommandListOptions
}

func newFixtureServiceCommands(handle string) *fixtureServiceCommands {
	now := time.Date(2026, time.September, 20, 12, 0, 0, 0, time.UTC)
	return &fixtureServiceCommands{handle: handle, command: plugins.ServiceCommand{
		CreationSequence: 1, AcceptedSequence: 1, ID: fixtureCommandID, ServiceID: fixtureServiceID,
		ServiceSessionID: "ses_00000000000000000000000000",
		OperationID:      "echo", OperationVersion: 1, Arguments: json.RawMessage(`{"value":"hello"}`),
		RequesterRole: plugins.CallerOperator, IdempotencyKey: "private-key",
		State: plugins.ServiceCommandAccepted, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}}
}

func (fixture *fixtureServiceCommands) SubmitServiceCommand(
	_ context.Context,
	_ session.Session,
	serviceID string,
	request plugins.SubmitServiceCommandRequest,
) (plugins.SubmitServiceCommandResult, error) {
	fixture.submit = request
	fixture.command.ServiceID = serviceID
	return plugins.SubmitServiceCommandResult{Command: fixture.command}, nil
}

func (fixture *fixtureServiceCommands) ClaimServiceCommand(_ context.Context, credential session.Credential) (*plugins.ServiceCommand, error) {
	if string(credential) != fixture.handle {
		return nil, session.ErrUnauthenticated
	}
	if fixture.claimEmpty {
		return nil, nil
	}
	command := fixture.command
	command.State, command.Revision = plugins.ServiceCommandDispatched, 2
	return &command, nil
}

func (fixture *fixtureServiceCommands) CancelServiceCommand(
	_ context.Context,
	_ session.Session,
	commandID string,
) (plugins.ServiceCommand, error) {
	fixture.cancelledID = commandID
	command := fixture.command
	command.State, command.Revision = plugins.ServiceCommandCancelled, 2
	return command, nil
}

func (fixture *fixtureServiceCommands) ReportServiceCommandResult(
	_ context.Context,
	credential session.Credential,
	_ string,
	request plugins.ReportServiceCommandRequest,
) (plugins.ServiceCommand, error) {
	if string(credential) != fixture.handle {
		return plugins.ServiceCommand{}, session.ErrUnauthenticated
	}
	fixture.report = request
	command := fixture.command
	command.State, command.Revision, command.Result = request.Outcome, 3, request.Result
	return command, nil
}

func (fixture *fixtureServiceCommands) ReportServiceCommandEvidence(ctx context.Context, credential session.Credential, commandID string, request plugins.ReportServiceCommandRequest) (plugins.ServiceCommandReportResult, error) {
	command, err := fixture.ReportServiceCommandResult(ctx, credential, commandID, request)
	if err == nil {
		err = fixture.reportErr
	}
	application := fixture.application
	if application == "" {
		application = "applied"
	}
	return plugins.ServiceCommandReportResult{Command: command, Report: plugins.ServiceCommandReportReceipt{ReportKey: request.ReportKey, Application: application}}, err
}

func TestServiceCommandRecordedConflictCarriesReceipt(t *testing.T) {
	api := newAPIFixture(t, nil)
	serviceHandle := strings.Repeat("A", 43)
	commands := newFixtureServiceCommands(serviceHandle)
	commands.reportErr = plugins.ErrServiceCommandStateConflict
	commands.application = "conflict_recorded"
	api.server.serviceCommands = commands
	response := api.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":report-result",
		`{"report_key":"report-conflict","kind":"ordinary","outcome":"succeeded","result":{}}`, serviceHandle, nil)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"report_key":"report-conflict"`) || !strings.Contains(response.Body.String(), `"application":"conflict_recorded"`) {
		t.Fatalf("recorded conflict status=%d body=%s", response.Code, response.Body.String())
	}
	commands.application = ""
	response = api.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":report-result",
		`{"report_key":"report-bare","kind":"ordinary","outcome":"succeeded","result":{}}`, serviceHandle, nil)
	if response.Code != http.StatusConflict || strings.Contains(response.Body.String(), `"report"`) {
		t.Fatalf("bare conflict status=%d body=%s", response.Code, response.Body.String())
	}
}

func (fixture *fixtureServiceCommands) GetServiceCommand(
	_ context.Context,
	_ session.Session,
	_ string,
) (plugins.ServiceCommand, error) {
	return fixture.command, nil
}

func (fixture *fixtureServiceCommands) ListServiceCommands(
	_ context.Context,
	_ session.Session,
	_ int64,
	_ int,
) (plugins.ServiceCommandPage, error) {
	return plugins.ServiceCommandPage{Commands: []plugins.ServiceCommand{fixture.command}, ThroughSequence: 1}, nil
}
func (fixture *fixtureServiceCommands) ListServiceCommandsOrdered(_ context.Context, _ session.Session, options plugins.ServiceCommandListOptions) (plugins.ServiceCommandPage, error) {
	fixture.listOptions = options
	next := int64(1)
	return plugins.ServiceCommandPage{Commands: []plugins.ServiceCommand{fixture.command}, ThroughSequence: 1, HasMore: true, NextBeforeCreationSequence: &next}, nil
}

func (fixture *fixtureServiceCommands) AbandonServiceCommand(_ context.Context, _ session.Session, _ string, _ plugins.AbandonServiceCommandRequest) (plugins.AbandonServiceCommandResult, error) {
	return plugins.AbandonServiceCommandResult{}, plugins.ErrServiceCommandNotFound
}

func (fixture *fixtureServiceCommands) RecordServiceCommandCancel(_ context.Context, _, _, _ string, _ plugins.RecordServiceCommandCancelRequest) (plugins.RecordServiceCommandCancelResult, error) {
	return plugins.RecordServiceCommandCancelResult{}, plugins.ErrServiceCommandNotFound
}

func TestServiceCommandRoutesSeparateRoomAndServiceAuthentication(t *testing.T) {
	api := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, api, false)
	serviceHandle := strings.Repeat("A", 43)
	commands := newFixtureServiceCommands(serviceHandle)
	api.server.serviceCommands = commands

	response := api.request(http.MethodPost, "/v1/services/"+fixtureServiceID+"/commands",
		`{"operation_id":"echo","operation_version":1,"arguments":{"value":"hello"},"correlation_id":"task-1"}`,
		operator, map[string]string{"Idempotency-Key": "invoke-1"})
	if response.Code != http.StatusCreated || commands.submit.IdempotencyKey != "invoke-1" ||
		commands.submit.OperationID != "echo" || strings.Contains(response.Body.String(), "service_session_id") ||
		strings.Contains(response.Body.String(), "private-key") {
		t.Fatalf("submit status=%d request=%#v body=%s", response.Code, commands.submit, response.Body.String())
	}

	for _, path := range []string{"/v1/service-commands", "/v1/service-commands/" + fixtureCommandID} {
		response = api.request(http.MethodGet, path, "", operator, nil)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), fixtureCommandID) {
			t.Fatalf("read %s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	response = api.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":cancel", "", operator, nil)
	if response.Code != http.StatusOK || commands.cancelledID != fixtureCommandID {
		t.Fatalf("cancel status=%d id=%q body=%s", response.Code, commands.cancelledID, response.Body.String())
	}

	response = api.request(http.MethodPost, "/v1/service-commands:claim", "", serviceHandle, nil)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("claim status=%d body=%s", response.Code, response.Body.String())
	}
	response = api.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":report-result",
		`{"report_key":"report-1","kind":"ordinary","outcome":"succeeded","result":{"echoed":"hello"}}`, serviceHandle, nil)
	if response.Code != http.StatusOK || commands.report.Outcome != plugins.ServiceCommandSucceeded {
		t.Fatalf("report status=%d report=%#v body=%s", response.Code, commands.report, response.Body.String())
	}
	if response := api.request(http.MethodPost, "/v1/service-commands:claim", "", operator, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("operator claim status=%d body=%s", response.Code, response.Body.String())
	}
	if response := api.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":report-result",
		`{"report_key":"report-1","kind":"ordinary","outcome":"succeeded","result":{"echoed":"hello"}}`, operator, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("operator report status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestServiceCommandPaginationOrderAndCursors(t *testing.T) {
	for _, test := range []struct {
		query string
		ok    bool
		desc  bool
		limit int
	}{
		{"?order=desc&limit=200", true, true, 200}, {"?order=asc&after_creation_sequence=4&limit=100", true, false, 100},
		{"?order=desc&before_creation_sequence=9&limit=201", false, false, 0}, {"?order=desc&after_creation_sequence=1", false, false, 0}, {"?before_creation_sequence=9", false, false, 0}, {"?after_creation_sequence=1&before_creation_sequence=9", false, false, 0}, {"?order=desc&after_creation_sequence=0&before_creation_sequence=9", false, false, 0},
	} {
		request := httptest.NewRequest(http.MethodGet, "/v1/service-commands"+test.query, nil)
		options, err := serviceCommandPagination(request)
		if (err == nil) != test.ok {
			t.Fatalf("%s err=%v", test.query, err)
		}
		if test.ok && (options.Desc != test.desc || options.Limit != test.limit) {
			t.Fatalf("%s options=%#v", test.query, options)
		}
	}
}

func TestServiceCommandDescendingResponseCarriesBackwardCursor(t *testing.T) {
	api := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, api, false)
	commands := newFixtureServiceCommands(strings.Repeat("A", 43))
	api.server.serviceCommands = commands
	response := api.request(http.MethodGet, "/v1/service-commands?order=desc&before_creation_sequence=9&limit=200", "", operator, nil)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"next_before_creation_sequence":1`) || !commands.listOptions.Desc || commands.listOptions.BeforeSequence != 9 || commands.listOptions.Limit != 200 {
		t.Fatalf("descending response status=%d options=%#v body=%s", response.Code, commands.listOptions, response.Body.String())
	}
}

func TestServiceCommandClaimEmptyAndStrictRequests(t *testing.T) {
	api := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, api, false)
	serviceHandle := strings.Repeat("A", 43)
	commands := newFixtureServiceCommands(serviceHandle)
	commands.claimEmpty = true
	api.server.serviceCommands = commands
	if response := api.request(http.MethodPost, "/v1/service-commands:claim", "", serviceHandle, nil); response.Code != http.StatusNoContent {
		t.Fatalf("empty claim status=%d body=%s", response.Code, response.Body.String())
	}
	for _, test := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/v1/services/" + fixtureServiceID + "/commands", `{"operation_id":"echo","operation_version":1,"arguments":{},"unknown":true}`},
		{http.MethodPost, "/v1/service-commands/" + fixtureCommandID + ":report-result", `{"report_key":"report-1","kind":"ordinary","outcome":"succeeded","result":{},"unknown":true}`},
	} {
		handle := operator
		if strings.Contains(test.path, "report-result") {
			handle = serviceHandle
		}
		response := api.request(test.method, test.path, test.body, handle, map[string]string{"Idempotency-Key": "strict"})
		if response.Code != http.StatusBadRequest {
			t.Fatalf("strict request %s status=%d body=%s", test.path, response.Code, response.Body.String())
		}
	}
}

func TestServiceCommandReportFormsAndDrainRouting(t *testing.T) {
	api := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, api, false)
	serviceHandle := strings.Repeat("A", 43)
	commands := newFixtureServiceCommands(serviceHandle)
	server, err := New(Config{
		Repository: api.repo, ServiceCommands: commands,
		Ready: func() bool { return false },
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	api.server, api.handler = server, mux

	for _, body := range []string{
		`{"report_key":"report-1","kind":"ordinary","outcome":"succeeded","result":{"echoed":"hello"}}`,
		`{"report_key":"report-2","kind":"ordinary","outcome":"failed","failure_code":"rejected","failure_summary":"service rejected the command"}`,
		`{"report_key":"report-3","kind":"ordinary","outcome":"outcome_unknown","failure_code":"native_unknown","failure_summary":"native outcome is unknown"}`,
	} {
		response := api.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":report-result", body, serviceHandle, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("report during drain status=%d body=%s", response.Code, response.Body.String())
		}
	}
	claim := api.request(http.MethodPost, "/v1/service-commands:claim", "", serviceHandle, nil)
	if claim.Code != http.StatusServiceUnavailable || !bytes.Contains(claim.Body.Bytes(), []byte(`"server_stopping"`)) {
		t.Fatalf("claim during drain status=%d body=%s", claim.Code, claim.Body.String())
	}
	ordinary := api.request(http.MethodGet, "/v1/service-commands", "", operator, nil)
	if ordinary.Code != http.StatusServiceUnavailable || !bytes.Contains(ordinary.Body.Bytes(), []byte(`"server_stopping"`)) {
		t.Fatalf("ordinary request during drain status=%d body=%s", ordinary.Code, ordinary.Body.String())
	}
}

func TestServiceCommandRoutesPreserveMethodMismatchSemantics(t *testing.T) {
	api := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, api, false)
	api.server.serviceCommands = newFixtureServiceCommands(strings.Repeat("A", 43))
	for _, test := range []struct{ method, path string }{
		{http.MethodGet, "/v1/services/" + fixtureServiceID + "/commands"},
		{http.MethodPost, "/v1/service-commands"},
		{http.MethodPost, "/v1/service-commands/" + fixtureCommandID},
		{http.MethodGet, "/v1/service-commands/" + fixtureCommandID + ":cancel"},
		{http.MethodGet, "/v1/service-commands/" + fixtureCommandID + ":report-result"},
		{http.MethodGet, "/v1/service-commands:claim"},
	} {
		response := api.request(test.method, test.path, "", operator, nil)
		if response.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status=%d body=%s", test.method, test.path, response.Code, response.Body.String())
		}
	}
}
