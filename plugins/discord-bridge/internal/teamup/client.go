package teamup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/localapi"
)

const (
	maximumResponseBytes = 24 << 20
	maximumEventBytes    = 64 << 10
	requestTimeout       = 15 * time.Second
)

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

type ResponseError struct {
	Status  int
	Code    string
	Message string
}

func (failure *ResponseError) Error() string {
	if failure.Code == "" {
		return fmt.Sprintf("Teamup API returned HTTP %d", failure.Status)
	}
	return fmt.Sprintf("Teamup API returned HTTP %d: %s: %s", failure.Status, failure.Code, failure.Message)
}

type Snapshot struct {
	Project struct {
		ProjectID string `json:"project_id"`
	} `json:"project"`
	ThroughSequence int64             `json:"through_sequence"`
	Members         []json.RawMessage `json:"members"`
	Channels        []json.RawMessage `json:"channels"`
	Cohorts         []json.RawMessage `json:"cohorts"`
	Instructions    []json.RawMessage `json:"instructions"`
	Caller          struct {
		Role      string `json:"role"`
		ServiceID string `json:"service_id,omitempty"`
	} `json:"caller"`
	Live json.RawMessage `json:"live"`
}

type BridgeMessageRequest struct {
	ChannelID            string          `json:"channel_id"`
	RecipientMemberIDs   []string        `json:"recipient_member_ids"`
	Importance           string          `json:"importance"`
	Content              Content         `json:"content"`
	ReplyToMessageID     string          `json:"reply_to_message_id,omitempty"`
	SelectorProvenance   json.RawMessage `json:"selector_provenance,omitempty"`
	CorrelationID        string          `json:"correlation_id,omitempty"`
	AgentDelivery        *AgentDelivery  `json:"agent_delivery,omitempty"`
	OfflineAgentBehavior string          `json:"offline_agent_behavior,omitempty"`
	ExternalActor        ExternalActor   `json:"external_actor"`
}

type Content struct {
	Format string `json:"format"`
	Text   string `json:"text"`
}

type AgentDelivery struct {
	MethodID        string          `json:"method_id"`
	ContractVersion int64           `json:"contract_version"`
	Arguments       json.RawMessage `json:"arguments"`
}

type ExternalActor struct {
	ExternalSystem   string `json:"external_system"`
	ExternalActorRef string `json:"external_actor_ref"`
}

type Message struct {
	ID                 string          `json:"id"`
	AcceptedSequence   int64           `json:"accepted_sequence"`
	SenderMemberID     string          `json:"sender_member_id"`
	ChannelID          string          `json:"channel_id"`
	RecipientMemberIDs []string        `json:"recipient_member_ids"`
	Content            Content         `json:"content"`
	Importance         string          `json:"importance"`
	ReplyToMessageID   string          `json:"reply_to_message_id,omitempty"`
	CorrelationID      string          `json:"correlation_id,omitempty"`
	CreatedAt          string          `json:"created_at"`
	Source             json.RawMessage `json:"source"`
}

type InitialDelivery struct {
	ID                string          `json:"id"`
	CreationSequence  int64           `json:"creation_sequence"`
	RecipientMemberID string          `json:"recipient_member_id"`
	MethodID          string          `json:"method_id"`
	ContractVersion   int64           `json:"contract_version"`
	Arguments         json.RawMessage `json:"arguments"`
	InitialState      string          `json:"initial_state"`
}

type Delivery struct {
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
	TerminalCode          string          `json:"terminal_code,omitempty"`
	TerminalSummary       string          `json:"terminal_summary,omitempty"`
}

type DeliveryPage struct {
	Deliveries                []Delivery `json:"deliveries"`
	ThroughCreationSequence   int64      `json:"through_creation_sequence"`
	NextAfterCreationSequence *int64     `json:"next_after_creation_sequence"`
}

type MessageAdmission struct {
	Message             Message           `json:"message"`
	InitialDeliveries   []InitialDelivery `json:"initial_deliveries"`
	IdempotencyReplayed bool              `json:"idempotency_replayed"`
}

type MessagePage struct {
	Messages               []Message `json:"messages"`
	HasMore                bool      `json:"has_more"`
	NextAfterSequence      *int64    `json:"next_after_sequence"`
	NextAtOrBeforeSequence *int64    `json:"next_at_or_before_sequence"`
}

