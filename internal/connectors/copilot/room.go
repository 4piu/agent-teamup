package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/google/uuid"
)

const (
	roomRequestTimeout  = 10 * time.Second
	roomHeartbeat       = 20 * time.Second
	roomStatusFreshness = 60 * time.Second
	maximumSSELine      = 24<<20 + 1024
	maximumRoomBody     = 24 << 20
)

type instruction struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
	Removed   bool   `json:"removed,omitempty"`
}

type attachment struct {
	MemberID       string        `json:"member_id"`
	AuthorityEpoch int64         `json:"authority_epoch"`
	NativeSubject  string        `json:"native_subject"`
	ChannelIDs     []string      `json:"channel_ids"`
	Instructions   []instruction `json:"instructions"`
}

type roomSession struct {
	client     *http.Client
	handle     string
	generation uint64
}

type copilotRoom struct {
	mu                  sync.RWMutex
	attachment          attachment
	session             roomSession
	subject             string
	projectRoot         string
	expectedRoomID      string
	pinnedMember        *connectorchat.PinnedMember
	cancel              context.CancelFunc
	group               sync.WaitGroup
	reconnectMu         sync.Mutex
	nextRetry           time.Time
	retryDelay          time.Duration
	connected           bool
	eventCursor         int64
	cursorSet           bool
	instructionsChanged bool
	pendingInstructions []instruction
	closed              bool
	status              nativeStatus
	ctx                 context.Context
	terminal            error
	fenced              chan struct{}
	cleanupTarget       roomSession
	cleanupDone         chan struct{}
	cleanupClaimed      bool
	cleanupResult       error
	drainOnce           sync.Once
	drainDone           chan struct{}
	bootstrapSession    func(context.Context) (*http.Client, bootstrapResponse, error)
	// dormantWake starts the dormant loop after background contact is lost.
	dormantWake chan struct{}
	// dormantProbeInterval overrides the project setting, for tests.
	dormantProbeInterval time.Duration
}

type nativeStatus struct {
	availability string
	reasonCode   string
	summary      string
	workState    string
	observedAt   time.Time
}

type bootstrapResponse struct {
	SessionHandle string `json:"session_handle"`
	Member        struct {
		ID             string `json:"id"`
		AuthorityEpoch int64  `json:"authority_epoch"`
	} `json:"member"`
	ChannelIDs   []string      `json:"channel_ids"`
	Instructions []instruction `json:"instructions"`
}

type contextSnapshot struct {
	ThroughSequence int64 `json:"through_sequence"`
	Cohorts         []struct {
		ChannelID string   `json:"channel_id"`
		MemberIDs []string `json:"member_ids"`
	} `json:"cohorts"`
	Instructions []instruction `json:"instructions"`
}

type roomAPIError struct {
	status int
	code   string
}

type roomTransportError struct{ cause error }

func (failure *roomTransportError) Error() string { return "Teamup API transport failed" }
func (failure *roomTransportError) Unwrap() error { return failure.cause }

var (
	errRoomResponseTooLarge = errors.New("Teamup API response exceeds 24 MiB")
	errRoomResponseInvalid  = errors.New("Teamup API returned invalid JSON")
)

func (failure *roomAPIError) Error() string {
	return fmt.Sprintf("Teamup API returned HTTP %d (%s)", failure.status, failure.code)
}

func (failure *roomAPIError) APIErrorCode() string { return failure.code }
func (failure *roomAPIError) APIErrorStatus() int  { return failure.status }

func newCopilotRoom(parent context.Context, projectRoot, subject, expectedRoomID string) (*copilotRoom, error) {
	return newCopilotRoomWithSetup(parent, parent, projectRoot, subject, expectedRoomID)
}

func newCopilotRoomWithSetup(parent, setup context.Context, projectRoot, subject, expectedRoomID string) (*copilotRoom, error) {
	roomCtx, cancel := context.WithCancel(parent)
	room := &copilotRoom{
		subject: subject, cancel: cancel, ctx: roomCtx, fenced: make(chan struct{}),
		pinnedMember: connectorchat.PinnedMemberFromContext(parent),
		status:       nativeStatus{availability: "unknown", workState: "unknown", observedAt: time.Now().UTC()},
	}
	// The extension-owned hello selects both values. Neither is accepted from a
	// model tool argument. Project discovery is anchored to that bound root.
	room.projectRoot = projectRoot
	room.expectedRoomID = expectedRoomID
	if err := room.initialize(setup); err != nil {
		return nil, err
	}
	return room, nil
}

