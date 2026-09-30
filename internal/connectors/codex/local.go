package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

const (
	localRequestTimeout  = 10 * time.Second
	heartbeatInterval    = 20 * time.Second
	deliveryPollInterval = 250 * time.Millisecond
)

type localRoom struct {
	mu                  sync.RWMutex
	attachment          Attachment
	session             roomSession
	subject             string
	bootstrapProfile    connectorchat.Profile
	codexBinary         string
	cancel              context.CancelFunc
	group               sync.WaitGroup
	reconnectMu         sync.Mutex
	nextRetry           time.Time
	retryDelay          time.Duration
	connected           bool
	eventCursor         int64
	cursorSet           bool
	pendingInstructions []Instruction
	managedDriver       ManagedDriver
	expectedRoomID      string
}

type roomSession struct {
	client     *http.Client
	handle     string
	generation uint64
}

type localAPIError struct {
	status int
	code   string
}

func (failure *localAPIError) Error() string {
	return fmt.Sprintf("Teamup API returned HTTP %d (%s)", failure.status, failure.code)
}

func newLocalRoom(parent context.Context, subject, codexBinary, expectedRoomID string) (Room, error) {
	return newLocalRoomWithManagedDriverAndProfileAndRoom(parent, subject, codexBinary, nil, connectorchat.Profile{
		AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: "Codex BYOC conversation",
	}, expectedRoomID)
}

func newLocalRoomWithManagedDriverAndProfile(parent context.Context, subject, codexBinary string, driver ManagedDriver, profile connectorchat.Profile) (Room, error) {
	return newLocalRoomWithManagedDriverAndProfileAndRoom(parent, subject, codexBinary, driver, profile, "")
}

func newLocalRoomWithManagedDriverAndProfileAndRoom(parent context.Context, subject, codexBinary string, driver ManagedDriver, profile connectorchat.Profile, expectedRoomID string) (Room, error) {
	resolvedCodex, err := exec.LookPath(codexBinary)
	if err != nil {
		return nil, fmt.Errorf("locate Codex queue executable: %w", err)
	}
	roomCtx, cancel := context.WithCancel(parent)
	room := &localRoom{subject: subject, bootstrapProfile: profile, codexBinary: resolvedCodex, cancel: cancel, managedDriver: driver, expectedRoomID: expectedRoomID}
	if err := room.establish(parent, 0, false); err != nil {
		cancel()
		return nil, err
	}
	room.group.Add(3)
	go func() {
		defer room.group.Done()
		room.heartbeat(roomCtx)
	}()
	go func() {
		defer room.group.Done()
		room.deliveries(roomCtx)
	}()
	go func() {
		defer room.group.Done()
		room.events(roomCtx)
	}()
	return room, nil
}

func bootstrapLocalSession(parent context.Context, subject string, profile connectorchat.Profile, expectedRoomID string) (*http.Client, bootstrapResponse, error) {
	if err := verifyCodexRoomIntent(parent, expectedRoomID); err != nil {
		return nil, bootstrapResponse{}, err
	}
	ensureCtx, cancelEnsure := context.WithTimeout(parent, localRequestTimeout)
	status, err := runtimecore.Ensure(ensureCtx, "")
	cancelEnsure()
	if err != nil {
		return nil, bootstrapResponse{}, err
	}
	if expectedRoomID != "" && status.ProjectID != expectedRoomID {
		return nil, bootstrapResponse{}, fmt.Errorf("Codex connector is installed for Teamup room %s, but the discovered server is room %s; reinstall the connector for this room", expectedRoomID, status.ProjectID)
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localruntime.DialVerified(ctx, status.SocketPath)
		},
	}
	client := &http.Client{Transport: transport}
	body, err := connectorchat.BootstrapBody(profile, subject)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, err
	}
	var response bootstrapResponse
	requestCtx, cancelRequest := context.WithTimeout(parent, localRequestTimeout)
	err = localRequest(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, "", &response)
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

