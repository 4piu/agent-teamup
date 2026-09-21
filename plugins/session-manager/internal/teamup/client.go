package teamup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	maximumResponseBytes = 1 << 20
	requestTimeout       = 15 * time.Second
)

var ErrCommandAlreadyTerminal = errors.New("service command is already terminal")

// ResponseError preserves the bounded public error identity needed for safe
// command-result recovery while keeping all other API failures visible.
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

// PublishedOperation is the runtime-selected subset of the manifest catalog.
type PublishedOperation struct {
	ID             string   `json:"id"`
	Version        int      `json:"version"`
	AllowedCallers []string `json:"allowed_callers"`
}

// Command is the service-facing immutable dispatch document. Caller
// idempotency keys are intentionally enforced and retained only by the core.
type Command struct {
	CreationSequence int64           `json:"creation_sequence"`
	ID               string          `json:"command_id"`
	ServiceID        string          `json:"service_id"`
	OperationID      string          `json:"operation_id"`
	OperationVersion int             `json:"operation_version"`
	Destructive      bool            `json:"destructive"`
	Arguments        json.RawMessage `json:"arguments"`
	RequesterRole    string          `json:"requester_role"`
	RequesterMember  string          `json:"requester_member_id,omitempty"`
	CorrelationID    string          `json:"correlation_id,omitempty"`
	State            string          `json:"state"`
	Revision         int64           `json:"revision"`
	CreatedAt        string          `json:"created_at"`
	UpdatedAt        string          `json:"updated_at"`
	DispatchedAt     string          `json:"dispatched_at,omitempty"`
	TerminalAt       string          `json:"terminal_at,omitempty"`
	TerminalCode     string          `json:"terminal_code,omitempty"`
	TerminalSummary  string          `json:"terminal_summary,omitempty"`
	Result           json.RawMessage `json:"result,omitempty"`
}

// Client is one bootstrap-bound public service client.
type Client struct {
	document Bootstrap
	http     *http.Client
}

// NewClient connects only to the project-local Unix socket from bootstrap.
func NewClient(document Bootstrap) (*Client, error) {
	if err := document.Validate(); err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", document.SocketPath)
		},
	}
	return &Client{document: document, http: &http.Client{Transport: transport}}, nil
}

func (client *Client) Close() {
	if client != nil && client.http != nil {
		client.http.CloseIdleConnections()
	}
}

// Publish refreshes service health and advertises only implemented operations.
func (client *Client) Publish(ctx context.Context, ready bool, operations []PublishedOperation) error {
	if operations == nil {
		operations = []PublishedOperation{}
	}
	body, err := json.Marshal(struct {
		Ready      bool                 `json:"ready"`
		Operations []PublishedOperation `json:"operations"`
	}{ready, operations})
	if err != nil {
		return err
	}
	return client.request(ctx, http.MethodPost,
		"/v1/services/"+url.PathEscape(client.document.ServiceID)+":health-and-operations", body, http.StatusOK, nil)
}

// Claim atomically receives at most one previously undispatched command.
func (client *Client) Claim(ctx context.Context) (*Command, error) {
	var envelope struct {
		Command Command `json:"command"`
	}
	status, err := client.do(ctx, http.MethodPost, "/v1/service-commands:claim", nil, &envelope)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK || envelope.Command.ID == "" || envelope.Command.ServiceID != client.document.ServiceID ||
		envelope.Command.RequesterRole != "operator" || envelope.Command.State != "dispatched" {
		return nil, fmt.Errorf("claim command returned invalid status or document")
	}
	return &envelope.Command, nil
}

func (client *Client) ReportSuccess(ctx context.Context, commandID string, result any) error {
	body, err := json.Marshal(map[string]any{"outcome": "succeeded", "result": result})
	if err != nil {
		return err
	}
	return client.report(ctx, commandID, body)
}

func (client *Client) ReportFailure(ctx context.Context, commandID, code, summary string) error {
	return client.reportNonSuccess(ctx, commandID, "failed", code, summary)
}

// ReportUnknown explicitly records a started native effect whose outcome the
// manager cannot prove. It does not disconnect the otherwise healthy service.
func (client *Client) ReportUnknown(ctx context.Context, commandID, code, summary string) error {
	return client.reportNonSuccess(ctx, commandID, "outcome_unknown", code, summary)
}

func (client *Client) reportNonSuccess(ctx context.Context, commandID, outcome, code, summary string) error {
	body, err := json.Marshal(map[string]string{
		"outcome": outcome, "failure_code": code, "failure_summary": summary,
	})
	if err != nil {
		return err
	}
	return client.report(ctx, commandID, body)
}

func (client *Client) report(ctx context.Context, commandID string, body []byte) error {
	if commandID == "" || strings.Contains(commandID, "/") {
		return errors.New("invalid command ID")
	}
	err := client.request(ctx, http.MethodPost,
		"/v1/service-commands/"+url.PathEscape(commandID)+":report-result", body, http.StatusOK, nil)
	var responseError *ResponseError
	if errors.As(err, &responseError) && responseError.Status == http.StatusConflict && responseError.Code == "resource_conflict" {
		return ErrCommandAlreadyTerminal
	}
	return err
}

func (client *Client) request(ctx context.Context, method, path string, body []byte, wanted int, target any) error {
	status, err := client.do(ctx, method, path, body, target)
	if err != nil {
		return err
	}
	if status != wanted {
		return fmt.Errorf("Teamup API returned HTTP %d", status)
	}
	return nil
}

func (client *Client) do(ctx context.Context, method, path string, body []byte, target any) (int, error) {
	if client == nil || client.http == nil {
		return 0, errors.New("Teamup client is not initialized")
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(requestCtx, method, "http://teamup.local"+path, reader)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "TeamupSession "+client.document.SessionHandle)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumResponseBytes+1))
	if err != nil {
		return 0, err
	}
	if len(data) > maximumResponseBytes {
		return 0, errors.New("Teamup API response exceeds size limit")
	}
	if response.StatusCode == http.StatusNoContent {
		if len(data) != 0 {
			return 0, errors.New("Teamup API returned a body with 204")
		}
		return response.StatusCode, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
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
		return 0, failure
	}
	if target != nil {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(target); err != nil {
			return 0, fmt.Errorf("decode Teamup API response: %w", err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return 0, errors.New("decode Teamup API response: trailing JSON data")
		}
	}
	return response.StatusCode, nil
}