func (room *copilotRoom) initialize(roomCtx context.Context) error {
	if err := room.establish(roomCtx, 0, false); err != nil {
		room.cancel()
		return err
	}
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return room.closedErr()
	}
	if room.dormantWake == nil {
		room.dormantWake = make(chan struct{}, 1)
	}
	room.group.Add(3)
	room.mu.Unlock()
	go func() {
		defer room.group.Done()
		room.heartbeat(room.ctx)
	}()
	go func() {
		defer room.group.Done()
		room.events(room.ctx)
	}()
	go func() {
		defer room.group.Done()
		room.dormant(room.ctx)
	}()
	return nil
}

// wakeDormant hands a lost background connection to the dormant loop.
func (room *copilotRoom) wakeDormant() {
	if room.dormantWake == nil {
		return
	}
	select {
	case room.dormantWake <- struct{}{}:
	default:
	}
}

// dormant waits for a running server after background contact was lost, and
// never starts one. Each attempt is a passive establish that commits through
// the same closed, generation, member, epoch and pin checks as any reattach.
func (room *copilotRoom) dormant(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-room.dormantWake:
		}
		for !room.isConnected() {
			if room.closedErr() != nil {
				return
			}
			current := room.currentSession()
			attemptCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
			err := room.establish(attemptCtx, current.generation, false)
			cancel()
			if errors.Is(err, errCopilotRoomClosed) {
				_ = room.finishFence()
				return
			}
			if room.isConnected() {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(room.probeInterval()):
			}
		}
	}
}

func (room *copilotRoom) probeInterval() time.Duration {
	if room.dormantProbeInterval > 0 {
		return room.dormantProbeInterval
	}
	if interval, err := runtimecore.DormantProbeInterval(room.projectRoot); err == nil && interval > 0 {
		return interval
	}
	return 2 * time.Second
}

// probeRuntime and ensureRuntime are the two discovery modes; tests replace
// them to observe the choice.
var (
	probeRuntime  = runtimecore.Probe
	ensureRuntime = runtimecore.Ensure
)

func bootstrapCopilotSession(parent context.Context, projectRoot, subject, expectedRoomID string, pin *connectorchat.PinnedMember) (*http.Client, bootstrapResponse, error) {
	if err := verifyCopilotRoomIntent(parent, projectRoot, expectedRoomID); err != nil {
		return nil, bootstrapResponse{}, err
	}
	// A use may start the server; passive work only finds a running one.
	discoverCtx, cancelDiscover := context.WithTimeout(parent, roomRequestTimeout)
	var status runtimecore.Status
	var err error
	if connectorchat.IsPassive(parent) {
		status, err = probeRuntime(discoverCtx, projectRoot)
	} else {
		status, err = ensureRuntime(discoverCtx, projectRoot)
	}
	cancelDiscover()
	if err != nil {
		return nil, bootstrapResponse{}, err
	}
	if status.ProjectID != expectedRoomID {
		return nil, bootstrapResponse{}, fmt.Errorf("Copilot connector belongs to Teamup room %s, but this directory resolves to %s; reinstall the connector here", expectedRoomID, status.ProjectID)
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localruntime.DialVerified(ctx, status.SocketPath)
		},
	}
	client := &http.Client{Transport: transport}
	body, err := connectorchat.BootstrapBodyWithAuthority(copilotBYOCProfile(), subject, nil, pin)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, err
	}
	var response bootstrapResponse
	requestCtx, cancelRequest := context.WithTimeout(parent, roomRequestTimeout)
	err = roomRequest(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, "", nil, &response)
	cancelRequest()
	if err != nil {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" || response.Member.AuthorityEpoch < 1 {
		return nil, bootstrapResponse{}, errors.Join(errors.New("incomplete Teamup agent bootstrap response"), (&copilotRoom{}).closeSession(client, response.SessionHandle))
	}
	return client, response, nil
}

func verifyCopilotRoomIntent(ctx context.Context, projectRoot, expectedRoomID string) error {
	ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	selected, err := project.Discover(ctx, projectRoot)
	if err != nil {
		return fmt.Errorf("discover Copilot Teamup room: %w", err)
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return fmt.Errorf("Copilot connector belongs to Teamup room %s, but this directory resolves to %s; reinstall the connector here", expectedRoomID, selected.Binding.ProjectID)
	}
	return nil
}