type Event struct {
	ID   string
	Type string
	Data json.RawMessage
}

type Client struct {
	document Bootstrap
	http     *http.Client
}

func NewClient(document Bootstrap) (*Client, error) {
	if err := document.Validate(); err != nil {
		return nil, err
	}
	return &Client{document: document, http: localapi.NewHTTPClient(document.SocketPath)}, nil
}

func (client *Client) Close() {
	if client != nil && client.http != nil {
		client.http.CloseIdleConnections()
	}
}

func (client *Client) PublishHealth(ctx context.Context, ready bool) error {
	body, _ := json.Marshal(struct {
		Ready      bool  `json:"ready"`
		Operations []any `json:"operations"`
	}{Ready: ready, Operations: []any{}})
	return client.request(ctx, http.MethodPost,
		"/v1/services/"+url.PathEscape(client.document.ServiceID)+":health-and-operations", body, nil, http.StatusOK, nil)
}

func (client *Client) GetSnapshot(ctx context.Context) (Snapshot, error) {
	var snapshot Snapshot
	if err := client.request(ctx, http.MethodGet, "/v1/snapshot", nil, nil, http.StatusOK, &snapshot); err != nil {
		return Snapshot{}, err
	}
	if snapshot.Project.ProjectID != client.document.ProjectID || snapshot.Caller.Role != "service" ||
		snapshot.Caller.ServiceID != client.document.ServiceID || snapshot.ThroughSequence < 0 {
		return Snapshot{}, errors.New("Teamup snapshot does not match the bridge service")
	}
	return snapshot, nil
}

func (client *Client) GetMessage(ctx context.Context, messageID string) (Message, error) {
	if messageID == "" || strings.Contains(messageID, "/") {
		return Message{}, errors.New("invalid message ID")
	}
	var message Message
	if err := client.request(ctx, http.MethodGet, "/v1/messages/"+url.PathEscape(messageID), nil, nil, http.StatusOK, &message); err != nil {
		return Message{}, err
	}
	return message, nil
}

func (client *Client) ListMessages(ctx context.Context, query url.Values) (MessagePage, error) {
	path := "/v1/messages"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var page MessagePage
	if err := client.request(ctx, http.MethodGet, path, nil, nil, http.StatusOK, &page); err != nil {
		return MessagePage{}, err
	}
	return page, nil
}

func (client *Client) ListDeliveries(ctx context.Context, query url.Values) (DeliveryPage, error) {
	path := "/v1/deliveries"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var page DeliveryPage
	if err := client.request(ctx, http.MethodGet, path, nil, nil, http.StatusOK, &page); err != nil {
		return DeliveryPage{}, err
	}
	return page, nil
}

func (client *Client) SendBridgeMessage(ctx context.Context, key string, input BridgeMessageRequest) (MessageAdmission, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return MessageAdmission{}, err
	}
	return client.SendBridgeMessageJSON(ctx, key, body)
}

// SendBridgeMessageJSON sends the exact request bytes recorded by a bridge
// journal. Replays therefore cannot drift through a second serialization step.
func (client *Client) SendBridgeMessageJSON(ctx context.Context, key string, body []byte) (MessageAdmission, error) {
	if !idempotencyKeyPattern.MatchString(key) {
		return MessageAdmission{}, errors.New("invalid idempotency key")
	}
	if len(body) < 2 || len(body) > 64<<10 || !json.Valid(body) {
		return MessageAdmission{}, errors.New("invalid bounded bridge message request")
	}
	var result MessageAdmission
	status, err := client.do(ctx, http.MethodPost, "/v1/bridge/messages", body,
		// Ingress on behalf of an external human is a use of the room.
		map[string]string{"Idempotency-Key": key, intentHeader: intentUse}, &result, true)
	if err != nil {
		return MessageAdmission{}, err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return MessageAdmission{}, fmt.Errorf("Teamup API returned HTTP %d", status)
	}
	return result, nil
}

