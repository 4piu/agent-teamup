package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// ensureChatClient may start the server: a human's command is a use.
func ensureChatClient(ctx context.Context) (*chatAPIClient, error) {
	status, err := runtimecore.Ensure(ctx, "")
	if err != nil {
		if localruntime.IsRootRefusal(err) {
			return nil, err
		}
		return nil, errors.New("could not activate the project server")
	}
	if err := applyLauncherTurnOns(ctx, status.SocketPath); err != nil {
		return nil, err
	}
	return newChatAPIClient(status.SocketPath, chatIntentUse), nil
}

// probeChatClient finds a running server without starting it, for a watch's
// automatic reconnect, which is passive.
func probeChatClient(ctx context.Context) (*chatAPIClient, error) {
	status, err := runtimecore.Probe(ctx, "")
	if errors.Is(err, runtimecore.ErrNotRunning) {
		return nil, serverNotRunningError{}
	}
	if err != nil {
		if localruntime.IsRootRefusal(err) {
			return nil, err
		}
		return nil, fmt.Errorf("could not reach the project server: %w", err)
	}
	if err := applyLauncherTurnOns(ctx, status.SocketPath); err != nil {
		return nil, err
	}
	return newChatAPIClient(status.SocketPath, chatIntentPassive), nil
}

// serverNotRunningError is what a read reports on a stopped server. It keeps
// ErrNotRunning visible to errors.Is: the watch waits on it.
type serverNotRunningError struct{}

func (serverNotRunningError) Error() string {
	return "the project server is not running; reading never starts it (run teamup server ensure)"
}

func (serverNotRunningError) Unwrap() error { return runtimecore.ErrNotRunning }

func newChatAPIClient(socketPath, intent string) *chatAPIClient {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localruntime.DialVerified(ctx, socketPath)
		},
	}
	return &chatAPIClient{http: &http.Client{Transport: transport}, intent: intent}
}

func (client *chatAPIClient) close() { client.http.CloseIdleConnections() }

func (client *chatAPIClient) request(ctx context.Context, method, path string, body []byte, handle string, headers map[string]string) ([]byte, http.Header, error) {
	requestCtx := ctx
	var cancel context.CancelFunc
	if method != http.MethodGet || path != "/v1/events" && !strings.HasPrefix(path, "/v1/events?") {
		// Send returns at admission, so it shares the ordinary
		// request bound.
		requestCtx, cancel = context.WithTimeout(ctx, chatRequestTimeout)
		defer cancel()
	}
	response, err := client.openRequest(requestCtx, method, path, body, handle, headers)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			err = errLocalAPITransport
		}
		return nil, nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 25<<20))
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errLocalAPITransport
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, response.Header, decodeCLIAPIError(response.StatusCode, data)
	}
	return data, response.Header, nil
}

func (client *chatAPIClient) openRequest(ctx context.Context, method, path string, body []byte, handle string, headers map[string]string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("could not create local API request")
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", chatAuthorizationScheme+" "+handle)
	}
	intent := client.intent
	if intent == "" {
		intent = chatIntentUse
	}
	request.Header.Set(chatIntentHeader, intent)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errLocalAPITransport
	}
	return response, nil
}