func (room *copilotRoom) establish(ctx context.Context, observedGeneration uint64, throttle bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if room.ctx != nil {
		stop := context.AfterFunc(room.ctx, cancel)
		defer stop()
	}
	room.reconnectMu.Lock()
	defer room.reconnectMu.Unlock()
	if err := room.closedErr(); err != nil {
		return err
	}
	current := room.currentSession()
	if current.generation != observedGeneration {
		return nil
	}
	if throttle && time.Now().Before(room.nextRetry) {
		return errors.New("Teamup reattachment is waiting for its bounded retry delay")
	}
	bootstrap := room.bootstrapSession
	if bootstrap == nil {
		room.mu.RLock()
		pin := room.pinnedMember
		room.mu.RUnlock()
		bootstrap = func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
			return bootstrapCopilotWithStoppingRetry(ctx, func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
				return bootstrapCopilotSession(ctx, room.projectRoot, room.subject, room.expectedRoomID, pin)
			})
		}
	}
	client, response, err := bootstrap(ctx)
	if err == nil {
		room.mu.RLock()
		pin := room.pinnedMember
		room.mu.RUnlock()
		if response.Member.AuthorityEpoch < 1 {
			err = errors.New("incomplete Teamup agent bootstrap response")
		} else if pin != nil && (pin.MemberID != response.Member.ID || pin.AuthorityEpoch != response.Member.AuthorityEpoch) {
			err = connectorchat.ErrPinConflict
		}
	}
	if cause := localroom.AttachmentTerminalCause(err); cause != nil {
		room.markFenced(cause) // decide while reconnectMu is still held
		return room.closedErr()
	}
	if err == nil {
		statusBody := room.agentStatusBody(time.Now().UTC())
		statusCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
		err = roomRequest(statusCtx, client, http.MethodPut, "/v1/session/agent-status", statusBody, response.SessionHandle, nil, nil)
		cancel()
	}
	var snapshot contextSnapshot
	if err == nil {
		snapshotCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
		err = roomRequest(snapshotCtx, client, http.MethodGet, "/v1/snapshot", nil, response.SessionHandle, nil, &snapshot)
		cancel()
	}
	if err != nil {
		if client != nil {
			err = errors.Join(err, room.closeSession(client, response.SessionHandle))
		}
		if closedErr := room.closedErr(); closedErr != nil {
			return errors.Join(closedErr, err)
		}
		// Only a failed use paces later uses. A passive probe fails every
		// interval while the server is down; counting it would refuse every
		// tool call, so a use could never start the server.
		if !connectorchat.IsPassive(ctx) {
			room.noteReconnectFailure()
		}
		return err
	}
	return room.commitSession(client, response, snapshot, current)
}

func (room *copilotRoom) commitSession(client *http.Client, response bootstrapResponse, snapshot contextSnapshot, current roomSession) error {
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return errors.Join(room.closedErr(), room.closeSession(client, response.SessionHandle))
	}
	if room.attachment.MemberID != "" && (room.attachment.MemberID != response.Member.ID || room.attachment.AuthorityEpoch != response.Member.AuthorityEpoch) {
		room.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.Background(), roomRequestTimeout)
		_ = roomRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil, nil)
		cancel()
		client.CloseIdleConnections()
		room.noteReconnectFailure()
		return errors.New("Teamup reattachment returned a different member for the pinned Copilot session")
	}
	pin := connectorchat.PinnedMember{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch}
	if err := connectorchat.ObservePinnedAttachment(room.ctx, pin); err != nil {
		room.mu.Unlock()
		return errors.Join(err, room.closeSession(client, response.SessionHandle))
	}
	room.pinnedMember = &pin
	oldClient := room.session.client
	channels, instructions := assignedContext(snapshot, response.Member.ID)
	if len(channels) == 0 && len(response.ChannelIDs) > 0 {
		channels = append([]string(nil), response.ChannelIDs...)
		instructions = append([]instruction(nil), response.Instructions...)
	}
	if room.attachment.MemberID != "" {
		room.recordInstructionChangesLocked(instructions)
	} else {
		room.pendingInstructions = append(room.pendingInstructions, instructions...)
	}
	room.attachment = attachment{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch, NativeSubject: room.subject, ChannelIDs: channels, Instructions: instructions}
	if !room.cursorSet {
		room.eventCursor, room.cursorSet = snapshot.ThroughSequence, true
	}
	room.session = roomSession{client: client, handle: response.SessionHandle, generation: current.generation + 1}
	room.connected = true
	room.mu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}
	room.nextRetry, room.retryDelay = time.Time{}, 0
	return nil
}

func assignedContext(snapshot contextSnapshot, memberID string) ([]string, []instruction) {
	assigned := make(map[string]bool)
	var channels []string
	for _, cohort := range snapshot.Cohorts {
		for _, candidate := range cohort.MemberIDs {
			if candidate == memberID {
				assigned[cohort.ChannelID] = true
				channels = append(channels, cohort.ChannelID)
				break
			}
		}
	}
	var instructions []instruction
	for _, value := range snapshot.Instructions {
		if assigned[value.ChannelID] {
			instructions = append(instructions, value)
		}
	}
	return channels, instructions
}

func (room *copilotRoom) currentSession() roomSession {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.session
}

func (room *copilotRoom) Attachment() attachment {
	room.mu.RLock()
	defer room.mu.RUnlock()
	result := room.attachment
	result.ChannelIDs = append([]string(nil), result.ChannelIDs...)
	result.Instructions = append([]instruction(nil), result.Instructions...)
	return result
}

