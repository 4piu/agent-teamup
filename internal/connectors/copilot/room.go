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

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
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
	MemberID      string        `json:"member_id"`
	NativeSubject string        `json:"native_subject"`
	ChannelIDs    []string      `json:"channel_ids"`
	Instructions  []instruction `json:"instructions"`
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
	cancel              context.CancelFunc
	group               sync.WaitGroup
	reconnectMu         sync.Mutex
	nextRetry           time.Time
	retryDelay          time.Duration
	connected           bool
	eventCursor         int64
	cursorSet           bool
	instructionsChanged bool
	status              nativeStatus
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
		ID string `json:"id"`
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

func newCopilotRoom(parent context.Context, projectRoot, subject, expectedRoomID string) (*copilotRoom, error) {
	roomCtx, cancel := context.WithCancel(parent)
	room := &copilotRoom{
		subject: subject, cancel: cancel,
		status: nativeStatus{availability: "unknown", workState: "unknown", observedAt: time.Now().UTC()},
	}
	// The extension-owned hello selects both values. Neither is accepted from a
	// model tool argument. Project discovery is anchored to that bound root.
	room.projectRoot = projectRoot
	room.expectedRoomID = expectedRoomID
	if err := room.establish(parent, 0, false); err != nil {
		cancel()
		return nil, err
	}
	room.group.Add(2)
	go func() {
		defer room.group.Done()
		room.heartbeat(roomCtx)
	}()
	go func() {
		defer room.group.Done()
		room.events(roomCtx)
	}()
	return room, nil
}

func bootstrapCopilotSession(parent context.Context, projectRoot, subject, expectedRoomID string) (*http.Client, bootstrapResponse, error) {
	if err := verifyCopilotRoomIntent(parent, projectRoot, expectedRoomID); err != nil {
		return nil, bootstrapResponse{}, err
	}
	ensureCtx, cancelEnsure := context.WithTimeout(parent, roomRequestTimeout)
	status, err := runtimecore.Ensure(ensureCtx, projectRoot)
	cancelEnsure()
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
	body, _ := json.Marshal(map[string]string{
		"adapter_id": AdapterID, "adapter_version": AdapterVersion,
		"subject_namespace": SubjectNamespace, "subject_value": subject,
		"display_name": "Copilot worker",
		"description":  "GitHub Copilot CLI BYOC conversation",
	})
	var response bootstrapResponse
	requestCtx, cancelRequest := context.WithTimeout(parent, roomRequestTimeout)
	err = roomRequest(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, "", nil, &response)
	cancelRequest()
	if err != nil {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, errors.New("incomplete Teamup agent bootstrap response")
	}
	return client, response, nil
}

