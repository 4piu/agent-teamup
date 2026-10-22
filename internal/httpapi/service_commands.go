package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/protocol/limits"
)

type ServiceCommands interface {
	SubmitServiceCommand(context.Context, session.Session, string, plugins.SubmitServiceCommandRequest) (plugins.SubmitServiceCommandResult, error)
	ClaimServiceCommand(context.Context, session.Credential) (*plugins.ServiceCommand, error)
	CancelServiceCommand(context.Context, session.Session, string) (plugins.ServiceCommand, error)
	ReportServiceCommandResult(context.Context, session.Credential, string, plugins.ReportServiceCommandRequest) (plugins.ServiceCommand, error)
	ReportServiceCommandEvidence(context.Context, session.Credential, string, plugins.ReportServiceCommandRequest) (plugins.ServiceCommandReportResult, error)
	GetServiceCommand(context.Context, session.Session, string) (plugins.ServiceCommand, error)
	ListServiceCommandsOrdered(context.Context, session.Session, plugins.ServiceCommandListOptions) (plugins.ServiceCommandPage, error)
	AbandonServiceCommand(context.Context, session.Session, string, plugins.AbandonServiceCommandRequest) (plugins.AbandonServiceCommandResult, error)
	RecordServiceCommandCancel(context.Context, string, string, string, plugins.RecordServiceCommandCancelRequest) (plugins.RecordServiceCommandCancelResult, error)
}

const (
	maxServiceCommandBodyBytes       = limits.MaxServiceCommandReportRequestBytes
	maxServiceCommandSubmitBodyBytes = plugins.MaxServiceCommandRequestBytes + 8<<10
)

type serviceCommandDocument struct {
	CreationSequence  int64                        `json:"creation_sequence"`
	AcceptedSequence  int64                        `json:"accepted_sequence"`
	ID                string                       `json:"command_id"`
	ServiceID         string                       `json:"service_id"`
	OperationID       string                       `json:"operation_id"`
	OperationVersion  int                          `json:"operation_version"`
	Destructive       bool                         `json:"destructive"`
	Arguments         json.RawMessage              `json:"arguments"`
	RequesterRole     plugins.CallerRole           `json:"requester_role"`
	RequesterMemberID string                       `json:"requester_member_id,omitempty"`
	CorrelationID     string                       `json:"correlation_id,omitempty"`
	State             plugins.ServiceCommandState  `json:"state"`
	RequestOutcome    *plugins.ServiceCommandState `json:"request_outcome"`
	Revision          int64                        `json:"revision"`
	CreatedAt         string                       `json:"created_at"`
	UpdatedAt         string                       `json:"updated_at"`
	DispatchedAt      string                       `json:"dispatched_at,omitempty"`
	TerminalAt        string                       `json:"terminal_at,omitempty"`
	TerminalCode      string                       `json:"terminal_code,omitempty"`
	TerminalSummary   string                       `json:"terminal_summary,omitempty"`
	Result            json.RawMessage              `json:"result,omitempty"`
	EffectAuthority   *chat.EffectAuthority        `json:"effect_authority,omitempty"`
}

func serviceCommandToDocument(value plugins.ServiceCommand) serviceCommandDocument {
	document := serviceCommandDocument{
		CreationSequence: value.CreationSequence, AcceptedSequence: value.AcceptedSequence, ID: value.ID, ServiceID: value.ServiceID,
		OperationID: value.OperationID, OperationVersion: value.OperationVersion,
		Destructive: value.Destructive, Arguments: value.Arguments,
		RequesterRole: value.RequesterRole, RequesterMemberID: value.RequesterMemberID,
		CorrelationID: value.CorrelationID, State: value.State, RequestOutcome: value.RequestOutcome, Revision: value.Revision,
		CreatedAt: formatTime(value.CreatedAt), UpdatedAt: formatTime(value.UpdatedAt),
		TerminalCode: value.TerminalCode, TerminalSummary: value.TerminalSummary, Result: value.Result,
	}
	if value.DispatchedAt != nil {
		document.DispatchedAt = formatTime(*value.DispatchedAt)
	}
	if value.TerminalAt != nil {
		document.TerminalAt = formatTime(*value.TerminalAt)
	}
	if value.State == plugins.ServiceCommandDispatched && (value.OperationID == "worker.spawn" || value.OperationID == "worker.enroll" || value.OperationID == "controller.acquire" || value.OperationID == "worker.clear") {
		document.EffectAuthority = &chat.EffectAuthority{CommandID: value.ID, Epoch: value.EffectEpoch}
	}
	return document
}

