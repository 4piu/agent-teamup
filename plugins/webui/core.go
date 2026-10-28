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
	"sync/atomic"
	"syscall"
	"time"
)

// The intent header; these literals mirror internal/activity in the core. A
// human action (opening the Web UI, a browser write) is a use, and so is a
// connected tab: while one is live the launcher posts activity pulses.
// Viewing, polling, the event stream and the session heartbeat are passive;
// with no tab connected the room can idle out.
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
	// roomTooOld remembers a local refusal of the room's protocol until the
	// launcher restarts: no further bootstrap is attempted.
	roomTooOld *errRoomTooOld
	wake       func(context.Context) error
	// wakeSlot serializes wakes; waiting for it honours the caller's context.
	wakeSlot chan struct{}
	closing  atomic.Bool
}

// A failed operator bootstrap cannot have sent the requested API mutation.
// Once Do starts, a network error cannot prove that the core did not commit it.
// coreRefusal is the room's own protocol refusal (409 teamup_updated), kept so
// the browser sees the genuine code instead of a generic 502 (W-6 A7).
type coreRefusal struct{ document []byte }

func (refusal *coreRefusal) Error() string { return "the Teamup room refused this protocol" }

type coreRequestError struct {
	cause              error
	mayHaveReachedCore bool
}

func (err *coreRequestError) Error() string { return err.cause.Error() }
func (err *coreRequestError) Unwrap() error { return err.cause }

// wakeContextKey marks a request made on behalf of a human using the Web UI.
// Only such a request may wake an on-demand server that has idled out. The
// value is the request's own context: http.Transport detaches cancellation
// from the context it passes to DialContext, so the wake is bound to this one.
type wakeContextKey struct{}

func withWake(ctx context.Context) context.Context {
	return context.WithValue(ctx, wakeContextKey{}, ctx)
}

// newCoreClient dials the core's Unix socket. When a use finds no listener
// there (the on-demand server idled out), wake starts the server and the dial
// is repeated once. A failed dial never reached the core, so repeating it
// cannot duplicate an effect.
func newCoreClient(socketPath string, wake func(context.Context) error) *coreClient {
	client := &coreClient{wake: wake, wakeSlot: make(chan struct{}, 1)}
	transport := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			connection, err := dialVerifiedCore(ctx, socketPath)
			origin, _ := ctx.Value(wakeContextKey{}).(context.Context)
			if err == nil || !coreGone(err) || client.wake == nil || origin == nil {
				return connection, err
			}
			if wakeErr := client.wakeOnce(origin); wakeErr != nil {
				return nil, errors.Join(err, fmt.Errorf("wake the project server: %w", wakeErr))
			}
			return dialVerifiedCore(origin, socketPath)
		},
	}
	client.httpClient = &http.Client{Transport: transport}
	return client
}

// wakeOnce runs one serialized wake bound to the originating request. Waiting
// for another wake and the wake itself both end with ctx, and a closed client
// never wakes the server.
func (client *coreClient) wakeOnce(ctx context.Context) error {
	select {
	case client.wakeSlot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-client.wakeSlot }()
	// Not client.mu: an operator bootstrap holds it across the request whose
	// dial is waking the server.
	if client.closing.Load() {
		return errors.New("Teamup operator client is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return client.wake(ctx)
}

// activity records one use for a connected tab: POST /v1/activity is always
// a use and needs no session. It wakes a server that has idled out.
func (client *coreClient) activity(ctx context.Context) error {
	ctx = withWake(ctx)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamup/v1/activity", nil)
	if err != nil {
		return err
	}
	request.Header.Set(intentHeader, intentUse)
	response, err := client.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maximumCoreResponseBytes))
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("Teamup activity returned %s", response.Status)
	}
	return nil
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
	if client.roomTooOld != nil {
		return client.roomTooOld
	}
	if client.handle != "" {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamup/v1/sessions/operator", bytes.NewBufferString(fmt.Sprintf(`{"attach_human":true,"connector_protocol":%d}`, connectorProtocol)))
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
		data, _ := io.ReadAll(io.LimitReader(response.Body, maximumCoreResponseBytes))
		var refusal struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if response.StatusCode == http.StatusConflict && json.Unmarshal(data, &refusal) == nil && refusal.Error.Code == "teamup_updated" {
			return &coreRefusal{document: data}
		}
		return fmt.Errorf("open Teamup operator session: core returned %s", response.Status)
	}
	var document struct {
		SessionHandle     string `json:"session_handle"`
		ConnectorProtocol *int   `json:"connector_protocol"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes+1))
	if err := decoder.Decode(&document); err != nil || document.SessionHandle == "" {
		return errors.New("open Teamup operator session: invalid core response")
	}
	if err := checkRoomProtocol(roomProtocolOrOne(document.ConnectorProtocol)); err != nil {
		// The room issued a session before this launcher could judge it. Close
		// it, remember the refusal, and bootstrap no more until restart.
		var tooOld *errRoomTooOld
		errors.As(err, &tooOld)
		_ = client.closeHandle(ctx, document.SessionHandle)
		client.roomTooOld = tooOld
		_, _ = fmt.Fprintln(launcherLog, "teamup-webui: "+tooOld.Error()+" ("+tooOld.diagnostic()+")")
		return tooOld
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
	client.closing.Store(true)
	client.mu.Lock()
	handle := client.handle
	client.handle = ""
	client.closed = true
	client.mu.Unlock()
	if handle == "" {
		return nil
	}
	return client.closeHandle(ctx, handle)
}

// closeHandle ends one room session by its handle.
func (client *coreClient) closeHandle(ctx context.Context, handle string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://teamup/v1/session", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", teamupAuthorizationScheme+" "+handle)
	request.Header.Set(intentHeader, intentPassive)
	// A pooled connection may belong to a room that has just stopped. net/http does not retry a DELETE on it, so the close
	// fail with "server closed idle connection" instead of finding no listener; a fresh connection reports the absence.
	client.httpClient.CloseIdleConnections()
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

// heartbeatLoop renews the operator session. The session heartbeat is a
// passive finalizer: it never counts as a use, so it never keeps the room up.
func (client *coreClient) heartbeatLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			heartbeatContext, cancel := context.WithTimeout(ctx, interval)
			err := client.heartbeat(heartbeatContext)
			cancel()
			var tooOld *errRoomTooOld
			if errors.As(err, &tooOld) {
				// Refused once and logged once; the proxy answers the page.
				return
			}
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
