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
)

type coreClient struct {
	httpClient *http.Client

	mu     sync.Mutex
	handle string
	closed bool
	wake   func(context.Context) error
	wakeMu sync.Mutex
}

// A failed operator bootstrap cannot have sent the requested API mutation.
// Once Do starts, a network error cannot prove that the core did not commit it.
type coreRequestError struct {
	cause              error
	mayHaveReachedCore bool
}

func (err *coreRequestError) Error() string { return err.cause.Error() }
func (err *coreRequestError) Unwrap() error { return err.cause }

// wakeContextKey marks a request made on behalf of a human using the Web UI.
// Only such a request may wake an on-demand server that has idled out.
type wakeContextKey struct{}

func withWake(ctx context.Context) context.Context {
	return context.WithValue(ctx, wakeContextKey{}, true)
}

// newCoreClient dials the core's Unix socket. When a use finds no listener
// there (the on-demand server idled out), wake starts the server and the dial
// is repeated once. A failed dial never reached the core, so repeating it
// cannot duplicate an effect.
func newCoreClient(socketPath string, wake func(context.Context) error) *coreClient {
	client := &coreClient{wake: wake}
	transport := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			connection, err := dialVerifiedCore(ctx, socketPath)
			if err == nil || !coreGone(err) || client.wake == nil || ctx.Value(wakeContextKey{}) == nil {
				return connection, err
			}
			client.wakeMu.Lock()
			wakeErr := client.wake(ctx)
			client.wakeMu.Unlock()
			if wakeErr != nil {
				return nil, errors.Join(err, fmt.Errorf("wake the project server: %w", wakeErr))
			}
			return dialVerifiedCore(ctx, socketPath)
		},
	}
	client.httpClient = &http.Client{Transport: transport}
	return client
}

// bootstrapOperator opens the session when a human launches the Web UI, which
// is a use.
func (client *coreClient) bootstrapOperator(ctx context.Context) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.bootstrapOperatorLocked(withWake(ctx), intentUse)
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

func (client *coreClient) heartbeat(ctx context.Context, intent string) error {
	response, err := client.authorizedRequest(ctx, http.MethodPost, "/v1/session:heartbeat", nil, nil, intent)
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
	if intent == intentUse {
		ctx = withWake(ctx)
	}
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

// heartbeatLoop renews the operator session. While a browser tab holds a live
// connection, a human is using the Web UI, so the heartbeat is a use: it keeps
// the on-demand server awake and wakes it if it has stopped. Without a live
// tab it stays passive and lets the server idle out. now asks for one
// immediate heartbeat, for example when a tab connects.
func (client *coreClient) heartbeatLoop(ctx context.Context, interval time.Duration, intent func() string, now <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-now:
		}
		heartbeatContext, cancel := context.WithTimeout(ctx, interval)
		_ = client.heartbeat(heartbeatContext, intent())
		cancel()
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
