// Package teamup implements the passive, bootstrap-bound host HTTP client.
package teamup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/localapi"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	maximumResponseBytes = 1 << 20
	requestTimeout       = 15 * time.Second
	intentHeader         = "Teamup-Intent"
	intentPassive        = "passive"
	serviceContextPath   = "/v1/session/service-context"
)

type ResponseError struct {
	Status        int
	Code, Message string
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("Teamup API returned HTTP %d: %s: %s", e.Status, e.Code, e.Message)
}

type Client struct {
	document Bootstrap
	http     *http.Client
}
type ServiceContext struct {
	ServiceID     string `json:"service_id"`
	LaunchPurpose string `json:"launch_purpose"`
	// ServerStartedAtUS is when the room process started, on the clock of
	// every created_at it writes (microseconds).
	ServerStartedAtUS int64         `json:"server_started_at_us"`
	Config            *PluginConfig `json:"config,omitempty"`
}

func (c *Client) ServiceContext(ctx context.Context) (ServiceContext, error) {
	var r ServiceContext
	err := c.request(ctx, http.MethodGet, serviceContextPath, nil, http.StatusOK, &r)
	if err != nil {
		return r, err
	}
	if r.ServiceID != c.document.ServiceID {
		return r, errors.New("Teamup returned an invalid service context")
	}
	switch r.LaunchPurpose {
	case "server_start", "requested", "recovery":
	default:
		return r, errors.New("Teamup returned an invalid launch purpose")
	}
	if r.ServerStartedAtUS < 1 {
		return r, errors.New("Teamup returned an invalid server start time")
	}
	return r, nil
}

type PublishedOperation struct {
	ID             string   `json:"id"`
	Version        int      `json:"version"`
	AllowedCallers []string `json:"allowed_callers"`
}

func NewClient(b Bootstrap) (*Client, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	return &Client{document: b, http: localapi.NewHTTPClient(b.SocketPath)}, nil
}

// NewClientWithHTTP is NewClient over the given HTTP client, for tests that
// serve the room's routes themselves. It does not validate the bootstrap.
func NewClientWithHTTP(b Bootstrap, h *http.Client) *Client { return &Client{document: b, http: h} }
func (c *Client) Close() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}
func (c *Client) Publish(ctx context.Context, ready bool, operations []PublishedOperation) error {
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
	return c.request(ctx, http.MethodPost, "/v1/services/"+url.PathEscape(c.document.ServiceID)+":health-and-operations", body, http.StatusOK, nil)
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
	timeout := requestTimeout
	if path == "/v1/hosts/self/conversation-reads" {
		timeout = conversationPollTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Host requests are passive: they never start or keep up the server.
	request, err := localapi.NewRequest(requestCtx, client.document.SessionHandle, method, path, body,
		map[string]string{intentHeader: intentPassive})
	if err != nil {
		return 0, err
	}
	response, err := client.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	limit := int64(maximumResponseBytes)
	if path == serviceContextPath && response.StatusCode == http.StatusOK {
		// This response can carry the same applied sections as the bootstrap.
		limit = MaximumBootstrapSize
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return 0, err
	}
	if int64(len(data)) > limit {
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
