package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func (room *localRoom) snapshot(ctx context.Context) (map[string]any, error) {
	return room.getObject(ctx, "/v1/snapshot")
}

func (room *localRoom) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	if err := room.closedErr(); err != nil {
		return nil, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return nil, errors.New("Teamup agent session is disconnected")
	}
	ctx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	defer cancel()
	a := room.Attachment()
	return connectorchat.LeaveOnce(ctx, connectorchat.PinnedMember{MemberID: a.MemberID, AuthorityEpoch: a.AuthorityEpoch}, input,
		func(ctx context.Context, body []byte, target *map[string]any) error {
			return localRequest(ctx, current.client, http.MethodPost, "/v1/session:leave", body, current.handle, target)
		},
		func() { room.markFenced(localroom.ErrMemberDismissed) })
}

func (room *localRoom) history(ctx context.Context, input historyRequest, inbox bool) (map[string]any, error) {
	var watermark *int64
	if input.AfterSequence == nil && input.AtOrBeforeSequence == nil {
		snapshot, err := room.snapshot(ctx)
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
	return room.getObject(ctx, path+"?"+query)
}

func (room *localRoom) send(ctx context.Context, input sendRequest) (map[string]any, error) {
	room.mu.RLock()
	timeout := room.sendWaitTimeout
	room.mu.RUnlock()
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, key, err := connectorchat.EncodeSend(input)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	err = room.request(ctx, http.MethodPost, "/v1/messages", body,
		map[string]string{"Idempotency-Key": key}, &response)
	if err == nil {
		if response == nil {
			return nil, errors.New("Teamup API returned an empty message response")
		}
		response["idempotency_key"] = key
		return response, nil
	}
	return nil, err
}

func (room *localRoom) acknowledge(ctx context.Context, throughSequence int64) (map[string]any, error) {
	body, err := connectorchat.EncodeAcknowledgement(throughSequence)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	err = room.request(ctx, http.MethodPut,
		"/v1/members/"+url.PathEscape(room.Attachment().MemberID)+"/inbox-cursor", body, nil, &response)
	return response, err
}

func (room *localRoom) getObject(ctx context.Context, path string) (map[string]any, error) {
	var response map[string]any
	if err := room.request(ctx, http.MethodGet, path, nil, nil, &response); err != nil {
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
