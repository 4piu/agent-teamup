package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"net/http"
	"net/url"
	"strconv"
)

// DeliveryState is the attached member's admission state used by native pumps
// to decide whether to request backlog input. It is not execution authority.
type DeliveryState struct {
	Status         string `json:"status"`
	DeliveryPaused bool   `json:"delivery_paused"`
}

// DeliveryState reads only this room's member and never starts the server.
func (room *Room) DeliveryState(ctx context.Context) (DeliveryState, error) {
	var state DeliveryState
	err := room.do(connectorchat.Passive(ctx), http.MethodGet,
		"/v1/members/"+url.PathEscape(room.Attachment().MemberID), nil, nil, &state)
	return state, err
}

func (room *Room) PendingDeliveries(ctx context.Context, memberID string, limit int) ([]connectorchat.DeliveryDocument, error) {
	if memberID == "" || memberID != room.Attachment().MemberID || limit < 1 || limit > 100 {
		return nil, errors.New("invalid local room delivery query")
	}
	path := "/v1/deliveries?recipient_member_id=" + url.QueryEscape(memberID) + "&state=pending&limit=" + strconv.Itoa(limit)
	var page struct {
		Deliveries []connectorchat.DeliveryDocument `json:"deliveries"`
	}
	// A pending-delivery scan is background work, whoever polls it.
	if err := room.do(connectorchat.Passive(ctx), http.MethodGet, path, nil, nil, &page); err != nil {
		return nil, err
	}
	return page.Deliveries, nil
}

// InputTransport pins every operation to the originating logical session.
// Reattachment is a separate lifecycle action, never execution-proof recovery.
func (room *Room) InputTransport() connectorchat.InputTransport {
	return &inputTransport{room: room, session: room.currentSession()}
}

type inputTransport struct {
	room    *Room
	session session
}

func (transport *inputTransport) do(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	if transport.session.client == nil || transport.session.handle == "" {
		return errors.New("Teamup input session disconnected")
	}
	if transport.room.currentSession().generation != transport.session.generation {
		return errors.New("Teamup input session retired; native input must not be repeated")
	}
	return request(ctx, transport.session.client, method, path, body, transport.session.handle, headers, target)
}
func (transport *inputTransport) StartInput(ctx context.Context, key string, input connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	var result connectorchat.StartedInput
	if !connectorchat.ValidIdempotencyKey(key) || (input.Kind != "live" && input.Kind != "backlog") || (input.Kind == "live" && (input.DeliveryID == "" || input.ExpectedRevision < 1)) || (input.Kind == "backlog" && (input.DeliveryID != "" || input.ExpectedRevision != 0)) {
		return result, errors.New("invalid input start")
	}
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	err = transport.do(ctx, http.MethodPost, "/v1/session/delivery-inputs:start", body, map[string]string{"Idempotency-Key": key}, &result)
	return result, err
}
func (transport *inputTransport) InputMessages(ctx context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	var result connectorchat.InputMessagePage
	if id == "" || after < 0 || limit < 1 || limit > 100 {
		return result, errors.New("invalid input page query")
	}
	err := transport.do(ctx, http.MethodGet, "/v1/delivery-inputs/"+url.PathEscape(id)+"/messages?after_index="+strconv.FormatInt(after, 10)+"&limit="+strconv.Itoa(limit), nil, nil, &result)
	return result, err
}
func (transport *inputTransport) FinishInput(ctx context.Context, id string, input connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	var result connectorchat.FinishedInput
	if id == "" || input.ExpectedRevision < 1 {
		return result, errors.New("invalid input finish")
	}
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	err = transport.do(ctx, http.MethodPost, "/v1/delivery-inputs/"+url.PathEscape(id)+":finish", body, nil, &result)
	return result, err
}
func (room *Room) StartInput(ctx context.Context, key string, input connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	return room.InputTransport().StartInput(ctx, key, input)
}
func (room *Room) InputMessages(ctx context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	return room.InputTransport().InputMessages(ctx, id, after, limit)
}
func (room *Room) FinishInput(ctx context.Context, id string, input connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	return room.InputTransport().FinishInput(ctx, id, input)
}
