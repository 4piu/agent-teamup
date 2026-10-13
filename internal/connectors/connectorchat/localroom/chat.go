package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func (room *Room) Snapshot(ctx context.Context) (map[string]any, error) {
	return room.getObject(ctx, "/v1/snapshot")
}

func (room *Room) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	if err := room.closedErr(); err != nil {
		return nil, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return nil, errors.New("Teamup agent session is disconnected")
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	a := room.Attachment()
	return connectorchat.LeaveOnce(ctx, connectorchat.PinnedMember{MemberID: a.MemberID, AuthorityEpoch: a.AuthorityEpoch}, input,
		func(ctx context.Context, body []byte, target *map[string]any) error {
			return request(ctx, current.client, http.MethodPost, "/v1/session:leave", body, current.handle, nil, target)
		},
		func() { room.markFenced(ErrMemberDismissed) })
}

func (room *Room) History(ctx context.Context, input connectorchat.HistoryRequest, inbox bool) (map[string]any, error) {
	var watermark *int64
	if input.AfterSequence == nil && input.AtOrBeforeSequence == nil {
		snapshot, err := room.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		value, ok := interfaceInt64(snapshot["through_sequence"])
		if !ok {
			return nil, errors.New("Teamup snapshot omitted its durable watermark")
		}
		watermark = &value
	}
	query, err := connectorchat.HistoryQuery(input, watermark)
	if err != nil {
		return nil, err
	}
	path := "/v1/messages"
	if inbox {
		path = "/v1/members/" + url.PathEscape(room.Attachment().MemberID) + "/inbox"
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	if err := room.readPage(ctx, path, values, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func (room *Room) Send(ctx context.Context, input connectorchat.SendRequest) (map[string]any, error) {
	body, key, err := connectorchat.EncodeSend(input)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	sendCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	err = room.do(sendCtx, http.MethodPost, "/v1/messages", body, map[string]string{"Idempotency-Key": key}, &response)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("Teamup API returned an empty message response")
	}
	response["idempotency_key"] = key
	return response, nil
}

func (room *Room) getObject(ctx context.Context, path string) (map[string]any, error) {
	var response map[string]any
	if err := room.do(ctx, http.MethodGet, path, nil, nil, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func interfaceInt64(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(string(number), 10, 64)
	return parsed, err == nil && parsed >= 0
}

// RoomAdmin makes one coordinator room-administration request on the
// attached agent session (connectorchat.ExecuteRoomAdmin builds it).
func (room *Room) RoomAdmin(ctx context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	// Access is restored first through an ordinary read, which may reattach;
	// only the write itself is never replayed.
	if err := room.EnsureConnected(ctx); err != nil {
		return connectorchat.RoomAdminResponse{}, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return connectorchat.RoomAdminResponse{}, errors.New("Teamup agent session is disconnected")
	}
	// One exchange on the current session, never replayed after a lost
	// response: a revisioned write that went through would come back as a
	// false conflict. The caller reports the outcome as unknown instead.
	// The status tells a create replayed by key (200) from a new one (201).
	answer := &statusResponse{}
	if err := request(ctx, current.client, call.Method, call.Path, call.Body, current.handle, call.Headers(), answer); err != nil {
		return connectorchat.RoomAdminResponse{}, err
	}
	if answer.Body == nil {
		return connectorchat.RoomAdminResponse{}, errors.New("Teamup API returned an empty response")
	}
	return connectorchat.RoomAdminResponse{Status: answer.Status, Body: answer.Body}, nil
}
