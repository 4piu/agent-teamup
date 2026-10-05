package httpapi

import (
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
	"net/http"
	"strconv"
	"strings"
)

type deliveryDocument struct {
	ID                    string       `json:"id"`
	CreationSequence      int64        `json:"creation_sequence"`
	MessageID             string       `json:"message_id"`
	RecipientMemberID     string       `json:"recipient_member_id"`
	PredecessorDeliveryID string       `json:"predecessor_delivery_id,omitempty"`
	Priority              string       `json:"priority"`
	State                 string       `json:"state"`
	Revision              int64        `json:"revision"`
	CreatedAt             string       `json:"created_at"`
	UpdatedAt             string       `json:"updated_at"`
	StartedAt             string       `json:"started_at,omitempty"`
	TerminalAt            string       `json:"terminal_at,omitempty"`
	Reason                *chat.Reason `json:"reason"`
}

func deliveryToDocument(v chat.Delivery) deliveryDocument {
	return deliveryDocument{ID: v.ID, CreationSequence: v.CreationSequence, MessageID: v.MessageID, RecipientMemberID: v.RecipientMemberID, PredecessorDeliveryID: v.PredecessorDeliveryID, Priority: v.Priority, State: string(v.State), Revision: v.Revision, CreatedAt: formatTime(v.CreatedAt), UpdatedAt: formatTime(v.UpdatedAt), StartedAt: formatOptionalTime(v.StartedAt), TerminalAt: formatOptionalTime(v.TerminalAt), Reason: v.Reason}
}
func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request, _ session.Session, _ chat.Actor) {
	f, err := deliveryFilterFromRequest(r)
	if err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	p, err := s.repository.ListDeliveries(r.Context(), f)
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	ds := make([]deliveryDocument, 0, len(p.Deliveries))
	for _, v := range p.Deliveries {
		ds = append(ds, deliveryToDocument(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": ds, "through_creation_sequence": p.ThroughCreationSequence, "next_after_creation_sequence": p.NextAfterCreationSequence})
}
func deliveryFilterFromRequest(r *http.Request) (chat.DeliveryFilter, error) {
	if err := validateQuery(r, "after_creation_sequence", "limit", "message_id", "recipient_member_id", "state"); err != nil {
		return chat.DeliveryFilter{}, err
	}
	q := r.URL.Query()
	f := chat.DeliveryFilter{MessageID: q.Get("message_id"), RecipientMemberID: q.Get("recipient_member_id"), State: chat.DeliveryState(q.Get("state"))}
	var err error
	if v, ok := q["after_creation_sequence"]; ok {
		f.AfterCreationSequence, err = strconv.ParseInt(v[0], 10, 64)
		if err != nil || f.AfterCreationSequence < 0 {
			return chat.DeliveryFilter{}, errors.New("invalid after_creation_sequence")
		}
	}
	if v, ok := q["limit"]; ok {
		f.Limit, err = strconv.Atoi(v[0])
		if err != nil || f.Limit < 1 || f.Limit > 100 {
			return chat.DeliveryFilter{}, errors.New("invalid limit")
		}
	}
	return f, nil
}
func (s *Server) getDelivery(w http.ResponseWriter, r *http.Request, _ session.Session, _ chat.Actor) {
	if strings.ContainsRune(r.PathValue("delivery_id"), ':') {
		apiNotFound(w, r)
		return
	}
	v, err := s.repository.GetDelivery(r.Context(), r.PathValue("delivery_id"))
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	writeJSON(w, http.StatusOK, deliveryToDocument(v))
}

type startDeliveryInputRequest struct {
	Kind             string          `json:"kind"`
	DeliveryID       json.RawMessage `json:"delivery_id,omitempty"`
	ExpectedRevision json.RawMessage `json:"expected_revision,omitempty"`
}

func (s *Server) startDeliveryInput(w http.ResponseWriter, r *http.Request, _ session.Session, a chat.Actor) {
	key, err := idempotencyKey(r.Header)
	if err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	var b startDeliveryInputRequest
	if err := decodeStrict(r, &b); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	req := chat.StartDeliveryInputRequest{IdempotencyKey: key, Kind: b.Kind}
	switch b.Kind {
	case "live":
		if json.Unmarshal(b.DeliveryID, &req.DeliveryID) != nil || json.Unmarshal(b.ExpectedRevision, &req.ExpectedRevision) != nil || req.DeliveryID == "" || req.ExpectedRevision < 1 {
			writeError(w, invalidRequest(errors.New("live input requires delivery_id and positive expected_revision")))
			return
		}
	case "backlog":
		if b.DeliveryID != nil || b.ExpectedRevision != nil {
			writeError(w, invalidRequest(errors.New("backlog input accepts only kind")))
			return
		}
	default:
		writeError(w, invalidRequest(errors.New("kind must be live or backlog")))
		return
	}
	result, err := s.repository.StartDeliveryInput(r.Context(), a, req)
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	if result.Input == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"input": result.Input, "idempotency_replayed": result.Replayed})
}
func (s *Server) listDeliveryInputMessages(w http.ResponseWriter, r *http.Request, _ session.Session, a chat.Actor) {
	if err := validateQuery(r, "after_index", "limit"); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	var after int64
	limit := 100
	var err error
	if v, ok := r.URL.Query()["after_index"]; ok {
		after, err = strconv.ParseInt(v[0], 10, 64)
		if err != nil || after < 0 {
			writeError(w, invalidRequest(errors.New("invalid after_index")))
			return
		}
	}
	if v, ok := r.URL.Query()["limit"]; ok {
		limit, err = strconv.Atoi(v[0])
		if err != nil || limit < 1 || limit > 100 {
			writeError(w, invalidRequest(errors.New("invalid limit")))
			return
		}
	}
	p, err := s.repository.ListDeliveryInputMessages(r.Context(), a, r.PathValue("input_id"), after, limit)
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	type inputMessageDocument struct {
		Index      int64                   `json:"index"`
		DeliveryID string                  `json:"delivery_id"`
		Message    messageDocument         `json:"message"`
		Names      chat.DeliveryInputNames `json:"names"`
	}
	messages := make([]inputMessageDocument, 0, len(p.Messages))
	for _, value := range p.Messages {
		messages = append(messages, inputMessageDocument{Index: value.Index, DeliveryID: value.DeliveryID, Message: messageToDocument(value.Message), Names: value.Names})
	}
	writeJSON(w, http.StatusOK, map[string]any{"input_id": p.InputID, "messages": messages, "next_after_index": p.NextAfterIndex})
}
func (s *Server) finishDeliveryInput(w http.ResponseWriter, r *http.Request, _ session.Session, a chat.Actor) {
	var b chat.FinishDeliveryInputRequest
	if err := decodeStrictRequired(r, &b, maxRequestBodyBytes, "expected_revision", "outcome", "boundary", "reason", "priority_result", "native_correlation"); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	result, err := s.repository.FinishDeliveryInput(r.Context(), a, r.PathValue("input_id"), b)
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"input": result.Input, "idempotency_replayed": result.Replayed})
}
func (s *Server) clearQueue(w http.ResponseWriter, r *http.Request, _ session.Session, a chat.Actor) {
	key, err := idempotencyKey(r.Header)
	if err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if err := requireEmptyObjectOrBody(r); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	result, err := s.repository.ClearQueue(r.Context(), a, r.PathValue("member_id"), key)
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type redeliveryRequest struct {
	RecipientMemberID     string          `json:"recipient_member_id"`
	PredecessorDeliveryID string          `json:"predecessor_delivery_id"`
	Priority              messagePriority `json:"priority"`
}

func (s *Server) redeliverMessage(w http.ResponseWriter, r *http.Request, _ session.Session, a chat.Actor) {
	key, err := idempotencyKey(r.Header)
	if err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	var b redeliveryRequest
	if err := decodeStrict(r, &b); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	result, err := s.repository.RedeliverDelivery(r.Context(), a, r.PathValue("message_id"), chat.RedeliveryRequest{IdempotencyKey: key, RecipientMemberID: b.RecipientMemberID, PredecessorDeliveryID: b.PredecessorDeliveryID, Priority: string(b.Priority)})
	if err != nil {
		writeError(w, mapError(err))
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"delivery": deliveryToDocument(result.Delivery), "idempotency_replayed": result.Replayed})
}
