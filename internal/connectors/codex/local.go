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
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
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
	managedContext      *connectorchat.ManagedContext
	pinnedMember        *connectorchat.PinnedMember
	expectedRoomID      string
	inputOwner          connectorchat.InputOwner
	deliveryMu          sync.Mutex
	inputGeneration     uint64
	backlogObservation  string
	status              nativeActivity
	sendWaitTimeout     time.Duration
	inputKey            string
	inputStart          connectorchat.StartInputRequest
	inputTransport      connectorchat.InputTransport
	lastStatusRefresh   time.Time
	rollout             *rolloutObserver
	ctx                 context.Context
	closed              bool
	terminal            error
	fenced              chan struct{}
	cleanupTarget       roomSession
	cleanupDone         chan struct{}
	cleanupClaimed      bool
	cleanupResult       error
	drainOnce           sync.Once
	drainDone           chan struct{}
	// dormantWake starts the dormant loop after background contact is lost.
	dormantWake chan struct{}
	// dormantProbeInterval overrides the project setting, for tests.
	dormantProbeInterval time.Duration
	deferPush            bool // router preparation: attach without a native pump
	pushStarted          bool
	// Per-room dependency, populated before use. Tests can exercise bootstrap
	// races without replacing a process-global runtime discovery function.
	bootstrapSession func(context.Context) (*http.Client, bootstrapResponse, error)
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

func (failure *localAPIError) APIErrorCode() string { return failure.code }
func (failure *localAPIError) APIErrorStatus() int  { return failure.status }

func newLocalRoom(parent context.Context, subject, codexBinary, expectedRoomID string) (Room, error) {
	return newLocalRoomWithManagedDriverAndProfileAndRoom(parent, subject, codexBinary, nil, connectorchat.Profile{
		AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: "Codex BYOC conversation",
	}, expectedRoomID)
}

func codexBYOCProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: "Codex BYOC conversation"}
}

// Setup is request-bounded; the resulting room belongs to the router lifetime,
// not the request that prepared it. No native input can run before startPush.
func newPreparedRoom(setup, lifetime context.Context, subject, codexBinary, expectedRoomID string) (pushRoom, error) {
	resolved, err := exec.LookPath(codexBinary)
	if err != nil {
		return nil, fmt.Errorf("locate Codex queue executable: %w", err)
	}
	roomCtx, cancel := context.WithCancel(lifetime)
	room := &localRoom{ctx: roomCtx, cancel: cancel, subject: subject, bootstrapProfile: codexBYOCProfile(),
		codexBinary: resolved, expectedRoomID: expectedRoomID, fenced: make(chan struct{}), deferPush: true,
		pinnedMember: connectorchat.PinnedMemberFromContext(lifetime)}
	if err := room.initializeWithSetup(setup, roomCtx); err != nil {
		return nil, err
	}
	return room, nil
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
	room := &localRoom{subject: subject, bootstrapProfile: profile, codexBinary: resolvedCodex, cancel: cancel, ctx: roomCtx, fenced: make(chan struct{}), managedDriver: driver, expectedRoomID: expectedRoomID}
	if driver == nil {
		room.pinnedMember = connectorchat.PinnedMemberFromContext(parent)
	}
	if driver != nil {
		contextDriver, ok := driver.(interface {
			ManagedBootstrapContext(context.Context) (connectorchat.ManagedContext, error)
		})
		if !ok {
			cancel()
			return nil, errors.New("managed Codex bootstrap authority is unavailable")
		}
		value, err := contextDriver.ManagedBootstrapContext(parent)
		if err != nil {
			cancel()
			return nil, err
		}
		room.managedContext = &value
	}
	setup := roomCtx
	if driver != nil {
		// A managed worker's startup attachment is not a use.
		setup = connectorchat.Passive(roomCtx)
	}
	if err := room.initializeWithSetup(setup, roomCtx); err != nil {
		return nil, err
	}
	return room, nil
}

