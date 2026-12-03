package localroom

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func (room *Room) deliverySummary(ctx context.Context, delivered, instructions int64) (connectorchat.LandingSummary, uint64, error) {
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	var received struct {
		connectorchat.LandingSummary
		Usage *[]connectorchat.UsageEntry `json:"usage"`
	}
	query := url.Values{"after_sequence": {strconv.FormatInt(delivered, 10)}, "instructions_after": {strconv.FormatInt(instructions, 10)}}
	path := "/v1/members/" + url.PathEscape(room.Attachment().MemberID) + "/messages:summary?" + query.Encode()
	generation, err := room.doOnSession(ctx, http.MethodGet, path, nil, nil, &received)
	if err != nil {
		return connectorchat.LandingSummary{}, generation, err
	}
	// UL-8: a summary without its usage list is malformed, like any other.
	if received.Usage == nil {
		return connectorchat.LandingSummary{}, generation, errors.New("the room's member summary has no usage list")
	}
	summary := received.LandingSummary
	summary.Usage = *received.Usage
	return summary, generation, nil
}
func (room *Room) newestDeliveryMessages(ctx context.Context, after, through int64, limit int) ([]connectorchat.Message, uint64, error) {
	ctx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	var page struct {
		Messages []connectorchat.Message `json:"messages"`
		HasMore  bool                    `json:"has_more"`
	}
	query := url.Values{"after_sequence": {strconv.FormatInt(after, 10)}, "before_sequence": {strconv.FormatInt(through+1, 10)}, "order": {"newest"}, "limit": {strconv.Itoa(limit)}}
	path := "/v1/members/" + url.PathEscape(room.Attachment().MemberID) + "/messages?" + query.Encode()
	generation, err := room.doOnSession(ctx, http.MethodGet, path, nil, nil, &page)
	return page.Messages, generation, err
}