func verifyCodexRoomIntent(ctx context.Context, expectedRoomID string) error {
	if expectedRoomID == "" {
		return nil // Manager-owned connectors are bound by their manager.
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	selected, err := project.Discover(ctx, cwd)
	if err != nil {
		return err
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return fmt.Errorf("Codex connector is installed for Teamup room %s, but this directory belongs to room %s; reinstall the connector for this room", expectedRoomID, selected.Binding.ProjectID)
	}
	return nil
}

func (room *localRoom) establish(ctx context.Context, observedGeneration uint64, throttle bool) error {
	room.reconnectMu.Lock()
	defer room.reconnectMu.Unlock()
	current := room.currentSession()
	if current.generation != observedGeneration {
		return nil
	}
	if throttle && time.Now().Before(room.nextRetry) {
		return errors.New("Teamup reattachment is waiting for its bounded retry delay")
	}

	client, response, err := bootstrapLocalSession(ctx, room.subject, room.bootstrapProfile, room.expectedRoomID)
	if err == nil {
		statusCtx, cancelStatus := context.WithTimeout(ctx, localRequestTimeout)
		err = localRequest(statusCtx, client, http.MethodPut, "/v1/session/agent-status", room.agentStatusBody(), response.SessionHandle, nil)
		cancelStatus()
	}
	var snapshot contextSnapshot
	if err == nil {
		snapshotCtx, cancelSnapshot := context.WithTimeout(ctx, localRequestTimeout)
		err = localRequest(snapshotCtx, client, http.MethodGet, "/v1/snapshot", nil, response.SessionHandle, &snapshot)
		cancelSnapshot()
	}
	if err != nil {
		if client != nil {
			closeCtx, cancelClose := context.WithTimeout(context.Background(), localRequestTimeout)
			_ = localRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil)
			cancelClose()
			client.CloseIdleConnections()
		}
		room.noteReconnectFailure()
		return err
	}

	room.mu.Lock()
	if room.attachment.MemberID != "" && room.attachment.MemberID != response.Member.ID {
		room.mu.Unlock()
		closeCtx, cancelClose := context.WithTimeout(context.Background(), localRequestTimeout)
		_ = localRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil)
		cancelClose()
		client.CloseIdleConnections()
		room.noteReconnectFailure()
		return errors.New("Teamup reattachment returned a different member for the pinned Codex thread")
	}
	oldClient := room.session.client
	channels, instructions := connectorchat.AssignedContext(snapshot, response.Member.ID)
	if len(channels) == 0 && len(response.ChannelIDs) > 0 {
		channels = append([]string(nil), response.ChannelIDs...)
		instructions = append([]Instruction(nil), response.Instructions...)
	}
	if room.attachment.MemberID == "" {
		room.pendingInstructions = append(room.pendingInstructions, instructions...)
	} else {
		room.recordInstructionChangesLocked(instructions)
	}
	room.attachment = Attachment{
		MemberID: response.Member.ID, NativeSubject: room.subject,
		ChannelIDs: channels, Instructions: instructions,
	}
	if !room.cursorSet {
		room.eventCursor, room.cursorSet = snapshot.ThroughSequence, true
	}
	room.session = roomSession{client: client, handle: response.SessionHandle, generation: current.generation + 1}
	room.connected = true
	room.mu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}
	room.nextRetry = time.Time{}
	room.retryDelay = 0
	return nil
}

func (room *localRoom) Attachment() Attachment {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return cloneAttachment(room.attachment)
}

func (room *localRoom) attachmentAndAcknowledgeInstructions() Attachment {
	room.mu.Lock()
	defer room.mu.Unlock()
	value := cloneAttachment(room.attachment)
	room.pendingInstructions = nil
	return value
}

func cloneAttachment(source Attachment) Attachment {
	value := source
	value.ChannelIDs = append([]string(nil), value.ChannelIDs...)
	value.Instructions = append([]Instruction(nil), value.Instructions...)
	return value
}

func (room *localRoom) currentSession() roomSession {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.session
}

func (room *localRoom) ensureConnected(ctx context.Context) error {
	var project map[string]string
	return room.request(ctx, http.MethodGet, "/v1/project", nil, nil, &project)
}

func (room *localRoom) isConnected() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.connected
}

func (room *localRoom) setConnected(value bool) {
	room.mu.Lock()
	room.connected = value
	room.mu.Unlock()
}

func (room *localRoom) takeInstructionUpdates() []Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	updates := append([]Instruction(nil), room.pendingInstructions...)
	room.pendingInstructions = nil
	return updates
}

func (room *localRoom) recordInstructionChangesLocked(current []Instruction) {
	previous := make(map[string]Instruction, len(room.attachment.Instructions))
	currentChannels := make(map[string]bool, len(current))
	for _, instruction := range room.attachment.Instructions {
		previous[instruction.ChannelID] = instruction
	}
	for _, instruction := range current {
		currentChannels[instruction.ChannelID] = true
		if old, ok := previous[instruction.ChannelID]; !ok || old.Revision != instruction.Revision {
			room.pendingInstructions = append(room.pendingInstructions, instruction)
		}
	}
	for _, instruction := range room.attachment.Instructions {
		if !currentChannels[instruction.ChannelID] {
			instruction.Text, instruction.Removed = "", true
			room.pendingInstructions = append(room.pendingInstructions, instruction)
		}
	}
}

func (room *localRoom) noteReconnectFailure() {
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

func (room *localRoom) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			requestCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
			err := room.request(requestCtx, http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
			if err == nil {
				err = room.request(requestCtx, http.MethodPut, "/v1/session/agent-status", room.agentStatusBody(), nil, nil)
			}
			cancel()
			_ = err
		}
	}
}