func (room *localRoom) initialize(roomCtx context.Context) error {
	return room.initializeWithSetup(roomCtx, roomCtx)
}

func (room *localRoom) initializeWithSetup(setup, roomCtx context.Context) error {
	if err := room.establish(setup, 0, false); err != nil {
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
		room.heartbeat(roomCtx)
	}()
	go func() {
		defer room.group.Done()
		room.events(roomCtx)
	}()
	go func() {
		defer room.group.Done()
		room.dormant(roomCtx)
	}()
	if !room.deferPush {
		return room.startPush()
	}
	return nil
}

// The same lock admits pump ownership and decides the permanent fence. A late
// start after Close can never add a worker or resurrect a native input owner.
func (room *localRoom) startPush() error {
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return room.closedErr()
	}
	if room.pushStarted {
		room.mu.Unlock()
		return nil
	}
	room.pushStarted = true
	room.group.Add(1)
	room.mu.Unlock()
	go func() { defer room.group.Done(); room.deliveries(room.ctx) }()
	return nil
}

// probeRuntime and ensureRuntime are the two discovery modes; tests replace
// them to observe the choice.
var (
	probeRuntime  = runtimecore.Probe
	ensureRuntime = runtimecore.Ensure
)

func bootstrapLocalSession(parent context.Context, subject string, profile connectorchat.Profile, expectedRoomID string, managed *connectorchat.ManagedContext, pin *connectorchat.PinnedMember) (*http.Client, bootstrapResponse, error) {
	if err := verifyCodexRoomIntent(parent, expectedRoomID); err != nil {
		return nil, bootstrapResponse{}, err
	}
	// A use may start the server; passive work only finds a running one.
	discoverCtx, cancelDiscover := context.WithTimeout(parent, localRequestTimeout)
	var status runtimecore.Status
	var err error
	if connectorchat.IsPassive(parent) {
		status, err = probeRuntime(discoverCtx, "")
	} else {
		status, err = ensureRuntime(discoverCtx, "")
	}
	cancelDiscover()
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
	body, err := connectorchat.BootstrapBodyWithAuthority(profile, subject, managed, pin)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, err
	}
	var response bootstrapResponse
	requestCtx, cancelRequest := context.WithTimeout(parent, localRequestTimeout)
	serviceHandle := ""
	if managed != nil {
		serviceHandle = managed.SessionHandle
	}
	err = localRequest(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, serviceHandle, &response)
	cancelRequest()
	if err != nil {
		transport.CloseIdleConnections()
		return nil, bootstrapResponse{}, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" || response.Member.AuthorityEpoch < 1 {
		// A known handle is ours to clean even if the response is malformed.
		cleanup := (&localRoom{}).closeSession(client, response.SessionHandle)
		return nil, bootstrapResponse{}, errors.Join(errors.New("incomplete Teamup agent bootstrap response"), cleanup)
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
	if room.deferPush {
		var cancelBudget context.CancelFunc
		ctx, cancelBudget = context.WithTimeout(ctx, codexSetupBudget)
		defer cancelBudget()
	}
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
			if room.deferPush {
				return bootstrapWithStoppingRetry(ctx, func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
					return bootstrapLocalSession(ctx, room.subject, room.bootstrapProfile, room.expectedRoomID, room.managedContext, pin)
				})
			}
			return bootstrapLocalSession(ctx, room.subject, room.bootstrapProfile, room.expectedRoomID, room.managedContext, pin)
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
		room.markFenced(cause) // still serialized by reconnectMu
		return room.closedErr()
	}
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

