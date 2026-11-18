package localroom

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type clientRecord struct {
	Revision int64
	Body     []byte
}

func recordRevision(raw rawResponse) (int64, error) {
	values := raw.Headers.Values("Teamup-Revision")
	if len(values) != 1 {
		return 0, errors.New("client record omitted its revision")
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != values[0] {
		return 0, errors.New("invalid client record revision")
	}
	return n, nil
}
func (room *Room) clientRecordPath() string {
	return "/v1/members/" + url.PathEscape(room.Attachment().MemberID) + "/client-record"
}

func (room *Room) getClientRecord(ctx context.Context) (clientRecord, uint64, error) {
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	var raw rawResponse
	generation, err := room.doOnSession(ctx, http.MethodGet, room.clientRecordPath(), nil, nil, &raw)
	if err != nil {
		return clientRecord{}, generation, err
	}
	revision, err := recordRevision(raw)
	if err == nil && (raw.Status != 200 && raw.Status != 204 || raw.Status == 204 && revision != 0 || raw.Status == 200 && revision == 0) {
		err = errors.New("inconsistent client record response")
	}
	return clientRecord{Revision: revision, Body: raw.Body}, generation, err
}

func (room *Room) putClientRecord(ctx context.Context, revision int64, body []byte, expectedGeneration uint64) (int64, uint64, error) {
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	var raw rawResponse
	generation, err := room.attemptOnSession(ctx, http.MethodPut, room.clientRecordPath(), func(client *http.Client, handle string) error {
		if !room.IsCurrentSession(expectedGeneration) {
			return errDeliveryGenerationChanged
		}
		return request(ctx, client, http.MethodPut, room.clientRecordPath(), body, handle, map[string]string{"Teamup-Revision": strconv.FormatInt(revision, 10)}, &raw)
	})
	if err != nil {
		if APIErrorCode(err) == "revision_conflict" {
			if current, e := recordRevision(raw); e == nil {
				return current, generation, err
			}
		}
		return revision, generation, err
	}
	next, err := recordRevision(raw)
	if err == nil && (raw.Status != 204 || next != revision+1) {
		err = errors.New("inconsistent client record save revision")
	}
	return next, generation, err
}

var errDeliveryGenerationChanged = errors.New("delivery session generation changed before record save")