func (room *copilotRoom) noteReconnectFailure() {
	if room.retryDelay == 0 {
		room.retryDelay = 250 * time.Millisecond
	} else {
		room.retryDelay *= 2
		if room.retryDelay > 5*time.Second {
			room.retryDelay = 5 * time.Second
		}
	}
	room.nextRetry = time.Now().Add(room.retryDelay)
}

func (room *copilotRoom) heartbeat(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	ticker := time.NewTicker(roomHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			requestCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
			err := room.requestAttached(requestCtx, http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
			if err == nil {
				body := room.agentStatusBody(time.Now().UTC())
				_ = room.requestAttached(requestCtx, http.MethodPut, "/v1/session/agent-status", body, nil, nil)
			}
			cancel()
		}
	}
}

func (room *copilotRoom) agentStatusBody(now time.Time) []byte {
	room.mu.RLock()
	status := room.status
	room.mu.RUnlock()
	if status.observedAt.IsZero() || now.Sub(status.observedAt) >= roomStatusFreshness {
		status = nativeStatus{availability: "unknown", workState: "unknown", observedAt: now}
	}
	activity := "unknown"
	if status.availability == "unavailable" {
		activity = "unavailable"
	} else if status.workState == "working" {
		activity = "busy"
	} else if status.workState == "idle" {
		activity = "idle"
	}
	var reason *connectorchat.Reason
	if status.reasonCode != "" {
		reason = &connectorchat.Reason{Code: status.reasonCode, Summary: status.summary}
	}
	var observed *time.Time
	if activity != "unknown" {
		observed = &status.observedAt
	}
	body, _ := json.Marshal(map[string]any{
		"status": activity, "reason": reason, "observed_at": observed,
		"native_support": connectorchat.NativeSupport{Queue: true},
	})
	return body
}

func (room *copilotRoom) observeNativeSignal(ctx context.Context, kind, errorType string, observedAt time.Time) error {
	room.mu.RLock()
	status := room.status
	room.mu.RUnlock()
	switch kind {
	case "working":
		if errorType != "" {
			return errors.New("working signal cannot contain an error type")
		}
		status = nativeStatus{availability: "available", workState: "working", observedAt: observedAt.UTC()}
	case "idle":
		if errorType != "" {
			return errors.New("idle signal cannot contain an error type")
		}
		if status.availability != "unavailable" {
			status = nativeStatus{availability: "available", workState: "idle", observedAt: observedAt.UTC()}
		} else {
			// session.idle normally follows session.error and proves only that the
			// failed turn stopped. It does not prove authentication, quota, or a
			// provider limit recovered, so retain the earlier availability evidence.
			status.workState = "idle"
		}
	case "error":
		status = nativeStatus{availability: "unavailable", workState: "unknown", observedAt: observedAt.UTC()}
		switch errorType {
		case "authentication":
			status.reasonCode, status.summary = "authentication_required", "Copilot authentication is required."
		case "authorization":
			status.reasonCode, status.summary = "authorization_required", "Copilot authorization is required."
		case "quota":
			status.reasonCode, status.summary = "quota_exhausted", "Copilot reported that quota is exhausted."
		case "rate_limit":
			status.reasonCode, status.summary = "rate_limited", "Copilot reported a rate limit."
		default:
			return errors.New("unsupported Copilot availability error type")
		}
	default:
		return errors.New("unsupported Copilot native status signal")
	}
	room.mu.Lock()
	if !observedAt.Before(room.status.observedAt) {
		room.status = status
	}
	room.mu.Unlock()
	requestCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	return room.requestAttached(requestCtx, http.MethodPut, "/v1/session/agent-status", room.agentStatusBody(time.Now().UTC()), nil, nil)
}

func (room *copilotRoom) Close(ctx context.Context) error {
	if room.cancel != nil {
		room.cancel()
	}
	room.markFenced(nil)
	room.finishFence()
	return room.waitClosed(ctx)
}

func (room *copilotRoom) request(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	if err := room.closedErr(); err != nil {
		return err
	}
	session := room.currentSession()
	if session.client == nil || session.handle == "" {
		return errors.New("Teamup agent session is disconnected")
	}
	err := roomRequest(ctx, session.client, method, path, body, session.handle, headers, target)
	if err == nil {
		room.setConnected(true)
		return nil
	}
	if ctx.Err() != nil {
		return errors.New("Teamup room request was cancelled or timed out")
	}
	if !reconnectableRoomError(err) {
		return err
	}
	room.setConnected(false)
	// Background work never reattaches inline: the dormant loop waits for a
	// running server.
	if connectorchat.IsPassive(ctx) {
		room.wakeDormant()
		return err
	}
	if reconnectErr := room.establish(ctx, session.generation, true); reconnectErr != nil {
		if errors.Is(reconnectErr, errCopilotRoomClosed) {
			cleanup := room.finishFence()
			return errors.Join(room.closedErr(), fmt.Errorf("request failed before reattach: %v", err), reconnectErr, cleanup)
		}
		return fmt.Errorf("%w; reattach failed: %v", err, reconnectErr)
	}
	replacement := room.currentSession()
	if replacement.generation == session.generation {
		return err
	}
	err = roomRequest(ctx, replacement.client, method, path, body, replacement.handle, headers, target)
	room.setConnected(err == nil || !reconnectableRoomError(err))
	return err
}