func (room *localRoom) commitSession(client *http.Client, response bootstrapResponse, snapshot contextSnapshot, current roomSession) error {
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return errors.Join(room.closedErr(), room.closeSession(client, response.SessionHandle))
	}
	if room.attachment.MemberID != "" && (room.attachment.MemberID != response.Member.ID || room.attachment.AuthorityEpoch != response.Member.AuthorityEpoch) {
		room.mu.Unlock()
		closeCtx, cancelClose := context.WithTimeout(context.Background(), localRequestTimeout)
		_ = localRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil)
		cancelClose()
		client.CloseIdleConnections()
		room.noteReconnectFailure()
		return errors.New("Teamup reattachment returned a different member for the pinned Codex thread")
	}
	if room.managedContext == nil {
		pin := connectorchat.PinnedMember{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch}
		if room.pinnedMember != nil && *room.pinnedMember != pin {
			room.mu.Unlock()
			return errors.Join(connectorchat.ErrPinConflict, room.closeSession(client, response.SessionHandle))
		}
		if err := connectorchat.ObservePinnedAttachment(room.ctx, pin); err != nil {
			room.mu.Unlock()
			return errors.Join(err, room.closeSession(client, response.SessionHandle))
		}
		room.pinnedMember = &pin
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
		MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch, NativeSubject: room.subject,
		ChannelIDs: channels, Instructions: instructions,
	}
	if !room.cursorSet {
		room.eventCursor, room.cursorSet = snapshot.ThroughSequence, true
	}
	room.session = roomSession{client: client, handle: response.SessionHandle, generation: current.generation + 1}
	room.sendWaitTimeout = time.Duration(snapshot.SendWaitTimeoutMS)*time.Millisecond + 5*time.Second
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
	if !value || !room.closed {
		room.connected = value
	}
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
	ctx = connectorchat.Passive(ctx)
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
	room.mu.RLock()
	status := room.status
	room.mu.RUnlock()
	if status.Status == "" {
		status.Status = "unknown"
	}
	support := connectorchat.NativeSupport{Queue: room.managedDriver == nil, Start: room.managedDriver != nil, Steer: room.managedDriver != nil}
	body, _ := json.Marshal(map[string]any{
		"status": status.Status, "reason": status.Reason,
		"observed_at": status.ObservedAt, "native_support": support,
	})
	return body
}

func (room *localRoom) Close(ctx context.Context) error {
	// Cancel setup before acquiring a mutex that setup might still need.
	if room.cancel != nil {
		room.cancel()
	}
	room.markFenced(nil)
	room.finishFence()
	return room.waitClosed(ctx)
}

func (room *localRoom) request(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	if err := room.closedErr(); err != nil {
		return err
	}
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
	// Background work never reattaches inline: the dormant loop waits for a
	// running server.
	if connectorchat.IsPassive(ctx) {
		room.wakeDormant()
		return err
	}
	if reconnectErr := room.establish(ctx, session.generation, true); reconnectErr != nil {
		if errors.Is(reconnectErr, errLocalRoomClosed) {
			cleanup := room.finishFence()
			return errors.Join(room.closedErr(), fmt.Errorf("request failed before reattach: %v", err), reconnectErr, cleanup)
		}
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

// wakeDormant hands a lost background connection to the dormant loop.
func (room *localRoom) wakeDormant() {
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
func (room *localRoom) dormant(ctx context.Context) {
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
			attemptCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
			err := room.establish(attemptCtx, current.generation, false)
			cancel()
			if errors.Is(err, errLocalRoomClosed) {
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

func (room *localRoom) probeInterval() time.Duration {
	if room.dormantProbeInterval > 0 {
		return room.dormantProbeInterval
	}
	if interval, err := runtimecore.DormantProbeInterval(""); err == nil && interval > 0 {
		return interval
	}
	return 2 * time.Second
}

func reconnectableLocalError(err error) bool {
	if errors.Is(err, errLocalRoomClosed) || errors.Is(err, localroom.ErrNotEnrolled) || errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrManagedOwned) {
		return false
	}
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
	request.Header.Set(connectorchat.IntentHeader, connectorchat.IntentOf(ctx))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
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
