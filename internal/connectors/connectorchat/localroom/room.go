// Package localroom implements the provider-neutral project-local Teamup room
// session used by harness connectors. Native identity and delivery effects stay
// in adapter packages.
package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

type Room struct {
	mu                  sync.RWMutex
	attachment          connectorchat.Attachment
	session             session
	options             Options
	cancel              context.CancelFunc
	group               sync.WaitGroup
	reconnectMu         sync.Mutex
	nextRetry           time.Time
	retryDelay          time.Duration
	connected           bool
	eventCursor         int64
	cursorSet           bool
	pendingInstructions []connectorchat.Instruction
	status              AgentStatus
	sendWait            time.Duration
	// closed is permanent: once set by Close, no request reattaches and no
	// late bootstrap may commit a session.
	closed bool
}

var errClosed = errors.New("Teamup room is closed")

type session struct {
	client     *http.Client
	handle     string
	generation uint64
}

func New(parent context.Context, options Options) (*Room, error) {
	if parent == nil {
		return nil, errors.New("local room context is required")
	}
	if err := options.normalize(); err != nil {
		return nil, err
	}
	roomCtx, cancel := context.WithCancel(parent)
	room := &Room{options: options, cancel: cancel, status: options.InitialStatus, sendWait: defaultSendWait}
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

func (room *Room) establish(ctx context.Context, observedGeneration uint64, throttle bool) error {
	room.reconnectMu.Lock()
	defer room.reconnectMu.Unlock()
	if room.isClosed() {
		return errClosed
	}
	current := room.currentSession()
	if current.generation != observedGeneration {
		return nil
	}
	if throttle && time.Now().Before(room.nextRetry) {
		return errors.New("Teamup reattachment is waiting for its bounded retry delay")
	}

	client, response, err := room.bootstrap(ctx)
	if err == nil {
		statusCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
		err = request(statusCtx, client, http.MethodPut, "/v1/session/agent-status", room.statusBody(), response.SessionHandle, nil, nil)
		cancel()
	}
	var snapshot connectorchat.ContextSnapshot
	if err == nil {
		snapshotCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
		err = request(snapshotCtx, client, http.MethodGet, "/v1/snapshot", nil, response.SessionHandle, nil, &snapshot)
		cancel()
	}
	if err != nil {
		if client != nil {
			_ = room.closeSession(client, response.SessionHandle)
		}
		room.noteReconnectFailure()
		return err
	}

	return room.commitSession(client, response, snapshot, current)
}

// commitSession installs a newly bootstrapped session unless Close fenced the
// room while the bootstrap was in flight; then the late session is deleted.
func (room *Room) commitSession(client *http.Client, response connectorchat.BootstrapResponse, snapshot connectorchat.ContextSnapshot, current session) error {
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		if err := room.closeSession(client, response.SessionHandle); err != nil {
			// errClosed stays matchable, so the caller never reconnects.
			return errors.Join(errClosed, fmt.Errorf("delete late Teamup session: %w", err))
		}
		return errClosed
	}
	if room.attachment.MemberID != "" && room.attachment.MemberID != response.Member.ID {
		room.mu.Unlock()
		_ = room.closeSession(client, response.SessionHandle)
		room.noteReconnectFailure()
		return errors.New("Teamup reattachment returned a different member for the pinned native conversation")
	}
	oldClient := room.session.client
	channels, instructions := connectorchat.AssignedContext(snapshot, response.Member.ID)
	if len(channels) == 0 && len(response.ChannelIDs) > 0 {
		channels = append([]string(nil), response.ChannelIDs...)
		instructions = append([]connectorchat.Instruction(nil), response.Instructions...)
	}
	if room.attachment.MemberID == "" {
		room.pendingInstructions = append(room.pendingInstructions, instructions...)
	} else {
		room.recordInstructionChangesLocked(instructions)
	}
	room.attachment = connectorchat.Attachment{
		MemberID: response.Member.ID, NativeSubject: room.options.Subject,
		ChannelIDs: channels, Instructions: instructions,
	}
	if !room.cursorSet {
		room.eventCursor, room.cursorSet = snapshot.ThroughSequence, true
	}
	room.session = session{client: client, handle: response.SessionHandle, generation: current.generation + 1}
	room.connected = true
	if snapshot.SendWaitTimeoutMS > 0 {
		room.sendWait = time.Duration(snapshot.SendWaitTimeoutMS) * time.Millisecond
	}
	room.mu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}
	room.nextRetry = time.Time{}
	room.retryDelay = 0
	return nil
}