// requestAttached is background work: it never starts the server or
// reattaches inline. A lost connection goes to the dormant loop, which waits
// for a running server, so an intentional shutdown stays stopped.
func (room *copilotRoom) requestAttached(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	ctx = connectorchat.Passive(ctx)
	if err := room.closedErr(); err != nil {
		return err
	}
	session := room.currentSession()
	if session.client == nil || session.handle == "" {
		return errors.New("Teamup agent session is disconnected")
	}
	err := roomRequest(ctx, session.client, method, path, body, session.handle, headers, target)
	if err == nil {
		room.setConnected(true)
		return nil
	}
	if ctx.Err() != nil {
		return errors.New("Teamup room request was cancelled or timed out")
	}
	if !reconnectableRoomError(err) {
		return err
	}
	room.setConnected(false)
	room.wakeDormant()
	return err
}

func reconnectableRoomError(err error) bool {
	if errors.Is(err, errCopilotRoomClosed) || errors.Is(err, localroom.ErrNotEnrolled) || errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrManagedOwned) {
		return false
	}
	if errors.Is(err, errRoomResponseTooLarge) || errors.Is(err, errRoomResponseInvalid) {
		return false
	}
	var apiError *roomAPIError
	if !errors.As(err, &apiError) {
		return true
	}
	return apiError.status == http.StatusUnauthorized || apiError.status == http.StatusServiceUnavailable
}

func (room *copilotRoom) setConnected(value bool) {
	room.mu.Lock()
	if !value || !room.closed {
		room.connected = value
	}
	room.mu.Unlock()
}

func (room *copilotRoom) isConnected() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.connected
}

func (room *copilotRoom) isClosed() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.closed
}

func roomRequest(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, headers map[string]string, target any) error {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	request.Header.Set(connectorchat.IntentHeader, connectorchat.IntentOf(ctx))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return &roomTransportError{cause: err}
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumRoomBody+1))
	if err != nil {
		return &roomTransportError{cause: err}
	}
	if len(data) > maximumRoomBody {
		return errRoomResponseTooLarge
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		return &roomAPIError{status: response.StatusCode, code: envelope.Error.Code}
	}
	if target == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("%w: %v", errRoomResponseInvalid, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("%w: trailing data", errRoomResponseInvalid)
	}
	return nil
}

type historyInput = connectorchat.HistoryRequest
type sendInput = connectorchat.SendRequest

type claimedDelivery struct {
	Input     connectorchat.DeliveryInput
	Session   uint64
	Prompt    string
	StartKey  string
	Start     connectorchat.StartInputRequest
	Attempts  int
	Transport connectorchat.InputTransport
}

type copilotInputTransport struct {
	room    *copilotRoom
	session roomSession
}

func (transport *copilotInputTransport) request(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	if transport.session.generation != transport.room.currentSession().generation {
		return errors.New("originating Copilot logical session retired; input must not be repeated")
	}
	return roomRequest(ctx, transport.session.client, method, path, body, transport.session.handle, headers, target)
}
func (transport *copilotInputTransport) StartInput(ctx context.Context, key string, input connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	var result connectorchat.StartedInput
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	err = transport.request(ctx, http.MethodPost, "/v1/session/delivery-inputs:start", body, map[string]string{"Idempotency-Key": key}, &result)
	return result, err
}
func (transport *copilotInputTransport) InputMessages(ctx context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	var result connectorchat.InputMessagePage
	err := transport.request(ctx, http.MethodGet, "/v1/delivery-inputs/"+url.PathEscape(id)+"/messages?after_index="+strconv.FormatInt(after, 10)+"&limit="+strconv.Itoa(limit), nil, nil, &result)
	return result, err
}
func (transport *copilotInputTransport) FinishInput(ctx context.Context, id string, input connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	var result connectorchat.FinishedInput
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	err = transport.request(ctx, http.MethodPost, "/v1/delivery-inputs/"+url.PathEscape(id)+":finish", body, nil, &result)
	return result, err
}