type submitServiceCommandBody struct {
	OperationID      string          `json:"operation_id"`
	OperationVersion int             `json:"operation_version"`
	Arguments        json.RawMessage `json:"arguments"`
	CorrelationID    string          `json:"correlation_id,omitempty"`
}

func (server *Server) submitServiceCommand(
	writer http.ResponseWriter,
	request *http.Request,
	snapshot session.Session,
	_ chat.Actor,
) {
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	serviceID := request.PathValue("service_id")
	if err := identity.Validate(serviceID, "svc"); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid service ID")))
		return
	}
	var body submitServiceCommandBody
	if err := decodeStrictLimit(request, &body, maxServiceCommandSubmitBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.serviceCommands.SubmitServiceCommand(request.Context(), snapshot, serviceID, plugins.SubmitServiceCommandRequest{
		OperationID: body.OperationID, OperationVersion: body.OperationVersion,
		Arguments: body.Arguments, CorrelationID: body.CorrelationID,
		IdempotencyKey: key,
	})
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	writeJSON(writer, status, map[string]any{
		"command": serviceCommandToDocument(result.Command), "accepted_sequence": result.Command.AcceptedSequence, "idempotency_replayed": result.Replayed,
	})
}

func (server *Server) listServiceCommands(
	writer http.ResponseWriter,
	request *http.Request,
	snapshot session.Session,
	_ chat.Actor,
) {
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	options, err := serviceCommandPagination(request)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	page, err := server.serviceCommands.ListServiceCommandsOrdered(request.Context(), snapshot, options)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	documents := make([]serviceCommandDocument, 0, len(page.Commands))
	for _, command := range page.Commands {
		documents = append(documents, serviceCommandToDocument(command))
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"commands": documents, "through_creation_sequence": page.ThroughSequence, "has_more": page.HasMore, "next_before_creation_sequence": page.NextBeforeCreationSequence,
	})
}

func serviceCommandPagination(request *http.Request) (plugins.ServiceCommandListOptions, error) {
	if err := validateQuery(request, "after_creation_sequence", "before_creation_sequence", "limit", "order"); err != nil {
		return plugins.ServiceCommandListOptions{}, err
	}
	query := request.URL.Query()
	var options plugins.ServiceCommandListOptions
	var limit int
	var err error
	if values, present := query["order"]; present {
		if len(values) != 1 || (values[0] != "asc" && values[0] != "desc") {
			return options, errors.New("invalid order")
		}
		options.Desc = values[0] == "desc"
	}
	if values, present := query["after_creation_sequence"]; present {
		if len(values) != 1 || values[0] == "" {
			return options, errors.New("invalid after_creation_sequence")
		}
		options.AfterSequence, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || options.AfterSequence < 0 {
			return options, errors.New("invalid after_creation_sequence")
		}
	}
	if values, present := query["before_creation_sequence"]; present {
		if len(values) != 1 || values[0] == "" {
			return options, errors.New("invalid before_creation_sequence")
		}
		options.BeforeSequence, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || options.BeforeSequence < 1 {
			return options, errors.New("invalid before_creation_sequence")
		}
	}
	_, afterPresent := query["after_creation_sequence"]
	_, beforePresent := query["before_creation_sequence"]
	if afterPresent && beforePresent {
		return options, errors.New("after_creation_sequence and before_creation_sequence are mutually exclusive")
	}
	if options.Desc && options.AfterSequence != 0 {
		return options, errors.New("after_creation_sequence is not valid with descending order")
	}
	if !options.Desc && options.BeforeSequence != 0 {
		return options, errors.New("before_creation_sequence requires descending order")
	}
	if values, present := query["limit"]; present {
		if len(values) != 1 || values[0] == "" {
			return options, errors.New("invalid limit")
		}
		limit, err = strconv.Atoi(values[0])
		max := 100
		if options.Desc {
			max = 200
		}
		if err != nil || limit < 1 || limit > max {
			return options, errors.New("invalid limit")
		}
	}
	options.Limit = limit
	return options, nil
}

func (server *Server) getServiceCommand(
	writer http.ResponseWriter,
	request *http.Request,
	snapshot session.Session,
	_ chat.Actor,
) {
	commandID := request.PathValue("command_id")
	if prefix, found := strings.CutSuffix(commandID, ":cancel"); found && identity.Validate(prefix, "cmd") == nil {
		methodNotAllowed(writer, request)
		return
	}
	if prefix, found := strings.CutSuffix(commandID, ":report-result"); found && identity.Validate(prefix, "cmd") == nil {
		methodNotAllowed(writer, request)
		return
	}
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	command, err := server.serviceCommands.GetServiceCommand(request.Context(), snapshot, commandID)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"command": serviceCommandToDocument(command)})
}