func (room *Room) bootstrap(parent context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
	if room.options.ExpectedRoomID != "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, connectorchat.BootstrapResponse{}, err
		}
		selected, err := project.Discover(parent, cwd)
		if err != nil {
			return nil, connectorchat.BootstrapResponse{}, err
		}
		if selected.Binding.ProjectID != room.options.ExpectedRoomID {
			return nil, connectorchat.BootstrapResponse{}, fmt.Errorf("connector is installed for Teamup room %s, but this directory belongs to room %s; reinstall the connector for this room", room.options.ExpectedRoomID, selected.Binding.ProjectID)
		}
	}
	ensureCtx, cancelEnsure := context.WithTimeout(parent, room.options.RequestTimeout)
	status, err := runtimecore.Ensure(ensureCtx, "")
	cancelEnsure()
	if err != nil {
		return nil, connectorchat.BootstrapResponse{}, err
	}
	if room.options.ExpectedRoomID != "" && status.ProjectID != room.options.ExpectedRoomID {
		return nil, connectorchat.BootstrapResponse{}, fmt.Errorf("connector is installed for Teamup room %s, but the discovered server is room %s; reinstall the connector for this room", room.options.ExpectedRoomID, status.ProjectID)
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localruntime.DialVerified(ctx, status.SocketPath)
		},
	}
	client := &http.Client{Transport: transport}
	body, err := connectorchat.BootstrapBodyWithManagedContext(room.options.Profile, room.options.Subject, room.options.ManagedContext)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, err
	}
	var response connectorchat.BootstrapResponse
	requestCtx, cancelRequest := context.WithTimeout(parent, room.options.RequestTimeout)
	serviceHandle := ""
	if room.options.ManagedContext != nil {
		serviceHandle = room.options.ManagedContext.SessionHandle
	}
	err = request(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, serviceHandle, nil, &response)
	cancelRequest()
	if err != nil {
		transport.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" {
		_ = room.closeSession(client, response.SessionHandle)
		return nil, connectorchat.BootstrapResponse{}, errors.New("incomplete Teamup agent bootstrap response")
	}
	return client, response, nil
}

func (room *Room) statusBody() []byte {
	room.mu.RLock()
	status := room.status
	room.mu.RUnlock()
	body, _ := json.Marshal(map[string]any{
		"status": status.Status, "reason": status.Reason, "observed_at": status.ObservedAt,
		"native_support": room.options.NativeSupport,
	})
	return body
}

// UpdateStatus records one structured harness observation and publishes it to
// the room. The observation is retained for heartbeats until a newer harness
// event replaces it; MCP process loss independently makes the member offline.
func (room *Room) UpdateStatus(ctx context.Context, status AgentStatus) error {
	if err := status.validate(); err != nil {
		return err
	}
	room.mu.Lock()
	room.status = status
	room.mu.Unlock()
	return room.do(ctx, http.MethodPut, "/v1/session/agent-status", room.statusBody(), nil, nil)
}

func (room *Room) Attachment() connectorchat.Attachment {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return cloneAttachment(room.attachment)
}

// SessionGeneration identifies this process's current logical attachment. It
// is not native identity and never permits an old native invocation to repeat.
func (room *Room) SessionGeneration() uint64 { return room.currentSession().generation }

func (room *Room) AcknowledgeInitialInstructions() connectorchat.Attachment {
	room.mu.Lock()
	defer room.mu.Unlock()
	value := cloneAttachment(room.attachment)
	room.pendingInstructions = nil
	return value
}

func cloneAttachment(source connectorchat.Attachment) connectorchat.Attachment {
	value := source
	value.ChannelIDs = append([]string(nil), value.ChannelIDs...)
	value.Instructions = append([]connectorchat.Instruction(nil), value.Instructions...)
	return value
}