// claimDelivery retains its key and originating transport across lost start
// and page replies. It never reattaches to recover native invocation permission.
func (room *copilotRoom) claimDelivery(ctx context.Context, claimed *claimedDelivery) (bool, error) {
	if claimed.Input.ID == "" {
		if claimed.Start.Kind == "" {
			var pending struct {
				Deliveries []connectorchat.DeliveryDocument `json:"deliveries"`
			}
			session := room.currentSession()
			if session.generation != claimed.Session {
				return false, errors.New("originating Copilot logical session retired; input must not be repeated")
			}
			if err := roomRequest(ctx, session.client, http.MethodGet, "/v1/deliveries?recipient_member_id="+url.QueryEscape(room.Attachment().MemberID)+"&state=pending&limit=100", nil, session.handle, nil, &pending); err != nil {
				return false, err
			}
			if len(pending.Deliveries) == 0 {
				return false, nil
			}
			candidate := pending.Deliveries[0]
			claimed.Start = connectorchat.StartInputRequest{Kind: "live", DeliveryID: candidate.ID, ExpectedRevision: candidate.Revision}
		}
		claimed.Attempts++
		started, err := claimed.Transport.StartInput(ctx, claimed.StartKey, claimed.Start)
		var rejection connectorchat.ResponseError
		if errors.As(err, &rejection) && claimed.Start.Kind == "live" && (rejection.APIErrorCode() == "input_not_ready" || rejection.APIErrorCode() == "revision_conflict" || rejection.APIErrorCode() == "delivery_already_started") {
			claimed.StartKey = "copilot-backlog-" + uuid.NewString()
			claimed.Start = connectorchat.StartInputRequest{Kind: "backlog"}
			claimed.Attempts = 1
			started, err = claimed.Transport.StartInput(ctx, claimed.StartKey, claimed.Start)
		}
		if err != nil {
			return false, err
		}
		if started.Input == nil {
			return false, nil
		}
		claimed.Input = *started.Input
		if claimed.Input.State == "finished" {
			return false, nil
		}
		if started.IdempotencyReplayed && claimed.Attempts == 1 {
			return false, errors.New("Copilot invocation ledger was lost; retire the logical session rather than repeat native input")
		}
	}
	if claimed.Input.State != "executing" {
		return false, errors.New("Copilot input is not executable")
	}
	if claimed.Prompt == "" {
		messages, err := connectorchat.ReadInputMessages(ctx, claimed.Transport, claimed.Input)
		if err != nil {
			return false, err
		}
		claimed.Prompt, err = connectorchat.RenderDeliveryInput(claimed.Input, messages)
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

type nativeDeliveryOutcome struct {
	state, code, summary, nativeMessageID string
}

func (room *copilotRoom) finishDelivery(ctx context.Context, claimed *claimedDelivery, outcome nativeDeliveryOutcome) error {
	if claimed == nil || claimed.Input.ID == "" {
		return errors.New("Copilot native input is not active")
	}
	proof := connectorchat.FinishInputRequest{ExpectedRevision: claimed.Input.Revision, Outcome: outcome.state}
	switch outcome.state {
	case "succeeded":
		proof.Boundary = "native_queue"
		proof.NativeCorrelation = &outcome.nativeMessageID
		if claimed.Input.Priority == "priority" {
			proof.PriorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: &connectorchat.Reason{Code: "priority_queue_only", Summary: "Copilot accepted the message in its native queue; receiver-context steering was not attempted."}}
		}
	case "failed", "deferred":
		proof.Boundary = "no_input_effect"
		proof.Reason = &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}
	default:
		proof.Boundary = "unknown"
		proof.Reason = &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}
	}
	result, err := claimed.Transport.FinishInput(ctx, claimed.Input.ID, proof)
	if err == nil && (result.Input.ID != claimed.Input.ID || result.Input.State != "finished" || result.Input.Receipt == nil) {
		return errors.New("Copilot native input completion acknowledgement is incomplete")
	}
	return err
}

func (room *copilotRoom) snapshot(ctx context.Context) (map[string]any, error) {
	return room.getObject(ctx, "/v1/snapshot")
}

func (room *copilotRoom) refreshAndAttachment(ctx context.Context) (attachment, error) {
	if err := room.refreshContext(ctx); err != nil {
		return attachment{}, err
	}
	return room.Attachment(), nil
}

