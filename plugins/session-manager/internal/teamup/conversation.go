package teamup

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"net/http"
	"net/url"
	"time"
)

type ConversationRead struct {
	ReadID   string `json:"read_id"`
	MemberID string `json:"member_id"`
	Op       string `json:"op"`
	Text     string `json:"text,omitempty"`
	SendKey  string `json:"send_key,omitempty"`
	Before   string `json:"before,omitempty"`
	After    string `json:"after,omitempty"`
}
type ConversationError struct {
	Code string `json:"code"`
	Text string `json:"text"`
}
type ConversationAnswer struct {
	Page     *adapter.HistoryPage  `json:"page,omitempty"`
	Commands *[]adapter.AppCommand `json:"commands,omitempty"`
	Sent     *adapter.SendResult   `json:"sent,omitempty"`
	Error    *ConversationError    `json:"error,omitempty"`
}

func (c *Client) PutWorkerActivity(ctx context.Context, member string, text *string) error {
	raw, err := json.Marshal(struct {
		Text *string `json:"text"`
	}{text})
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPut, "/v1/hosts/self/workers/"+url.PathEscape(member)+"/activity", raw, http.StatusNoContent, nil)
}
func (c *Client) ConversationReads(ctx context.Context) ([]ConversationRead, error) {
	var body struct {
		Reads []ConversationRead `json:"reads"`
	}
	err := c.request(ctx, http.MethodGet, "/v1/hosts/self/conversation-reads", nil, http.StatusOK, &body)
	return body.Reads, err
}
func (c *Client) AnswerConversation(ctx context.Context, id string, answer ConversationAnswer) error {
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPost, "/v1/hosts/self/conversation-reads/"+url.PathEscape(id), raw, http.StatusNoContent, nil)
}

const conversationPollTimeout = 30 * time.Second
