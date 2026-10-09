package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"
)

// The intent header; these literals mirror internal/activity in the core. A
// human action (opening the Web UI, a browser write) is a use. Viewing,
// polling, the event stream and the heartbeat are passive, so an open but
// unused tab never keeps the room up.
const (
	intentHeader  = "Teamup-Intent"
	intentUse     = "use"
	intentPassive = "passive"
)

const (
	teamupAuthorizationScheme = "TeamupSession"
	maximumCoreResponseBytes  = 8 << 20
	sendTransportMargin       = 5 * time.Second
)

type coreClient struct {
	httpClient *http.Client

	mu       sync.Mutex
	handle   string
	closed   bool
	sendWait time.Duration
}

// A failed operator bootstrap cannot have sent the requested API mutation.
// Once Do starts, a network error cannot prove that the core did not commit it.
type coreRequestError struct {
	cause              error
	mayHaveReachedCore bool
}

func (err *coreRequestError) Error() string { return err.cause.Error() }
func (err *coreRequestError) Unwrap() error { return err.cause }

func newCoreClient(socketPath string) *coreClient {
	transport := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialVerifiedCore(ctx, socketPath)
		},
	}
	return &coreClient{httpClient: &http.Client{Transport: transport}, sendWait: 20 * time.Second}
}

func (client *coreClient) sendRequestBudget() time.Duration {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.sendWait + sendTransportMargin
}

func (client *coreClient) observeSnapshot(data []byte) {
	var snapshot struct {
		SendWaitMilliseconds int64 `json:"send_wait_timeout_ms"`
	}
	if json.Unmarshal(data, &snapshot) != nil || snapshot.SendWaitMilliseconds <= 0 ||
		snapshot.SendWaitMilliseconds > int64((time.Duration(1<<63-1)-sendTransportMargin)/time.Millisecond) {
		return
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.sendWait = time.Duration(snapshot.SendWaitMilliseconds) * time.Millisecond
}

// bootstrapOperator opens the session when a human launches the Web UI, which
// is a use.
func (client *coreClient) bootstrapOperator(ctx context.Context) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.bootstrapOperatorLocked(ctx, intentUse)
}

// bootstrapOperatorLocked inherits the intent of the request that needs the
// session, so a passive read never bootstraps as a use.
func (client *coreClient) bootstrapOperatorLocked(ctx context.Context, intent string) error {
	if client.closed {
		return errors.New("Teamup operator client is closed")
	}
	if client.handle != "" {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamup/v1/sessions/operator", bytes.NewBufferString(`{"attach_human":true}`))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(intentHeader, intent)
	response, err := client.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("open Teamup operator session: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maximumCoreResponseBytes))
		return fmt.Errorf("open Teamup operator session: core returned %s", response.Status)
	}
	var document struct {
		SessionHandle string `json:"session_handle"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes+1))
	if err := decoder.Decode(&document); err != nil || document.SessionHandle == "" {
		return errors.New("open Teamup operator session: invalid core response")
	}
	client.handle = document.SessionHandle
	return nil
}

func (client *coreClient) heartbeat(ctx context.Context) error {
	response, err := client.authorizedRequest(ctx, http.MethodPost, "/v1/session:heartbeat", nil, nil, intentPassive)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maximumCoreResponseBytes))
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Teamup heartbeat returned %s", response.Status)
	}
	return nil
}

func (client *coreClient) close(ctx context.Context) error {
	client.mu.Lock()
	handle := client.handle
	client.handle = ""
	client.closed = true
	client.mu.Unlock()
	if handle == "" {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://teamup/v1/session", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", teamupAuthorizationScheme+" "+handle)
	request.Header.Set(intentHeader, intentPassive)
	response, err := client.httpClient.Do(request)
	if err != nil {
		// No listener at the core's endpoint: the room is unavailable there
		// (it idles out while the tab is unused), and the session cannot be
		// closed through it. That is a clean exit, not a failure.
		if coreGone(err) {
			return nil
		}
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maximumCoreResponseBytes))
	if response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("close Teamup session returned %s", response.Status)
	}
	return nil
}

func (client *coreClient) authorizedRequest(ctx context.Context, method, path string, body io.Reader, headers http.Header, intent string) (*http.Response, error) {
	handle, err := client.operatorHandle(ctx, intent)
	if err != nil {
		return nil, &coreRequestError{cause: err}
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup"+path, body)
	if err != nil {
		return nil, &coreRequestError{cause: err}
	}
	request.Header.Set("Authorization", teamupAuthorizationScheme+" "+handle)
	request.Header.Set(intentHeader, intent)
	for key, values := range headers {
		for _, value := range values {
			request.Header.Add(key, value)
		}
	}
	response, err := client.httpClient.Do(request)
	if err != nil {
		return nil, &coreRequestError{cause: err, mayHaveReachedCore: true}
	}
	if response.StatusCode == http.StatusUnauthorized {
		// Sessions are intentionally process-local. A restarted core rejects the
		// old handle; invalidate only the exact handle used for this request so
		// the next browser read or heartbeat performs a fresh same-UID operator
		// bootstrap. The rejected request itself is never retried implicitly.
		client.invalidateRejectedHandle(handle)
	}
	return response, nil
}

func (client *coreClient) operatorHandle(ctx context.Context, intent string) (string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.closed {
		return "", errors.New("Teamup operator client is closed")
	}
	if client.handle == "" {
		if err := client.bootstrapOperatorLocked(ctx, intent); err != nil {
			return "", err
		}
	}
	return client.handle, nil
}

func (client *coreClient) invalidateRejectedHandle(rejected string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if !client.closed && client.handle == rejected {
		client.handle = ""
	}
}

func (client *coreClient) heartbeatLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			heartbeatContext, cancel := context.WithTimeout(ctx, interval)
			_ = client.heartbeat(heartbeatContext)
			cancel()
		}
	}
}

// coreGone reports a dial failure that verifies no listener at the core's
// Unix endpoint: the socket is absent or refuses connections. Cancellation,
// timeouts, permission and resource errors are not proof and stay errors.
func coreGone(err error) bool {
	var dial *net.OpError
	if !errors.As(err, &dial) || dial.Op != "dial" {
		return false
	}
	return errors.Is(dial.Err, syscall.ECONNREFUSED) || errors.Is(dial.Err, syscall.ENOENT)
}
