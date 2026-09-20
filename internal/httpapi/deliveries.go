package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type deliveryDocument struct {
	ID                    string          `json:"id"`
	CreationSequence      int64           `json:"creation_sequence"`
	MessageID             string          `json:"message_id"`
	RecipientMemberID     string          `json:"recipient_member_id"`
	PredecessorDeliveryID string          `json:"predecessor_delivery_id,omitempty"`
	MethodID              string          `json:"method_id"`
	ContractVersion       int64           `json:"contract_version"`
	Arguments             json.RawMessage `json:"arguments"`
	State                 string          `json:"state"`
	Revision              int64           `json:"revision"`
	CreatedAt             string          `json:"created_at"`
	UpdatedAt             string          `json:"updated_at"`
	StartedAt             string          `json:"started_at,omitempty"`
	TerminalAt            string          `json:"terminal_at,omitempty"`
	TerminalCode          string          `json:"terminal_code,omitempty"`
	TerminalSummary       string          `json:"terminal_summary,omitempty"`
	Result                json.RawMessage `json:"result,omitempty"`
}

type initialDeliveryDocument struct {
	ID                string          `json:"id"`
	CreationSequence  int64           `json:"creation_sequence"`
	RecipientMemberID string          `json:"recipient_member_id"`
	MethodID          string          `json:"method_id"`
	ContractVersion   int64           `json:"contract_version"`
	Arguments         json.RawMessage `json:"arguments"`
	InitialState      string          `json:"initial_state"`
}

func deliveryToDocument(value chat.Delivery) deliveryDocument {
	return deliveryDocument{
		ID: value.ID, CreationSequence: value.CreationSequence, MessageID: value.MessageID,
		RecipientMemberID: value.RecipientMemberID, PredecessorDeliveryID: value.PredecessorDeliveryID,
		MethodID: value.MethodID, ContractVersion: value.ContractVersion, Arguments: value.Arguments,
		State: string(value.State), Revision: value.Revision, CreatedAt: formatTime(value.CreatedAt),
		UpdatedAt: formatTime(value.UpdatedAt), StartedAt: formatOptionalTime(value.StartedAt),
		TerminalAt: formatOptionalTime(value.TerminalAt), TerminalCode: value.TerminalCode,
		TerminalSummary: value.TerminalSummary, Result: value.Result,
	}
}

func initialDeliveryToDocument(value chat.InitialDelivery) initialDeliveryDocument {
	return initialDeliveryDocument{
		ID: value.ID, CreationSequence: value.CreationSequence,
		RecipientMemberID: value.RecipientMemberID, MethodID: value.MethodID,
		ContractVersion: value.ContractVersion, Arguments: value.Arguments,
		InitialState: value.InitialState,
	}
}

func (server *Server) listDeliveries(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	filter, err := deliveryFilterFromRequest(request)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	page, err := server.repository.ListDeliveries(request.Context(), filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]deliveryDocument, 0, len(page.Deliveries))
	for _, delivery := range page.Deliveries {
		documents = append(documents, deliveryToDocument(delivery))
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"deliveries": documents, "through_creation_sequence": page.ThroughCreationSequence,
		"next_after_creation_sequence": page.NextAfterCreationSequence,
	})
}

func deliveryFilterFromRequest(request *http.Request) (chat.DeliveryFilter, error) {
	if err := validateQuery(request, "after_creation_sequence", "limit", "message_id", "recipient_member_id", "state"); err != nil {
		return chat.DeliveryFilter{}, err
	}
	query := request.URL.Query()
	filter := chat.DeliveryFilter{MessageID: query.Get("message_id"),
		RecipientMemberID: query.Get("recipient_member_id"), State: chat.DeliveryState(query.Get("state"))}
	var err error
	if values, ok := query["after_creation_sequence"]; ok {
		if len(values) != 1 || values[0] == "" {
			return chat.DeliveryFilter{}, errors.New("invalid after_creation_sequence")
		}
		filter.AfterCreationSequence, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || filter.AfterCreationSequence < 0 {
			return chat.DeliveryFilter{}, errors.New("invalid after_creation_sequence")
		}
	}
	if values, ok := query["limit"]; ok {
		if len(values) != 1 || values[0] == "" {
			return chat.DeliveryFilter{}, errors.New("invalid limit")
		}
		filter.Limit, err = strconv.Atoi(values[0])
		if err != nil || filter.Limit < 1 || filter.Limit > 100 {
			return chat.DeliveryFilter{}, errors.New("invalid limit")
		}
	}
	return filter, nil
}