// StreamEvents consumes one service-authenticated event stream. It enforces
// that each stream begins with a live snapshot and leaves cursor persistence to
// the caller, which must commit effects before advancing durable state.
func (client *Client) StreamEvents(ctx context.Context, afterSequence int64, consume func(context.Context, Event) error) error {
	if client == nil || client.http == nil || consume == nil || afterSequence < 0 {
		return errors.New("initialized client, non-negative cursor, and event consumer are required")
	}
	path := "/v1/events?after_sequence=" + strconv.FormatInt(afterSequence, 10)
	request, err := localapi.NewRequest(ctx, client.document.SessionHandle, http.MethodGet, path, nil, map[string]string{"Accept": "text/event-stream", intentHeader: intentPassive})
	if err != nil {
		return err
	}
	response, err := client.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return client.responseFailure(response)
	}
	reader := bufio.NewReaderSize(response.Body, maximumEventBytes)
	first := true
	for {
		event, err := readEvent(reader)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if event.Type == "" {
			continue
		}
		if first && (event.Type != "live.snapshot" || event.ID != "") {
			return errors.New("Teamup event stream did not begin with live.snapshot")
		}
		first = false
		if err := consume(ctx, event); err != nil {
			return err
		}
	}
}

func readEvent(reader *bufio.Reader) (Event, error) {
	var event Event
	var data []byte
	total := 0
	for {
		line, err := reader.ReadString('\n')
		total += len(line)
		if total > maximumEventBytes {
			return Event{}, errors.New("Teamup SSE event exceeds size limit")
		}
		if err != nil {
			return Event{}, err
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if len(data) != 0 {
				data = data[:len(data)-1]
				event.Data = append(json.RawMessage(nil), data...)
				if !json.Valid(event.Data) {
					return Event{}, errors.New("Teamup SSE event data is not JSON")
				}
			}
			if event.Type != "" && len(event.Data) == 0 {
				return Event{}, errors.New("Teamup SSE event has no data")
			}
			return event, nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if found && strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch name {
		case "id":
			event.ID = value
		case "event":
			event.Type = value
		case "data":
			data = append(data, value...)
			data = append(data, '\n')
		}
	}
}

func (client *Client) request(ctx context.Context, method, path string, body []byte, headers map[string]string, wanted int, target any) error {
	status, err := client.do(ctx, method, path, body, headers, target, true)
	if err != nil {
		return err
	}
	if status != wanted {
		return fmt.Errorf("Teamup API returned HTTP %d", status)
	}
	return nil
}

func (client *Client) do(ctx context.Context, method, path string, body []byte, headers map[string]string, target any, bounded bool) (int, error) {
	if client == nil || client.http == nil {
		return 0, errors.New("Teamup client is not initialized")
	}
	requestCtx := ctx
	var cancel context.CancelFunc
	if bounded {
		requestCtx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}
	request, err := localapi.NewRequest(requestCtx, client.document.SessionHandle, method, path, body, withIntent(headers, intentPassive))
	if err != nil {
		return 0, err
	}
	response, err := client.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return 0, client.responseFailure(response)
	}
	data, err := readBounded(response.Body, maximumResponseBytes)
	if err != nil {
		return 0, err
	}
	if target != nil {
		if len(bytes.TrimSpace(data)) == 0 {
			return 0, errors.New("Teamup API returned an empty response")
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(target); err != nil {
			return 0, fmt.Errorf("decode Teamup API response: %w", err)
		}
		var trailing json.RawMessage
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return 0, errors.New("decode Teamup API response: trailing JSON data")
		}
	}
	return response.StatusCode, nil
}

func (client *Client) responseFailure(response *http.Response) error {
	data, _ := readBounded(response.Body, 64<<10)
	failure := &ResponseError{Status: response.StatusCode}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		failure.Code = envelope.Error.Code
		failure.Message = envelope.Error.Message
	}
	return failure
}

func readBounded(reader io.Reader, maximum int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("Teamup API response exceeds size limit")
	}
	return data, nil
}

// The intent header; these literals mirror internal/activity in the core.
// Only bridge ingress is a use; publish, catch-up, reads, reports and the
// event stream are passive.
const (
	intentHeader  = "Teamup-Intent"
	intentUse     = "use"
	intentPassive = "passive"
)

// withIntent returns headers with the given intent unless one is set.
func withIntent(headers map[string]string, intent string) map[string]string {
	result := map[string]string{intentHeader: intent}
	for name, value := range headers {
		result[name] = value
	}
	return result
}