func (server *Server) serviceCommandActionRoute(writer http.ResponseWriter, request *http.Request) {
	value := request.PathValue("command_action")
	index := strings.LastIndexByte(value, ':')
	if index < 0 && identity.Validate(value, "cmd") == nil {
		methodNotAllowed(writer, request)
		return
	}
	if index <= 0 {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	request.SetPathValue("command_id", value[:index])
	switch value[index+1:] {
	case "cancel":
		server.authenticatedNoQuery(server.cancelServiceCommand)(writer, request)
	case "report-result":
		server.reportServiceCommandResult(writer, request)
	case "abandon":
		server.authenticatedNoQuery(server.abandonServiceCommand)(writer, request)
	case "record-cancel":
		server.recordServiceCommandCancel(writer, request)
	default:
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
	}
}

func (server *Server) recordServiceCommandCancel(writer http.ResponseWriter, request *http.Request) {
	actor, auth, ok := server.cleanupServiceActor(writer, request, false)
	if !ok {
		return
	}
	var body plugins.RecordServiceCommandCancelRequest
	if err := decodeStrictLimit(request, &body, maxServiceCommandBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.serviceCommands.RecordServiceCommandCancel(request.Context(), actor.ServiceID, actor.SessionID, request.PathValue("command_id"), body)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, result)
}

func (server *Server) abandonServiceCommand(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	writer.Header().Set("Cache-Control", "no-store")
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	var body struct {
		ExpectedRevision *int64 `json:"expected_revision"`
		Confirm          *bool  `json:"confirm"`
	}
	if err := decodeStrictLimit(request, &body, maxServiceCommandBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || body.Confirm == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision and confirm are required")))
		return
	}
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.serviceCommands.AbandonServiceCommand(request.Context(), snapshot, request.PathValue("command_id"), plugins.AbandonServiceCommandRequest{ExpectedRevision: *body.ExpectedRevision, Confirm: *body.Confirm, IdempotencyKey: key})
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"command": serviceCommandToDocument(result.Command), "abandon": result.Abandon, "replayed": result.Replayed})
}

func (server *Server) cancelServiceCommand(
	writer http.ResponseWriter,
	request *http.Request,
	snapshot session.Session,
	_ chat.Actor,
) {
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	command, err := server.serviceCommands.CancelServiceCommand(request.Context(), snapshot, request.PathValue("command_id"))
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"command": serviceCommandToDocument(command)})
}

func (server *Server) claimServiceCommand(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	command, err := server.serviceCommands.ClaimServiceCommand(request.Context(), credential)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	if command == nil {
		writer.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"command": serviceCommandToDocument(*command)})
}

func (server *Server) reportServiceCommandResult(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if server.serviceCommands == nil {
		writeServiceCommandsUnavailable(writer)
		return
	}
	var body plugins.ReportServiceCommandRequest
	if err := decodeStrictLimit(request, &body, maxServiceCommandBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	if err = waitTestServiceReportGate(request.Context()); err != nil {
		writeError(writer, mapError(err))
		return
	}
	result, err := server.serviceCommands.ReportServiceCommandEvidence(
		request.Context(), credential, request.PathValue("command_id"), body,
	)
	if err != nil {
		mapped := mapPluginError(err)
		if result.Report.Application == "conflict_recorded" {
			writeReportError(writer, mapped, result.Report)
		} else {
			writeError(writer, mapped)
		}
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"command": serviceCommandToDocument(result.Command), "report": result.Report})
}

func waitTestServiceReportGate(ctx context.Context) error {
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") != "1" {
		return nil
	}
	base := os.Getenv("TEAMUP_TEST_SERVICE_REPORT_GATE")
	if base == "" {
		return nil
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) != base {
		return errors.New("invalid test service-report gate")
	}
	if _, err := os.Stat(base + ".enabled"); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	file, err := os.OpenFile(base+".entered", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err = os.Stat(base + ".release"); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func writeServiceCommandsUnavailable(writer http.ResponseWriter) {
	writeError(writer, apiError{
		Status: http.StatusServiceUnavailable, Code: "plugin_unavailable", Message: "service command broker is unavailable",
	})
}