func (room *copilotRoom) presentInstructions(ctx context.Context) (attachment, error) {
	if err := room.refreshContext(ctx); err != nil {
		return attachment{}, err
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	value := room.attachment
	value.ChannelIDs = append([]string(nil), value.ChannelIDs...)
	value.Instructions = append([]instruction(nil), value.Instructions...)
	if err := checkBridgeResponseSize(modelAttachment(value)); err != nil {
		return attachment{}, err
	}
	room.pendingInstructions = nil
	return value, nil
}

func (room *copilotRoom) history(ctx context.Context, input historyInput, inbox bool) (map[string]any, error) {
	if input.AfterSequence != nil && input.AtOrBeforeSequence != nil {
		return nil, errors.New("after_sequence and at_or_before_sequence are mutually exclusive")
	}
	if input.AfterSequence != nil && *input.AfterSequence < 0 || input.AtOrBeforeSequence != nil && *input.AtOrBeforeSequence < 0 {
		return nil, errors.New("message sequence cannot be negative")
	}
	if input.Limit < 0 || input.Limit > 100 {
		return nil, errors.New("limit must be between 1 and 100 when set")
	}
	query := url.Values{}
	if input.AfterSequence != nil {
		query.Set("after_sequence", strconv.FormatInt(*input.AfterSequence, 10))
	} else if input.AtOrBeforeSequence != nil {
		query.Set("at_or_before_sequence", strconv.FormatInt(*input.AtOrBeforeSequence, 10))
	} else {
		snapshot, err := room.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		watermark, ok := interfaceInt64(snapshot["through_sequence"])
		if !ok {
			return nil, errors.New("Teamup snapshot omitted its durable watermark")
		}
		query.Set("at_or_before_sequence", strconv.FormatInt(watermark, 10))
	}
	if input.Limit != 0 {
		query.Set("limit", strconv.Itoa(input.Limit))
	}
	for name, value := range map[string]string{"channel_id": input.ChannelID, "sender_member_id": input.SenderMemberID, "recipient_member_id": input.RecipientMemberID, "reply_to_message_id": input.ReplyToMessageID, "priority": input.Priority} {
		if value != "" {
			query.Set(name, value)
		}
	}
	path := "/v1/messages"
	if inbox {
		path = "/v1/members/" + url.PathEscape(room.Attachment().MemberID) + "/inbox"
	}
	return room.getObject(ctx, path+"?"+query.Encode())
}

func (room *copilotRoom) send(ctx context.Context, input sendInput) (map[string]any, error) {
	if input.IdempotencyKey == "" || input.ChannelID == "" || len(input.RecipientMemberIDs) == 0 || input.Text == "" {
		return nil, errors.New("idempotency_key, channel_id, recipient_member_ids, and text are required")
	}
	if !validIdempotencyKey(input.IdempotencyKey) {
		return nil, errors.New("invalid idempotency_key")
	}
	if input.Format == "" {
		input.Format = "text/plain"
	}
	if input.Format != "text/plain" && input.Format != "text/markdown" {
		return nil, errors.New("format must be text/plain or text/markdown")
	}
	if input.Priority == "" {
		input.Priority = "normal"
	}
	if input.Priority != "normal" && input.Priority != "priority" {
		return nil, errors.New("priority must be normal or priority")
	}
	request := map[string]any{"channel_id": input.ChannelID, "recipient_member_ids": input.RecipientMemberIDs, "priority": input.Priority, "content": map[string]string{"format": input.Format, "text": input.Text}}
	if input.ReplyToMessageID != "" {
		request["reply_to_message_id"] = input.ReplyToMessageID
	}
	budget, err := room.sendWaitBudget(ctx)
	if err != nil {
		return nil, err
	}
	sendCtx, cancel := context.WithTimeout(ctx, time.Duration(budget)*time.Millisecond+roomRequestTimeout)
	defer cancel()
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	err = room.request(sendCtx, http.MethodPost, "/v1/messages", body, map[string]string{"Idempotency-Key": input.IdempotencyKey}, &response)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("Teamup API returned an empty message response")
	}
	response["idempotency_key"] = input.IdempotencyKey
	return response, nil
}

// sendWaitBudget reads routing configuration without presenting or consuming
// the pending instructions meant for the actual tool result.
func (room *copilotRoom) sendWaitBudget(ctx context.Context) (int64, error) {
	snapshot, err := room.snapshot(ctx)
	if err != nil {
		return 0, err
	}
	budget, ok := interfaceInt64(snapshot["send_wait_timeout_ms"])
	if !ok || budget <= 0 || budget > int64((time.Duration(1<<63-1)-roomRequestTimeout)/time.Millisecond) {
		return 0, errors.New("invalid room send wait timeout")
	}
	return budget, nil
}

func (room *copilotRoom) acknowledge(ctx context.Context, through int64) (map[string]any, error) {
	if through < 0 {
		return nil, errors.New("through_sequence cannot be negative")
	}
	body, _ := json.Marshal(map[string]int64{"through_sequence": through})
	var response map[string]any
	err := room.request(ctx, http.MethodPut, "/v1/members/"+url.PathEscape(room.Attachment().MemberID)+"/inbox-cursor", body, nil, &response)
	return response, err
}

