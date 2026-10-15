package localroom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

// SubmitQuestionBatch submits the attached member's complete answers. The
// request carries an Idempotency-Key, so a reissue after reattachment returns
// the recorded result instead of answering twice.
func (room *Room) SubmitQuestionBatch(ctx context.Context, messageID string, answers []connectorchat.QuestionAnswerInput, key string) (map[string]any, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return nil, err
	}
	if answers == nil {
		answers = []connectorchat.QuestionAnswerInput{}
	}
	body, err := json.Marshal(map[string]any{"answers": answers})
	if err != nil {
		return nil, err
	}
	return room.questionBatchAction(ctx, messageID, "submit", body, key)
}

// WithdrawQuestionBatch withdraws the attached member's open batch.
func (room *Room) WithdrawQuestionBatch(ctx context.Context, messageID, key string) (map[string]any, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return nil, err
	}
	return room.questionBatchAction(ctx, messageID, "withdraw", []byte("{}"), key)
}

func (room *Room) questionBatchAction(ctx context.Context, messageID, action string, body []byte, key string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	var result map[string]any
	err := room.do(ctx, http.MethodPost, "/v1/messages/"+url.PathEscape(messageID)+"/question-batch:"+action, body,
		map[string]string{"Idempotency-Key": key}, &result)
	return result, err
}

// QuestionBatches reads one page of the attached member's answerer queue. It
// uses readPage, as inbox and history do, so a page too large for the
// transport guard is reread with fewer items at the same cursor.
func (room *Room) QuestionBatches(ctx context.Context, request connectorchat.QuestionBatchesRequest) (map[string]any, error) {
	values := url.Values{}
	if request.State != "" {
		values.Set("state", request.State)
	}
	if request.AfterSequence > 0 {
		values.Set("after_sequence", strconv.FormatInt(request.AfterSequence, 10))
	}
	if request.Limit > 0 {
		values.Set("limit", strconv.Itoa(request.Limit))
	}
	var page map[string]any
	if err := room.readPage(ctx, room.mailboxPath()+"/question-batches", values, &page); err != nil {
		return nil, err
	}
	return page, nil
}
