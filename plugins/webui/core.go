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
	"strings"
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

	mu                sync.Mutex
	tabs              map[tabLoadKey]*tabConn
	heartbeatInterval time.Duration
	closed            bool
	// roomTooOld remembers a local refusal of the room's protocol until the
	// launcher restarts: no further bootstrap is attempted.
	roomTooOld *errRoomTooOld
	wake       func(context.Context) error
	// wakeSlot serializes wakes; waiting for it honours the caller's context.
	wakeSlot chan struct{}
	closing  atomic.Bool
	// loadEnded tells whether a newer load ended a load; an ended load
	// never opens a room connection. Nil in tests that need no launcher.
	loadEnded func(clientID, tab, load string) bool
}

// A failed operator bootstrap cannot have sent the requested API mutation.
// Once Do starts, a network error cannot prove that the core did not commit it.
// coreRefusal is the room's own protocol refusal (409 teamup_updated), kept so
// the browser sees the genuine code instead of a generic 502.
type coreRefusal struct{ document []byte }

func (refusal *coreRefusal) Error() string { return "the Teamup room refused this protocol" }

// errLoadReplaced marks a request of a load a newer load of its tab ended.
var errLoadReplaced = errors.New("a newer load of this tab holds the room connection")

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
func newCoreClient(socketPath string, wake func(context.Context) error, interval ...time.Duration) *coreClient {
	client := &coreClient{wake: wake, wakeSlot: make(chan struct{}, 1), tabs: map[tabLoadKey]*tabConn{}}
	if len(interval) > 0 {
		client.heartbeatInterval = interval[0]
	}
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
	// Wake serialization is independent of the per-pair admission flights.
	if client.closing.Load() {
		return errors.New("Teamup operator client is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return client.wake(ctx)
}

// activity records a use through the live tab's room connection. An unsigned
// /v1/activity is passive. A lost session is repaired once, as for the proxy;
// replacement never admits an old load again.
func (client *coreClient) activity(ctx context.Context) error {
	for attempt := 0; ; attempt++ {
		response, err := client.authorizedRequest(ctx, http.MethodPost, "/v1/activity", nil, nil, intentUse)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(response.Body, maximumCoreResponseBytes))
		_ = response.Body.Close()
		if response.StatusCode == http.StatusNoContent {
			return readErr
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 && (readErr != nil || coreErrorCode(data) != "replaced") {
			continue
		}
		return fmt.Errorf("Teamup activity returned %s", response.Status)
	}
}

// roomHandle never leaves this file. The room, not the launcher, decides
// replacement. A load retains the connection it admitted, even when a newer
// load with the same tab bootstraps and replaces it in the room.
type roomHandle string
type tabLoadKey struct{ Tab, Load string }
type browserConnection struct {
	Client string
	Key    tabLoadKey
}
type browserConnectionContextKey struct{}

func withBrowserConnection(ctx context.Context, clientID, tab, load string) context.Context {
	return context.WithValue(ctx, browserConnectionContextKey{}, browserConnection{clientID, tabLoadKey{tab, load}})
}

type tabConn struct {
	clientID string
	handle   roomHandle
	ended    bool
	cancel   context.CancelFunc
	// All fields use client.mu. Only this pair waits for its bootstrap;
	// the mutex is never held over that network request.
	bootstrapDone chan struct{}
}

func (client *coreClient) tabConnection(ctx context.Context) (*tabConn, browserConnection, error) {
	if err := ctx.Err(); err != nil {
		return nil, browserConnection{}, err
	}
	identity, ok := ctx.Value(browserConnectionContextKey{}).(browserConnection)
	if !ok || identity.Client == "" || identity.Key.Tab == "" || identity.Key.Load == "" {
		return nil, identity, errors.New("browser connection identity is required")
	}
	if client.loadEnded != nil && client.loadEnded(identity.Client, identity.Key.Tab, identity.Key.Load) {
		return nil, identity, errLoadReplaced
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.closed {
		return nil, identity, errors.New("Teamup operator client is closed")
	}
	if client.roomTooOld != nil {
		return nil, identity, client.roomTooOld
	}
	if client.tabs == nil {
		client.tabs = map[tabLoadKey]*tabConn{}
	}
	conn := client.tabs[identity.Key]
	if conn == nil {
		conn = &tabConn{clientID: identity.Client}
		client.tabs[identity.Key] = conn
	}
	if conn.clientID != identity.Client {
		return nil, identity, errors.New("browser connection belongs to another client")
	}
	return conn, identity, nil
}
func (client *coreClient) bootstrapOperator(ctx context.Context) error {
	_, err := client.operatorHandle(withWake(ctx), intentUse)
	return err
}
func (client *coreClient) operatorHandle(ctx context.Context, intent string) (roomHandle, error) {
	conn, identity, err := client.tabConnection(ctx)
	if err != nil {
		return "", err
	}
	return client.connectionHandle(ctx, intent, conn, identity)
}
func (client *coreClient) connectionHandle(ctx context.Context, intent string, conn *tabConn, identity browserConnection) (roomHandle, error) {
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		client.mu.Lock()
		if client.closed || client.tabs[identity.Key] != conn {
			client.mu.Unlock()
			return "", errors.New("Teamup operator client connection is closed")
		}
		if client.roomTooOld != nil {
			refusal := client.roomTooOld
			client.mu.Unlock()
			return "", refusal
		}
		if conn.handle != "" {
			handle := conn.handle
			client.mu.Unlock()
			return handle, nil
		}
		if conn.ended {
			client.mu.Unlock()
			return "", errors.New("browser room connection is closed")
		}
		if pending := conn.bootstrapDone; pending != nil {
			client.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-pending:
				continue
			}
		}
		conn.bootstrapDone = make(chan struct{})
		client.mu.Unlock()
		break
	}
	handle, err := client.bootstrapConnection(ctx, intent, identity)
	client.mu.Lock()
	if err == nil && (client.closed || conn.ended || client.tabs[identity.Key] != conn) {
		err = errors.New("browser room connection ended during bootstrap")
	}
	if client.roomTooOld != nil {
		err = client.roomTooOld
	}
	if err == nil {
		conn.handle = handle
		if client.heartbeatInterval > 0 && conn.cancel == nil {
			heartbeatCtx, cancel := context.WithCancel(withBrowserConnection(context.Background(), identity.Client, identity.Key.Tab, identity.Key.Load))
			conn.cancel = cancel
			go client.heartbeatLoop(heartbeatCtx, client.heartbeatInterval)
		}
	}
	close(conn.bootstrapDone)
	conn.bootstrapDone = nil
	client.mu.Unlock()
	if err != nil {
		if handle != "" {
			_ = client.closeHandle(ctx, handle)
		}
		return "", err
	}
	return handle, nil
}

func (client *coreClient) bootstrapConnection(ctx context.Context, intent string, identity browserConnection) (roomHandle, error) {
	data, _ := json.Marshal(struct {
		AttachHuman bool   `json:"attach_human"`
		Protocol    int    `json:"connector_protocol"`
		Client      string `json:"client,omitempty"`
		Tab         string `json:"tab,omitempty"`
	}{identity.Client != "", connectorProtocol, identity.Client, identity.Key.Tab})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamup/v1/sessions/operator", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(intentHeader, intent)
	response, err := client.httpClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("open Teamup operator session: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(io.LimitReader(response.Body, maximumCoreResponseBytes))
		if response.StatusCode == http.StatusConflict && coreErrorCode(data) == "teamup_updated" {
			return "", &coreRefusal{document: data}
		}
		return "", fmt.Errorf("open Teamup operator session: core returned %s", response.Status)
	}
	var doc struct {
		Handle       roomHandle `json:"session_handle"`
		ConnectionID string     `json:"connection_id"`
		Protocol     *int       `json:"connector_protocol"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes+1)).Decode(&doc); err != nil || doc.Handle == "" {
		return "", errors.New("open Teamup operator session: invalid core response")
	}
	if err := checkRoomProtocol(roomProtocolOrOne(doc.Protocol)); err != nil {
		var refusal *errRoomTooOld
		errors.As(err, &refusal)
		client.mu.Lock()
		if client.roomTooOld == nil {
			client.roomTooOld = refusal
			_, _ = fmt.Fprintln(launcherLog, "teamup-webui: "+refusal.Error()+" ("+refusal.diagnostic()+")")
		}
		client.mu.Unlock()
		_ = client.closeHandle(ctx, doc.Handle)
		return "", refusal
	}
	if identity.Client != "" {
		_, _ = fmt.Fprintf(launcherLog, "teamup-webui: tab %s load %s: bootstrap opened %s\n", identity.Key.Tab, identity.Key.Load, doc.ConnectionID)
	}
	return doc.Handle, nil
}
func coreErrorCode(data []byte) string {
	var d struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &d)
	return d.Error.Code
}
func (client *coreClient) authorizedRequest(ctx context.Context, method, path string, body io.Reader, headers http.Header, intent string) (*http.Response, error) {
	if intent == intentUse {
		ctx = withWake(ctx)
	}
	conn, identity, err := client.tabConnection(ctx)
	if err != nil {
		return nil, &coreRequestError{cause: err}
	}
	handle, err := client.connectionHandle(ctx, intent, conn, identity)
	if err != nil {
		return nil, &coreRequestError{cause: err}
	}
	request, err := coreSessionRequest(ctx, handle, method, path, body, headers, intent)
	if err != nil {
		return nil, &coreRequestError{cause: err}
	}
	response, err := client.httpClient.Do(request)
	if err != nil {
		return nil, &coreRequestError{cause: err, mayHaveReachedCore: true}
	}
	if response.StatusCode == http.StatusUnauthorized {
		data, readErr := io.ReadAll(io.LimitReader(response.Body, maximumCoreResponseBytes+1))
		response.Body.Close()
		if readErr != nil {
			return nil, &coreRequestError{cause: readErr, mayHaveReachedCore: true}
		}
		response.Body = io.NopCloser(bytes.NewReader(data))
		code := coreErrorCode(data)
		replaced := code == "replaced"
		if code == "" {
			code = "unauthenticated"
		}
		_, _ = fmt.Fprintf(launcherLog, "teamup-webui: tab %s load %s: refused %s\n", identity.Key.Tab, identity.Key.Load, code)
		client.mu.Lock()
		if conn.handle == handle {
			if replaced {
				conn.ended = true
				if conn.cancel != nil {
					conn.cancel()
				}
			} else if !conn.ended {
				conn.handle = ""
			}
		}
		client.mu.Unlock()
		// Keep an ended pair and its original handle until normal lease/client
		// cleanup. Late requests still receive the room's refusal; they cannot
		// look unseen and bootstrap a session that replaces the newer page.
	}
	return response, nil
}
func (client *coreClient) sessionRequest(ctx context.Context, handle roomHandle, method, path string, body io.Reader, headers http.Header, intent string) (*http.Response, error) {
	request, err := coreSessionRequest(ctx, handle, method, path, body, headers, intent)
	if err != nil {
		return nil, err
	}
	return client.httpClient.Do(request)
}

func coreSessionRequest(ctx context.Context, handle roomHandle, method, path string, body io.Reader, headers http.Header, intent string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup"+path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", teamupAuthorizationScheme+" "+string(handle))
	request.Header.Set(intentHeader, intent)
	for k, values := range headers {
		for _, v := range values {
			request.Header.Add(k, v)
		}
	}
	return request, nil
}

const webUIConfigRoute = "/v1/config/plugins/" + webUIPluginID

type roomConfiguration struct {
	Revision string                     `json:"revision"`
	Plugins  map[string]json.RawMessage `json:"plugins"`
}

func (launcher *launcher) bindConfigured(ctx context.Context) (net.Listener, error) {
	if launcher.options.Listen != "" && launcher.options.PublicURL != "" {
		return launcher.bind()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Configuration uses a short-lived operator session without a browser
	// identity, so opening the page server doesn't attach a human connection.
	handle, err := launcher.core.bootstrapConnection(withWake(ctx), intentUse, browserConnection{})
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancelClose()
		_ = launcher.core.closeHandle(closeCtx, handle)
	}()
	config, err := launcher.core.readConfiguration(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("read Web UI settings: %w", err)
	}
	if err := launcher.applySavedListenSettings(config.Plugins[webUIPluginID]); err != nil {
		return nil, err
	}
	listener, err := launcher.bind()
	if err != nil {
		return nil, err
	}
	if launcher.options.Listen == "" && launcher.settings.Port == 0 {
		port := listener.Addr().(*net.TCPAddr).Port
		if err := launcher.core.saveListenPort(ctx, handle, config.Revision, port); err != nil {
			reason := strings.TrimRight(err.Error(), ".")
			fmt.Fprintf(launcherLog, "Couldn't save port %d in plugin.webui.json: %s. The next start picks a free port again.\n", port, reason)
		}
	}
	return listener, nil
}

func (client *coreClient) readConfiguration(ctx context.Context, handle roomHandle) (roomConfiguration, error) {
	var config roomConfiguration
	response, err := client.sessionRequest(ctx, handle, http.MethodGet, "/v1/config", nil, nil, intentPassive)
	if err != nil {
		return config, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return config, fmt.Errorf("core returned %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes+1)).Decode(&config); err != nil {
		return config, err
	}
	if config.Revision == "" {
		return config, errors.New("core returned no settings revision")
	}
	return config, nil
}

func (client *coreClient) saveListenPort(ctx context.Context, handle roomHandle, revision string, port int) error {
	stale, err := client.putListenPort(ctx, handle, revision, port)
	if !stale {
		return err
	}
	config, err := client.readConfiguration(ctx, handle)
	if err != nil {
		return err
	}
	_, err = client.putListenPort(ctx, handle, config.Revision, port)
	return err
}

func (client *coreClient) putListenPort(ctx context.Context, handle roomHandle, revision string, port int) (stale bool, err error) {
	body, err := json.Marshal(struct {
		Revision string         `json:"expected_revision"`
		Values   map[string]int `json:"values"`
	}{revision, map[string]int{"port": port}})
	if err != nil {
		return false, err
	}
	headers := http.Header{"Content-Type": {"application/json"}}
	response, err := client.sessionRequest(ctx, handle, http.MethodPut, webUIConfigRoute, bytes.NewReader(body), headers, intentUse)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK {
		_, err := io.Copy(io.Discard, io.LimitReader(response.Body, maximumCoreResponseBytes))
		return false, err
	}
	var problem struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Problems []string `json:"problems"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes)).Decode(&problem)
	stale = response.StatusCode == http.StatusConflict && problem.Error.Code == "config_stale"
	switch {
	case len(problem.Problems) > 0:
		return stale, errors.New(strings.Join(problem.Problems, "; "))
	case problem.Error.Message != "":
		return stale, errors.New(problem.Error.Message)
	default:
		return stale, fmt.Errorf("core returned %s", response.Status)
	}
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
func (client *coreClient) heartbeatLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			timed, cancel := context.WithTimeout(ctx, interval)
			err := client.heartbeat(timed)
			cancel()
			var tooOld *errRoomTooOld
			if errors.As(err, &tooOld) {
				return
			}
		}
	}
}
func (client *coreClient) close(ctx context.Context) error {
	client.closing.Store(true)
	client.mu.Lock()
	client.closed = true
	client.mu.Unlock()
	return client.closeClientTabs(ctx, "")
}
func (client *coreClient) closeClientTabs(ctx context.Context, clientID string) error {
	client.mu.Lock()
	var connections []*tabConn
	for key, conn := range client.tabs {
		if clientID == "" || conn.clientID == clientID {
			delete(client.tabs, key)
			connections = append(connections, conn)
		}
	}
	client.mu.Unlock()
	var result error
	for _, conn := range connections {
		result = errors.Join(result, client.endConnection(ctx, conn))
	}
	return result
}
func (client *coreClient) closeTab(ctx context.Context, clientID string, key tabLoadKey) error {
	client.mu.Lock()
	conn := client.tabs[key]
	if conn != nil && conn.clientID == clientID {
		delete(client.tabs, key)
	} else {
		conn = nil
	}
	client.mu.Unlock()
	if conn == nil {
		return nil
	}
	return client.endConnection(ctx, conn)
}
func (client *coreClient) endConnection(ctx context.Context, conn *tabConn) error {
	client.mu.Lock()
	conn.ended = true
	if conn.cancel != nil {
		conn.cancel()
	}
	handle := conn.handle
	client.mu.Unlock()
	if handle == "" {
		return nil
	}
	return client.closeHandle(ctx, handle)
}
func (client *coreClient) closeHandle(ctx context.Context, handle roomHandle) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://teamup/v1/session", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", teamupAuthorizationScheme+" "+string(handle))
	request.Header.Set(intentHeader, intentPassive)
	client.httpClient.CloseIdleConnections()
	response, err := client.httpClient.Do(request)
	if err != nil {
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