func (room *copilotRoom) getObject(ctx context.Context, path string) (map[string]any, error) {
	var response map[string]any
	if err := room.request(ctx, http.MethodGet, path, nil, nil, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func validIdempotencyKey(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || strings.ContainsRune("._~-", char) {
			continue
		}
		return false
	}
	return true
}

func interfaceInt64(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(string(number), 10, 64)
	return parsed, err == nil && parsed >= 0
}

type serverEvent struct{ id, kind, data string }

func (room *copilotRoom) events(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	for ctx.Err() == nil {
		session := room.currentSession()
		err := room.watchEvents(ctx, session)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !room.isClosed() {
			room.setConnected(false)
			room.wakeDormant()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (room *copilotRoom) watchEvents(ctx context.Context, session roomSession) error {
	room.mu.RLock()
	cursor := room.eventCursor
	room.mu.RUnlock()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://teamup.local/v1/events?after_sequence="+strconv.FormatInt(cursor, 10), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+session.handle)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set(connectorchat.IntentHeader, connectorchat.IntentPassive)
	response, err := session.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return &roomAPIError{status: response.StatusCode}
	}
	if strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0] != "text/event-stream" {
		return errors.New("unexpected Teamup event content type")
	}
	room.setConnected(true)
	return readServerEvents(response.Body, func(event serverEvent) error { return room.observeEvent(ctx, event) })
}

func readServerEvents(reader io.Reader, observe func(serverEvent) error) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maximumSSELine)
	var event serverEvent
	dispatch := func() error {
		if event.kind == "" && event.data == "" && event.id == "" {
			return nil
		}
		value := event
		event = serverEvent{}
		return observe(value)
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			continue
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
			event.id = value
		case "event":
			event.kind = value
		case "data":
			if event.data != "" {
				event.data += "\n"
			}
			event.data += value
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := dispatch(); err != nil {
		return err
	}
	return io.EOF
}

func (room *copilotRoom) observeEvent(ctx context.Context, event serverEvent) error {
	var cursor int64
	if event.id != "" && (event.kind == "durable.event" || event.kind == "durable.cursor") {
		parsed, err := strconv.ParseInt(event.id, 10, 64)
		if err != nil || parsed < 0 || strconv.FormatInt(parsed, 10) != event.id {
			return errors.New("invalid Teamup event cursor")
		}
		cursor = parsed
	}
	if event.kind == "durable.event" {
		var durable struct {
			EventType string `json:"event_type"`
		}
		if err := json.Unmarshal([]byte(event.data), &durable); err != nil {
			return err
		}
		if strings.HasPrefix(durable.EventType, "channel.") {
			if err := room.refreshContextAttached(ctx); err != nil {
				return err
			}
		}
	}
	if cursor > 0 {
		room.mu.Lock()
		if cursor > room.eventCursor {
			room.eventCursor = cursor
		}
		room.mu.Unlock()
	}
	return nil
}

func (room *copilotRoom) refreshContext(ctx context.Context) error {
	return room.refreshContextWith(ctx, room.request)
}

func (room *copilotRoom) refreshContextAttached(ctx context.Context) error {
	return room.refreshContextWith(ctx, room.requestAttached)
}

func (room *copilotRoom) refreshContextWith(ctx context.Context, request func(context.Context, string, string, []byte, map[string]string, any) error) error {
	var snapshot contextSnapshot
	if err := request(ctx, http.MethodGet, "/v1/snapshot", nil, nil, &snapshot); err != nil {
		return err
	}
	current := room.Attachment()
	channels, instructions := assignedContext(snapshot, current.MemberID)
	room.mu.Lock()
	room.recordInstructionChangesLocked(instructions)
	room.attachment.ChannelIDs, room.attachment.Instructions = channels, instructions
	room.mu.Unlock()
	return nil
}

func (room *copilotRoom) recordInstructionChangesLocked(current []instruction) {
	previous := make(map[string]instruction, len(room.attachment.Instructions))
	currentChannels := make(map[string]bool, len(current))
	for _, value := range room.attachment.Instructions {
		previous[value.ChannelID] = value
	}
	for _, value := range current {
		currentChannels[value.ChannelID] = true
		if old, ok := previous[value.ChannelID]; !ok || old.Revision != value.Revision {
			room.instructionsChanged = true
			room.queueInstructionLocked(value)
		}
	}
	for _, value := range room.attachment.Instructions {
		if !currentChannels[value.ChannelID] {
			room.instructionsChanged = true
			room.queueInstructionLocked(instruction{ChannelID: value.ChannelID, Removed: true})
		}
	}
}

// Only current settings matter; coalesce unread changes for each channel.
func (room *copilotRoom) queueInstructionLocked(value instruction) {
	for index, pending := range room.pendingInstructions {
		if pending.ChannelID == value.ChannelID {
			room.pendingInstructions[index] = value
			return
		}
	}
	room.pendingInstructions = append(room.pendingInstructions, value)
}

func (room *copilotRoom) takeInstructionUpdate() bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	changed := room.instructionsChanged
	room.instructionsChanged = false
	return changed
}