func verifyCopilotRoomIntent(ctx context.Context, projectRoot, expectedRoomID string) error {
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
	room.reconnectMu.Lock()
	defer room.reconnectMu.Unlock()
	current := room.currentSession()
	if current.generation != observedGeneration {
		return nil
	}
	if throttle && time.Now().Before(room.nextRetry) {
		return errors.New("Teamup reattachment is waiting for its bounded retry delay")
	}
	client, response, err := bootstrapCopilotSession(ctx, room.projectRoot, room.subject, room.expectedRoomID)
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
			closeCtx, cancel := context.WithTimeout(context.Background(), roomRequestTimeout)
			_ = roomRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil, nil)
			cancel()
			client.CloseIdleConnections()
		}
		room.noteReconnectFailure()
		return err
	}
	room.mu.Lock()
	if room.attachment.MemberID != "" && room.attachment.MemberID != response.Member.ID {
		room.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.Background(), roomRequestTimeout)
		_ = roomRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil, nil)
		cancel()
		client.CloseIdleConnections()
		room.noteReconnectFailure()
		return errors.New("Teamup reattachment returned a different member for the pinned Copilot session")
	}
	oldClient := room.session.client
	channels, instructions := assignedContext(snapshot, response.Member.ID)
	if len(channels) == 0 && len(response.ChannelIDs) > 0 {
		channels = append([]string(nil), response.ChannelIDs...)
		instructions = append([]instruction(nil), response.Instructions...)
	}
	if room.attachment.MemberID != "" {
		room.recordInstructionChangesLocked(instructions)
	}
	room.attachment = attachment{MemberID: response.Member.ID, NativeSubject: room.subject, ChannelIDs: channels, Instructions: instructions}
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
	availability := map[string]any{
		"state": status.availability, "evidence_at": status.observedAt.UTC().Format(time.RFC3339Nano),
	}
	if status.reasonCode != "" {
		availability["reason_code"] = status.reasonCode
	}
	if status.summary != "" {
		availability["summary"] = status.summary
	}
	body, _ := json.Marshal(map[string]any{
		"methods": []map[string]any{{
			"method_id": EnqueueMethodID, "contract_version": 1,
			"display_label": "Enqueue message", "maximum_arguments_bytes": 2,
			"arguments_schema": map[string]any{"type": "object", "additionalProperties": false},
			"result_schema": map[string]any{
				"type": "object", "required": []string{"native_message_id"},
				"properties": map[string]any{
					"native_message_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
				},
				"additionalProperties": false,
			},
			"success_boundary": EnqueueSuccessBoundary,
		}},
		"availability": availability,
		"work_state":   status.workState,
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
	room.cancel()
	done := make(chan struct{})
	go func() { room.group.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	session := room.currentSession()
	if session.client == nil {
		return nil
	}
	err := roomRequest(ctx, session.client, http.MethodDelete, "/v1/session", nil, session.handle, nil, nil)
	session.client.CloseIdleConnections()
	return err
}

func (room *copilotRoom) request(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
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
	if reconnectErr := room.establish(ctx, session.generation, true); reconnectErr != nil {
		return errors.New("Teamup API transport failed and reattachment did not succeed")
	}
	replacement := room.currentSession()
	if replacement.generation == session.generation {
		return err
	}
	err = roomRequest(ctx, replacement.client, method, path, body, replacement.handle, headers, target)
	room.setConnected(err == nil || !reconnectableRoomError(err))
	return err
}

// requestAttached never starts or reattaches a server. Background liveness and
// event work use it so an intentional server shutdown remains stopped until a
// foreground tool request explicitly needs the room again.
func (room *copilotRoom) requestAttached(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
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
	return err
}

func reconnectableRoomError(err error) bool {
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
	room.connected = value
	room.mu.Unlock()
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

type historyInput struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty"`
	Limit              int    `json:"limit,omitempty"`
	ChannelID          string `json:"channel_id,omitempty"`
	SenderMemberID     string `json:"sender_member_id,omitempty"`
	RecipientMemberID  string `json:"recipient_member_id,omitempty"`
	ReplyToMessageID   string `json:"reply_to_message_id,omitempty"`
	Importance         string `json:"importance,omitempty"`
}

type sendInput struct {
	IdempotencyKey     string             `json:"idempotency_key"`
	ChannelID          string             `json:"channel_id"`
	RecipientMemberIDs []string           `json:"recipient_member_ids"`
	Text               string             `json:"text"`
	Format             string             `json:"format,omitempty"`
	Importance         string             `json:"importance,omitempty"`
	ReplyToMessageID   string             `json:"reply_to_message_id,omitempty"`
	CorrelationID      string             `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool               `json:"allow_offline_agent,omitempty"`
	Delivery           *deliverySelection `json:"delivery,omitempty"`
}

type deliverySelection struct {
	MethodID        string         `json:"method_id"`
	ContractVersion int64          `json:"contract_version"`
	Arguments       map[string]any `json:"arguments"`
}

type deliveryDocument struct {
	ID              string          `json:"id"`
	MethodID        string          `json:"method_id"`
	ContractVersion int64           `json:"contract_version"`
	Arguments       json.RawMessage `json:"arguments"`
	State           string          `json:"state"`
	Revision        int64           `json:"revision"`
}

type deliveryMessage struct {
	ID             string   `json:"id"`
	SenderMemberID string   `json:"sender_member_id"`
	ChannelID      string   `json:"channel_id"`
	Importance     string   `json:"importance"`
	RecipientIDs   []string `json:"recipient_member_ids"`
	Content        struct {
		Format string `json:"format"`
		Text   string `json:"text"`
	} `json:"content"`
}

type claimedDelivery struct {
	Delivery deliveryDocument
	Message  deliveryMessage
	Session  uint64
	Prompt   string
}

func (room *copilotRoom) claimDelivery(ctx context.Context) (*claimedDelivery, error) {
	memberID := room.Attachment().MemberID
	path := "/v1/deliveries?recipient_member_id=" + url.QueryEscape(memberID) + "&state=pending&limit=1"
	var page struct {
		Deliveries []deliveryDocument `json:"deliveries"`
	}
	if err := room.requestAttached(ctx, http.MethodGet, path, nil, nil, &page); err != nil {
		return nil, err
	}
	if len(page.Deliveries) == 0 {
		return nil, nil
	}
	candidate := page.Deliveries[0]
	body, _ := json.Marshal(map[string]any{"expected_revision": candidate.Revision})
	var started struct {
		Disposition string           `json:"disposition"`
		Delivery    deliveryDocument `json:"delivery"`
		Message     deliveryMessage  `json:"message"`
	}
	uncertain := &claimedDelivery{
		Delivery: candidate, Session: room.currentSession().generation,
	}
	uncertain.Delivery.Revision++
	uncertain.Delivery.State = "executing"
	if err := room.requestAttached(ctx, http.MethodPost, "/v1/deliveries/"+url.PathEscape(candidate.ID)+":start", body, nil, &started); err != nil {
		var apiError *roomAPIError
		if errors.As(err, &apiError) {
			return nil, err
		}
		// Any malformed, oversized, cancelled, or transport-lost success
		// response may follow a committed executing transition. Native send has
		// not begun, so retain enough state to terminalize it as definite no effect.
		return uncertain, err
	}
	if started.Disposition != "execute" {
		return nil, nil
	}
	claimed := &claimedDelivery{Delivery: started.Delivery, Message: started.Message, Session: room.currentSession().generation}
	if started.Delivery.MethodID != EnqueueMethodID || started.Delivery.ContractVersion != 1 || !emptyObject(started.Delivery.Arguments) {
		return claimed, errors.New("invalid Copilot enqueue delivery contract")
	}
	prompt, err := renderEnqueueMessage(started.Message)
	if err != nil {
		return claimed, err
	}
	claimed.Prompt = prompt
	return claimed, nil
}

func emptyObject(raw json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil || len(value) != 0 {
		return false
	}
	var trailing any
	return decoder.Decode(&trailing) == io.EOF
}

func renderEnqueueMessage(message deliveryMessage) (string, error) {
	if message.ID == "" || message.SenderMemberID == "" || message.ChannelID == "" || message.Content.Text == "" {
		return "", errors.New("incomplete Teamup delivery message")
	}
	if message.Content.Format != "text/plain" && message.Content.Format != "text/markdown" {
		return "", errors.New("unsupported Teamup delivery message format")
	}
	return fmt.Sprintf("[Teamup message %s]\nChannel: %s\nFrom: %s\nImportance: %s\n\n%s\n\nDelivery through Teamup does not itself require an acknowledgement or reply. If the message requests a response, or you have substantive results, questions, or blockers to report, use Teamup tools to reply to the sender or message other explicit recipients.",
		message.ID, message.ChannelID, message.SenderMemberID, message.Importance, message.Content.Text), nil
}

type nativeDeliveryOutcome struct {
	state, code, summary, nativeMessageID string
}

func (room *copilotRoom) finishDelivery(ctx context.Context, claimed *claimedDelivery, outcome nativeDeliveryOutcome) error {
	if claimed == nil {
		return errors.New("Copilot delivery is not active")
	}
	finish := map[string]any{
		"expected_revision": claimed.Delivery.Revision, "outcome": outcome.state,
		"code": outcome.code, "summary": outcome.summary,
	}
	if outcome.nativeMessageID != "" {
		finish["result"] = map[string]any{"native_message_id": outcome.nativeMessageID}
	}
	body, _ := json.Marshal(finish)
	return room.requestAttached(ctx, http.MethodPost, "/v1/deliveries/"+url.PathEscape(claimed.Delivery.ID)+":finish", body, nil, nil)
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
	for name, value := range map[string]string{"channel_id": input.ChannelID, "sender_member_id": input.SenderMemberID, "recipient_member_id": input.RecipientMemberID, "reply_to_message_id": input.ReplyToMessageID, "importance": input.Importance} {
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
	if input.Importance == "" {
		input.Importance = "normal"
	}
	request := map[string]any{"channel_id": input.ChannelID, "recipient_member_ids": input.RecipientMemberIDs, "importance": input.Importance, "content": map[string]string{"format": input.Format, "text": input.Text}}
	if input.ReplyToMessageID != "" {
		request["reply_to_message_id"] = input.ReplyToMessageID
	}
	if input.CorrelationID != "" {
		request["correlation_id"] = input.CorrelationID
	}
	if input.AllowOfflineAgent {
		request["offline_agent_behavior"] = "inbox_only"
	}
	if input.Delivery != nil {
		if input.Delivery.MethodID == "" || input.Delivery.ContractVersion < 1 {
			return nil, errors.New("delivery method_id and a positive contract_version are required")
		}
		if input.Delivery.Arguments == nil {
			input.Delivery.Arguments = map[string]any{}
		}
		request["agent_delivery"] = input.Delivery
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	err = room.request(ctx, http.MethodPost, "/v1/messages", body, map[string]string{"Idempotency-Key": input.IdempotencyKey}, &response)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("Teamup API returned an empty message response")
	}
	response["idempotency_key"] = input.IdempotencyKey
	return response, nil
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
	for ctx.Err() == nil {
		session := room.currentSession()
		err := room.watchEvents(ctx, session)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			room.setConnected(false)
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
		}
	}
	for _, value := range room.attachment.Instructions {
		if !currentChannels[value.ChannelID] {
			room.instructionsChanged = true
		}
	}
}

func (room *copilotRoom) takeInstructionUpdate() bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	changed := room.instructionsChanged
	room.instructionsChanged = false
	return changed
}