func decodeCLIAPIError(status int, data []byte) error {
	value := struct {
		Problems []string `json:"problems"`
		Error    struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{}
	if json.Unmarshal(data, &value) == nil && value.Error.Code != "" {
		return &cliAPIError{Status: status, Code: value.Error.Code, Message: value.Error.Message, Problems: value.Problems}
	}
	return &cliAPIError{Status: status, Code: "api_error", Message: fmt.Sprintf("local API returned HTTP %d", status)}
}

func (client *chatAPIClient) bootstrap(ctx context.Context, attached bool) (chatSession, error) {
	body := []byte(fmt.Sprintf(`{"attach_human":%t,"connector_protocol":%d}`, attached, connectorprotocol.Current()))
	data, _, err := client.request(ctx, http.MethodPost, "/v1/sessions/operator", body, "", nil)
	if err != nil {
		return chatSession{}, err
	}
	value := struct {
		SessionHandle     string `json:"session_handle"`
		ConnectorProtocol *int   `json:"connector_protocol"`
		Session           struct {
			ExpiresAt string `json:"expires_at"`
		} `json:"session"`
		Member *struct {
			ID string `json:"id"`
		} `json:"member"`
	}{}
	if err := json.Unmarshal(data, &value); err != nil || value.SessionHandle == "" {
		return chatSession{}, errors.New("local API returned an invalid session response")
	}
	if err := connectorprotocol.CheckRoom(connectorprotocol.RoomProtocol(value.ConnectorProtocol)); err != nil {
		// The room issued a session before this client could judge it. Close
		// that session; the refusal is local and is never retried.
		_ = client.closeSession(ctx, chatSession{Handle: value.SessionHandle})
		return chatSession{}, err
	}
	expires, err := time.Parse(time.RFC3339Nano, value.Session.ExpiresAt)
	if err != nil {
		return chatSession{}, errors.New("local API returned an invalid session deadline")
	}
	session := chatSession{Handle: value.SessionHandle, ExpiresAt: expires}
	if value.Member != nil {
		session.MemberID = value.Member.ID
	}
	return session, nil
}

// bootstrapChatClient only retries a bootstrap explicitly refused before
// issuing a session. A transport failure may have happened after issuance and
// cannot safely be replayed.
func bootstrapChatClient(ctx context.Context, attached bool, acquire func(context.Context) (*chatAPIClient, error)) (*chatAPIClient, chatSession, error) {
	bootstrapCtx, cancel := context.WithTimeout(ctx, chatBootstrapTimeout)
	defer cancel()
	for {
		client, err := acquire(bootstrapCtx)
		if err != nil {
			return nil, chatSession{}, err
		}
		session, err := client.bootstrap(bootstrapCtx, attached)
		if err == nil {
			return client, session, nil
		}
		client.close()
		// Both refusals prove no session was issued: server_stopping from the
		// repository fence, and not_admitted_draining from the activity gate.
		var apiErr *cliAPIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable ||
			apiErr.Code != "server_stopping" && apiErr.Code != "not_admitted_draining" {
			return nil, chatSession{}, err
		}
		select {
		case <-bootstrapCtx.Done():
			return nil, chatSession{}, bootstrapCtx.Err()
		case <-time.After(chatBootstrapRetryDelay):
		}
	}
}

func (client *chatAPIClient) closeSession(ctx context.Context, session chatSession) error {
	_, _, err := client.request(ctx, http.MethodDelete, "/v1/session", nil, session.Handle, nil)
	return err
}

func (client *chatAPIClient) keepSessionAlive(ctx context.Context, session chatSession) func() {
	heartbeatCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(heartbeatDelay(session.ExpiresAt))
		defer timer.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-timer.C:
				expires, err := client.heartbeat(heartbeatCtx, session.Handle)
				if err != nil {
					return
				}
				timer.Reset(heartbeatDelay(expires))
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (client *chatAPIClient) getObject(ctx context.Context, path, handle string) (map[string]any, error) {
	data, _, err := client.request(ctx, http.MethodGet, path, nil, handle, nil)
	if err != nil {
		return nil, err
	}
	value := make(map[string]any)
	if err := decodeJSONObject(data, &value); err != nil {
		return nil, errors.New("local API returned invalid JSON")
	}
	return value, nil
}

func heartbeatDelay(expires time.Time) time.Duration {
	remaining := time.Until(expires)
	if remaining <= 0 {
		return minimumHeartbeatDelay
	}
	delay := remaining / 2
	if delay < minimumHeartbeatDelay && remaining > minimumHeartbeatDelay {
		return minimumHeartbeatDelay
	}
	if delay <= 0 {
		return time.Nanosecond
	}
	return delay
}

func (client *chatAPIClient) heartbeat(ctx context.Context, handle string) (time.Time, error) {
	data, _, err := client.request(ctx, http.MethodPost, "/v1/session:heartbeat", nil, handle,
		map[string]string{chatIntentHeader: chatIntentPassive})
	if err != nil {
		return time.Time{}, err
	}
	value := struct {
		Session struct {
			ExpiresAt string `json:"expires_at"`
		} `json:"session"`
	}{}
	if err := json.Unmarshal(data, &value); err != nil {
		return time.Time{}, errors.New("local API returned invalid heartbeat JSON")
	}
	expires, err := time.Parse(time.RFC3339Nano, value.Session.ExpiresAt)
	if err != nil {
		return time.Time{}, errors.New("local API returned an invalid heartbeat deadline")
	}
	return expires, nil
}
