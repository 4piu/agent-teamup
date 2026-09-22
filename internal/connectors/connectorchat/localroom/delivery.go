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

func (room *Room) PendingDeliveries(ctx context.Context, memberID string, limit int) ([]connectorchat.DeliveryDocument, error) {
	if memberID == "" || memberID != room.Attachment().MemberID || limit < 1 || limit > 100 {
		return nil, errors.New("invalid local room delivery query")
	}
	path := "/v1/deliveries?recipient_member_id=" + url.QueryEscape(memberID) + "&state=pending&limit=" + strconv.Itoa(limit)
	var page struct {
		Deliveries []connectorchat.DeliveryDocument `json:"deliveries"`
	}
	if err := room.do(ctx, http.MethodGet, path, nil, nil, &page); err != nil {
		return nil, err
	}
	return page.Deliveries, nil
}

func (room *Room) StartDelivery(ctx context.Context, deliveryID string, expectedRevision int64) (connectorchat.StartedDelivery, error) {
	if deliveryID == "" || expectedRevision < 1 {
		return connectorchat.StartedDelivery{}, errors.New("invalid local room delivery start")
	}
	body, _ := json.Marshal(map[string]any{"expected_revision": expectedRevision})
	var started connectorchat.StartedDelivery
	err := room.do(ctx, http.MethodPost, "/v1/deliveries/"+url.PathEscape(deliveryID)+":start", body, nil, &started)
	return started, err
}

func (room *Room) FinishDelivery(ctx context.Context, delivery connectorchat.DeliveryDocument, outcome connectorchat.DeliveryOutcome) error {
	if delivery.ID == "" || delivery.State != "executing" || delivery.Revision < 2 ||
		(outcome.State != "succeeded" && outcome.State != "failed" && outcome.State != "outcome_unknown") || outcome.Code == "" || outcome.Summary == "" {
		return errors.New("invalid local room delivery finish")
	}
	finish := map[string]any{
		"expected_revision": delivery.Revision,
		"outcome":           outcome.State,
		"code":              outcome.Code,
		"summary":           outcome.Summary,
	}
	if outcome.Result != nil {
		finish["result"] = outcome.Result
	}
	body, _ := json.Marshal(finish)
	return room.do(ctx, http.MethodPost, "/v1/deliveries/"+url.PathEscape(delivery.ID)+":finish", body, nil, nil)
}