func (server *Server) getDelivery(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	if strings.ContainsRune(request.PathValue("delivery_id"), ':') {
		methodNotAllowed(writer, request)
		return
	}
	value, err := server.repository.GetDelivery(request.Context(), request.PathValue("delivery_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, deliveryToDocument(value))
}

type startDeliveryRequest struct {
	ExpectedRevision *int64 `json:"expected_revision"`
}

func (server *Server) startDelivery(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	var body startDeliveryRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || *body.ExpectedRevision < 1 {
		writeError(writer, invalidRequest(errors.New("expected_revision is required and must be positive")))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	result, err := server.repository.StartDelivery(request.Context(), credential,
		request.PathValue("delivery_id"), chat.StartDeliveryRequest{ExpectedRevision: *body.ExpectedRevision})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	response := map[string]any{"disposition": result.Disposition, "delivery": deliveryToDocument(result.Delivery)}
	if result.Message != nil {
		response["message"] = messageToDocument(*result.Message)
	}
	writeJSON(writer, http.StatusOK, response)
}

type finishDeliveryRequest struct {
	ExpectedRevision *int64          `json:"expected_revision"`
	Outcome          *string         `json:"outcome"`
	Code             *string         `json:"code"`
	Summary          *string         `json:"summary"`
	Result           json.RawMessage `json:"result,omitempty"`
}

func (server *Server) finishDelivery(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	var body finishDeliveryRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || body.Outcome == nil || body.Code == nil || body.Summary == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision, outcome, code, and summary are required")))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	result, err := server.repository.FinishDelivery(request.Context(), credential,
		request.PathValue("delivery_id"), chat.FinishDeliveryRequest{
			ExpectedRevision: *body.ExpectedRevision, Outcome: chat.DeliveryState(*body.Outcome),
			Code: *body.Code, Summary: *body.Summary, Result: body.Result,
		})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"delivery": deliveryToDocument(result.Delivery), "replayed": result.Replayed,
	})
}

type redeliveryRequest struct {
	RecipientMemberID     *string          `json:"recipient_member_id"`
	PredecessorDeliveryID *string          `json:"predecessor_delivery_id"`
	Method                *deliveryRequest `json:"method"`
}

func (server *Server) redeliverMessage(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body redeliveryRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.RecipientMemberID == nil || body.PredecessorDeliveryID == nil || body.Method == nil ||
		body.Method.MethodID == nil || body.Method.ContractVersion == nil || body.Method.Arguments == nil {
		writeError(writer, invalidRequest(errors.New("recipient_member_id, predecessor_delivery_id, and complete method are required")))
		return
	}
	result, err := server.repository.RedeliverDelivery(request.Context(), actor,
		request.PathValue("message_id"), chat.RedeliveryRequest{
			IdempotencyKey: key, RecipientMemberID: *body.RecipientMemberID,
			PredecessorDeliveryID: *body.PredecessorDeliveryID,
			Method: chat.DeliveryMethod{ID: *body.Method.MethodID,
				ContractVersion: *body.Method.ContractVersion, Arguments: *body.Method.Arguments},
		})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	writeJSON(writer, status, map[string]any{
		"delivery": deliveryToDocument(result.Delivery), "idempotency_replayed": result.Replayed,
	})
}