func (room *localRoom) agentStatusBody() []byte {
	methods := []map[string]any{queueMethodAdvertisement()}
	if room.managedDriver != nil {
		methods = append(methods, steerMethodAdvertisement(), startTurnMethodAdvertisement())
	}
	body, _ := json.Marshal(map[string]any{
		"methods":      methods,
		"availability": map[string]any{"state": "available", "evidence_at": time.Now().UTC().Format(time.RFC3339Nano)},
		"work_state":   "unknown",
	})
	return body
}

func queueMethodAdvertisement() map[string]any {
	return map[string]any{
		"method_id": QueueMethodID, "contract_version": 1,
		"display_label": "Queue message", "maximum_arguments_bytes": 2,
		"arguments_schema": map[string]any{"type": "object", "additionalProperties": false},
		"result_schema": map[string]any{
			"type": "object", "required": []string{"queued_submission_id"},
			"properties":           map[string]any{"queued_submission_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 256}},
			"additionalProperties": false,
		},
		"success_boundary": QueueSuccessBoundary,
	}
}

func steerMethodAdvertisement() map[string]any {
	return map[string]any{
		"method_id": SteerMethodID, "contract_version": 1,
		"display_label": "Steer active turn", "maximum_arguments_bytes": 2,
		"arguments_schema": map[string]any{"type": "object", "additionalProperties": false},
		"result_schema": map[string]any{
			"type": "object", "required": []string{"native_thread_id", "active_turn_id"},
			"properties": map[string]any{
				"native_thread_id": map[string]any{"type": "string", "format": "uuid"},
				"active_turn_id":   map[string]any{"type": "string", "format": "uuid"},
			},
			"additionalProperties": false,
		},
		"success_boundary": SteerSuccessBoundary,
	}
}

func startTurnMethodAdvertisement() map[string]any {
	return map[string]any{
		"method_id": StartTurnMethodID, "contract_version": 1,
		"display_label": "Start new turn", "maximum_arguments_bytes": 2,
		"arguments_schema": map[string]any{"type": "object", "additionalProperties": false},
		"result_schema": map[string]any{
			"type": "object", "required": []string{"native_thread_id", "native_turn_id"},
			"properties": map[string]any{
				"native_thread_id": map[string]any{"type": "string", "format": "uuid"},
				"native_turn_id":   map[string]any{"type": "string", "format": "uuid"},
			},
			"additionalProperties": false,
		},
		"success_boundary": StartTurnSuccessBoundary,
	}
}

func (room *localRoom) deliveryMethodIDs() []string {
	methods := []string{QueueMethodID}
	if room.managedDriver != nil {
		methods = append(methods, SteerMethodID, StartTurnMethodID)
	}
	return methods
}

func (room *localRoom) Close(ctx context.Context) error {
	room.cancel()
	done := make(chan struct{})
	go func() {
		room.group.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	session := room.currentSession()
	if session.client == nil {
		return nil
	}
	err := localRequest(ctx, session.client, http.MethodDelete, "/v1/session", nil, session.handle, nil)
	session.client.CloseIdleConnections()
	return err
}

func (room *localRoom) request(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	session := room.currentSession()
	if session.client == nil || session.handle == "" {
		return errors.New("Teamup agent session is disconnected")
	}
	err := localRequestHeaders(ctx, session.client, method, path, body, session.handle, headers, target)
	if err == nil {
		room.setConnected(true)
		return nil
	}
	if !reconnectableLocalError(err) {
		var apiError *localAPIError
		if errors.As(err, &apiError) {
			room.setConnected(true)
		}
		return err
	}
	if ctx.Err() != nil {
		return err
	}
	room.setConnected(false)
	if reconnectErr := room.establish(ctx, session.generation, true); reconnectErr != nil {
		return fmt.Errorf("%w; reattach failed: %v", err, reconnectErr)
	}
	replacement := room.currentSession()
	if replacement.generation == session.generation {
		return err
	}
	err = localRequestHeaders(ctx, replacement.client, method, path, body, replacement.handle, headers, target)
	if err == nil || !reconnectableLocalError(err) {
		room.setConnected(true)
	} else {
		room.setConnected(false)
	}
	return err
}

func reconnectableLocalError(err error) bool {
	var apiError *localAPIError
	if !errors.As(err, &apiError) {
		return true
	}
	return apiError.status == http.StatusUnauthorized || apiError.status == http.StatusServiceUnavailable
}

func localRequest(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, target any) error {
	return localRequestHeaders(ctx, client, method, path, body, handle, nil, target)
}

func localRequestHeaders(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, headers map[string]string, target any) error {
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
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		return &localAPIError{status: response.StatusCode, code: envelope.Error.Code}
	}
	if target == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("Teamup API returned trailing JSON data")
	}
	return nil
}