func (room *Room) EnsureConnected(ctx context.Context) error {
	var project map[string]string
	return room.do(ctx, http.MethodGet, "/v1/project", nil, nil, &project)
}

func (room *Room) Connected() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.connected
}

func (room *Room) TakeInstructionUpdates() []connectorchat.Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	updates := append([]connectorchat.Instruction(nil), room.pendingInstructions...)
	room.pendingInstructions = nil
	return updates
}

func (room *Room) currentSession() session {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.session
}

func (room *Room) setConnected(value bool) {
	room.mu.Lock()
	room.connected = value
	room.mu.Unlock()
}

func (room *Room) recordInstructionChangesLocked(current []connectorchat.Instruction) {
	previous := make(map[string]connectorchat.Instruction, len(room.attachment.Instructions))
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

func (room *Room) noteReconnectFailure() {
	if room.retryDelay == 0 {
		room.retryDelay = defaultReconnectFloor
	} else {
		room.retryDelay *= 2
		if room.retryDelay > defaultReconnectCeiling {
			room.retryDelay = defaultReconnectCeiling
		}
	}
	room.nextRetry = time.Now().Add(room.retryDelay)
}

func (room *Room) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(room.options.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			requestCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
			err := room.do(requestCtx, http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
			if err == nil {
				err = room.do(requestCtx, http.MethodPut, "/v1/session/agent-status", room.statusBody(), nil, nil)
			}
			cancel()
			_ = err
		}
	}
}

func (room *Room) do(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	if room.isClosed() {
		return errClosed
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return errors.New("Teamup agent session is disconnected")
	}
	err := request(ctx, current.client, method, path, body, current.handle, headers, target)
	if err == nil {
		room.setConnected(true)
		return nil
	}
	if !reconnectable(err) {
		var apiFailure *apiError
		if errors.As(err, &apiFailure) {
			room.setConnected(true)
		}
		return err
	}
	if ctx.Err() != nil {
		return err
	}
	room.setConnected(false)
	if reconnectErr := room.establish(ctx, current.generation, true); reconnectErr != nil {
		return fmt.Errorf("%w; reattach failed: %v", err, reconnectErr)
	}
	replacement := room.currentSession()
	if replacement.generation == current.generation {
		return err
	}
	err = request(ctx, replacement.client, method, path, body, replacement.handle, headers, target)
	if err == nil || !reconnectable(err) {
		room.setConnected(true)
	} else {
		room.setConnected(false)
	}
	return err
}

// closeSession deletes a session under its own bounded context and reports
// whether the deletion failed; pre-existing failure paths may ignore it.
func (room *Room) closeSession(client *http.Client, handle string) error {
	if client == nil {
		return nil
	}
	var err error
	if handle != "" {
		closeCtx, cancel := context.WithTimeout(context.Background(), room.options.RequestTimeout)
		err = request(closeCtx, client, http.MethodDelete, "/v1/session", nil, handle, nil, nil)
		cancel()
	}
	client.CloseIdleConnections()
	return err
}

// Close fences the room permanently and snapshots its session atomically, so
// a bootstrap that committed first is deleted here and one that commits later
// deletes itself. Deletion uses its own bounded context, so it still runs when
// ctx has expired; only the background-loop drain is bounded by ctx.
func (room *Room) Close(ctx context.Context) error {
	room.mu.Lock()
	room.closed = true
	current := room.session
	room.mu.Unlock()
	if room.cancel != nil {
		room.cancel()
	}
	var deleteErr error
	if current.client != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), room.options.RequestTimeout)
		deleteErr = request(cleanupCtx, current.client, http.MethodDelete, "/v1/session", nil, current.handle, nil, nil)
		cancel()
		current.client.CloseIdleConnections()
		if deleteErr != nil {
			deleteErr = fmt.Errorf("delete Teamup session: %w", deleteErr)
		}
	}
	done := make(chan struct{})
	go func() {
		room.group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return deleteErr
	case <-ctx.Done():
		return errors.Join(deleteErr, fmt.Errorf("Teamup room loops did not stop: %w", ctx.Err()))
	}
}

func (room *Room) isClosed() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.closed
}
