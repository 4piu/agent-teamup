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
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

const invalidDormantSettingsWarning = "The saved settings file can't be read; waiting for the server at the default interval."

type Room struct {
	mu                sync.RWMutex
	stopLogged        bool // a "stopped serving" line was written: the end is already said
	attachment        connectorchat.Attachment
	contextSnapshot   connectorchat.ContextSnapshot
	session           session
	options           Options
	cancel            context.CancelFunc
	group             sync.WaitGroup
	connectionState   connectionState
	connectionSignal  chan connectionSignal
	connectionReady   chan struct{}
	connectionChanged chan struct{}
	attemptNow        chan struct{}
	foregroundPending bool
	// statusMu keeps one status PUT in flight per Room. Each PUT builds its
	// body under the lock, so it carries the newest stored status and a
	// session's publications reach the server in order.
	statusMu             sync.Mutex
	connectionRetryDelay time.Duration
	connected            bool
	// eventsConnected is true only after the current session generation has
	// opened its live event stream. Ordinary requests can prove the server is
	// reachable, but they cannot prove mailbox wake-ups have a consumer.
	eventsConnected  bool
	eventsGeneration uint64
	// eventsCancel owns the one active event request. A replacement session
	// cancels its predecessor so the single pump can open the new generation.
	eventsCancel            context.CancelFunc
	eventsWatch             uint64
	eventCursor             int64
	cursorSet               bool
	pendingInstructions     []connectorchat.Instruction
	roomInstructions        *connectorchat.RoomInstructions
	pendingRoomInstructions *connectorchat.RoomInstructions
	// pendingBuildNotice is set by an attach whose connector build the
	// server reports as different, and spent by the next delivered result.
	pendingBuildNotice    bool
	roomInstructionsReady chan struct{}
	status                AgentStatus
	limitHold             *connectorprotocol.LimitHold
	limitApp              string
	// runtime is the cached runtime items, republished with every status
	// PUT at their original observation times.
	runtime connectorchat.RuntimePatch
	// closed is permanent: once set by Close or a terminal attachment outcome,
	// no request reattaches and no late bootstrap may commit a session.
	closed   bool
	terminal error
	// attachments is the project's attachment directory, once found.
	attachmentsMu sync.Mutex
	attachments   string
	fenced        chan struct{}
	ctx           context.Context
	drainOnce     sync.Once
	drainDone     chan struct{}
	exitOnce      sync.Once
	exitDone      chan struct{}
	exitError     error
	// Optional per-instance connection dependency for contract fixtures;
	// existing tests using connectRoom remain supported.
	connectSession      func(context.Context, Options) (*http.Client, error)
	mailboxReady        chan struct{}
	delivery            *deliveryActor
	diagnosticMu        sync.Mutex
	diagnosticLog       *logrotate.Writer
	diagnosticLogPath   string
	diagnosticClosed    bool
	traceLog            *logrotate.Writer
	tracePath           string
	traceWarnedAt       time.Time
	traceWarning        string
	recentProblems      []string
	deliveryDiagnostics []string
}

var errClosed = errors.New("Teamup room is closed")

type session struct {
	client     *http.Client
	handle     string
	id         string
	generation uint64
	settings   settings.Snapshot
}

func New(parent context.Context, options Options) (*Room, error) {
	return NewWithSetup(parent, parent, options)
}

// NewWithSetup bounds the initial attachment by setup while the room and its
// workers belong to lifetime. Cancelling setup after success does not retire
// the room. Later calls carry their own use/passive intent.
func NewWithSetup(lifetime, setup context.Context, options Options) (*Room, error) {
	if lifetime == nil || setup == nil {
		return nil, errors.New("local room lifetime and setup contexts are required")
	}
	if options.PinnedMember == nil && options.ManagedContext == nil && options.ManagedMemberID == "" {
		options.PinnedMember = connectorchat.PinnedMemberFromContext(lifetime)
	}
	if err := options.normalize(); err != nil {
		return nil, err
	}
	roomCtx, cancel := context.WithCancel(lifetime)
	room := &Room{options: options, ctx: roomCtx, cancel: cancel, status: options.InitialStatus,
		fenced: make(chan struct{})}
	if err := room.initializeWithSetup(setup, roomCtx); err != nil {
		// A terminal outcome (not enrolled, dismissed, managed) is returned
		// typed; no Room exists, so recovery is a new explicit join and New.
		_ = room.Close(context.Background())
		return nil, err
	}
	return room, nil
}

func (room *Room) initialize(roomCtx context.Context) error {
	return room.initializeWithSetup(roomCtx, roomCtx)
}

func (room *Room) initializeWithSetup(setup, roomCtx context.Context) error {
	// Discovery starts the room on initial attachment; HTTP requests retain
	// the caller's use/passive intent.
	room.connectionSignal = make(chan connectionSignal, 1)
	room.attemptNow = make(chan struct{}, 1)
	room.connectionChanged = make(chan struct{})
	room.connectionReady = make(chan struct{})
	connectionReady := room.connectionReady
	ready := make(chan error, 1)
	room.group.Add(1)
	go func() {
		defer room.group.Done()
		err := room.attachUntilReady(setup, "")
		if err != nil && room.TerminalCause() != nil {
			err = room.TerminalCause()
		}
		ready <- err
		if err != nil {
			room.markFenced(err)
			_ = room.finishFence()
			return
		}
		room.connectionLoop(connectorchat.Passive(roomCtx))
	}()
	select {
	case err := <-ready:
		if err != nil {
			room.cancel()
			return err
		}
	case <-setup.Done():
		room.cancel()
		return setup.Err()
	}
	select {
	case <-connectionReady:
	case <-room.fenced:
		return room.closedErr()
	case <-roomCtx.Done():
		if err := room.closedErr(); err != nil {
			return err
		}
		return roomCtx.Err()
	case <-setup.Done():
		room.cancel()
		return setup.Err()
	}
	return room.StartWorker(room.heartbeat)
}

// StartWorker admits one adapter-owned background worker under the same lock
// that fences the room. The callback runs without room locks, receives passive
// room-lifetime cancellation, and is joined by Close. It must return when its
// context ends. Adapters retain responsibility for idempotent worker admission.
func (room *Room) StartWorker(worker func(context.Context)) error {
	if worker == nil {
		return errors.New("local room worker is required")
	}
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return room.closedErr()
	}
	if err := room.ctx.Err(); err != nil {
		room.mu.Unlock()
		return err
	}
	room.group.Add(1)
	room.mu.Unlock()
	go func() {
		defer room.group.Done()
		worker(connectorchat.Passive(room.ctx))
	}()
	return nil
}

// Fence permanently invalidates the room at once, without I/O or waiting, so
// an owner can retire it while holding its own lock. Close cancels and drains
// local workers; it never deletes a room-owned session.
func (room *Room) Fence() { room.markFenced(nil) }

// IsCurrentSession reports, in one step under the room lock, whether the room
// is open and still on session generation. Adapters use it to admit a native
// effect only on the session that claimed the input.
func (room *Room) IsCurrentSession(generation uint64) bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return !room.closed && room.connectionState == connectionConnected && room.connected && room.session.generation == generation
}

// probeInterval reads the project's dormant probe interval each time the room
// waits, so a changed setting applies without a restart. An unreadable setting
// falls back to the default rather than stopping the wait.
func (room *Room) probeInterval() time.Duration {
	if room.options.DormantProbeInterval > 0 {
		return room.options.DormantProbeInterval
	}
	return dormantProbeInterval(room.options.ProjectRoot)
}

// DormantProbeInterval reads the project's dormant_probe_interval_ms. An
// unreadable setting falls back to the default rather than stopping a wait.
func DormantProbeInterval() time.Duration {
	return dormantProbeInterval("")
}

func dormantProbeInterval(root string) time.Duration {
	if interval, invalid, err := runtimecore.DormantProbeIntervalStatus(root); err == nil && interval > 0 {
		if invalid {
			fmt.Fprintln(os.Stderr, invalidDormantSettingsWarning)
		}
		return interval
	}
	fmt.Fprintln(os.Stderr, invalidDormantSettingsWarning)
	return defaultDormantProbeInterval
}

// establish is called only by the connection actor. It retires before the
// first network operation, so even a replaced frame preceding the attach answer
// cannot fence the successor. One invocation is one numbered attempt.
func (room *Room) establish(ctx context.Context, observedGeneration uint64, trigger string) error {
	if err := room.closedErr(); err != nil {
		return err
	}
	if room.currentSession().generation != observedGeneration {
		return nil
	}
	if !room.retireGeneration() {
		return room.closedErr()
	}
	if trigger != "" {
		room.LogDiagnostic(fmt.Sprintf("Reconnecting from session %d: %s.", observedGeneration, trigger))
	}
	current := room.currentSession()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if room.ctx != nil {
		stop := context.AfterFunc(room.ctx, cancel)
		defer stop()
	}
	if room.takeForegroundRequest() {
		ctx = connectorchat.Use(ctx)
	}
	client, response, err := room.bootstrapOnce(ctx)
	if err != nil {
		return room.attachmentFailure(err)
	}
	// Publish a validated issued handle while still connecting. It is not
	// request/native authority yet, but exit must be able to close this session.
	issued := session{client: client, handle: response.SessionHandle, id: response.Session.ID, generation: current.generation, settings: response.Settings}
	if !room.holdIssuedSession(issued) {
		client.CloseIdleConnections()
		if err := room.closedErr(); err != nil {
			return err
		}
		return errSessionRetired
	}
	status := func(stepCtx context.Context, serving session) error {
		call, cancel := context.WithTimeout(stepCtx, room.options.RequestTimeout)
		defer cancel()
		return request(call, serving.client, http.MethodPut, "/v1/session/agent-status", room.statusBody(), serving.handle, nil, nil)
	}
	if err = room.retryAttachmentStep(ctx, &issued, status); err != nil {
		issued.client.CloseIdleConnections()
		return err
	}
	var snapshot connectorchat.ContextSnapshot
	if err = room.retryAttachmentStep(ctx, &issued, func(stepCtx context.Context, serving session) error {
		call, cancel := context.WithTimeout(stepCtx, room.options.RequestTimeout)
		defer cancel()
		return request(call, serving.client, http.MethodGet, "/v1/snapshot", nil, serving.handle, nil, &snapshot)
	}); err != nil {
		issued.client.CloseIdleConnections()
		return err
	}
	if err := room.commitSession(issued.client, response, snapshot, current); err != nil {
		return room.attachmentFailure(fmt.Errorf("%w: %w", errResponseInvalid, err))
	}
	return nil
}

// commitSession installs a newly bootstrapped session unless Close fenced the
// room while the bootstrap was in flight; a late answer is discarded.
func (room *Room) commitSession(client *http.Client, response connectorchat.BootstrapResponse, snapshot connectorchat.ContextSnapshot, current session) error {
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		client.CloseIdleConnections()
		return errClosed
	}
	if room.attachment.MemberID != "" && room.attachment.MemberID != response.Member.ID {
		room.mu.Unlock()
		client.CloseIdleConnections()
		return fmt.Errorf("%w: Teamup reattachment returned a different member for the pinned native conversation", connectorchat.ErrPinConflict)
	}
	if room.session.generation != current.generation {
		room.mu.Unlock()
		client.CloseIdleConnections()
		return errors.New("Teamup bootstrap completed on a stale session generation")
	}
	policy, policyErr := room.bootstrapRoomInstructions(response, snapshot)
	if policyErr == nil {
		// Validate room affinity before observing a new membership pin. Local
		// state is committed below only after the pin itself is accepted.
		if room.options.ExpectedRoomID != "" && policy.RoomID != room.options.ExpectedRoomID || room.roomInstructions != nil && policy.RoomID != room.roomInstructions.RoomID {
			policyErr = errors.New("Teamup bootstrap policy belongs to a different room")
		}
		if room.roomInstructions != nil && policy.Revision == room.roomInstructions.Revision && !policy.Equal(*room.roomInstructions) {
			policyErr = errors.New("Teamup bootstrap changed policy without a revision")
		}
	}
	if policyErr != nil {
		room.mu.Unlock()
		client.CloseIdleConnections()
		return policyErr
	}
	pin := connectorchat.PinnedMember{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch}
	if room.options.ManagedContext == nil && room.options.ManagedMemberID == "" {
		if room.options.PinnedMember != nil && room.options.PinnedMember.MemberID != pin.MemberID {
			room.mu.Unlock()
			client.CloseIdleConnections()
			return connectorchat.ErrPinConflict
		}
		if err := connectorchat.ObservePinnedAttachment(room.ctx, pin); err != nil {
			room.mu.Unlock()
			client.CloseIdleConnections()
			return err
		}
		room.options.PinnedMember = &pin
	}
	// Already validated above; older bootstrap/snapshot policy cannot regress
	// a newer local observation. This does not consume a presentation.
	if err := room.recordRoomInstructionsLocked(policy); err != nil {
		room.mu.Unlock()
		client.CloseIdleConnections()
		return err
	}
	oldClient := room.session.client
	channels, instructions := connectorchat.AssignedContext(snapshot, response.Member.ID)
	if len(channels) == 0 && len(response.ChannelIDs) > 0 {
		channels = append([]string(nil), response.ChannelIDs...)
		instructions = append([]connectorchat.Instruction(nil), response.Instructions...)
	}
	if room.attachment.MemberID == "" {
		for _, instruction := range instructions {
			room.queueInstructionLocked(instruction)
		}
	} else {
		room.recordInstructionChangesLocked(instructions)
	}
	room.attachment = connectorchat.Attachment{
		AuthorityEpoch: response.Member.AuthorityEpoch,
		MemberID:       response.Member.ID, NativeSubject: room.options.Subject,
		ChannelIDs: channels, Instructions: instructions,
	}
	room.contextSnapshot = snapshot
	if !room.cursorSet {
		room.eventCursor, room.cursorSet = snapshot.ThroughSequence, true
	}
	if room.eventsCancel != nil {
		room.eventsCancel()
		room.eventsCancel = nil
		room.eventsWatch++
	}
	room.session = session{client: client, handle: response.SessionHandle, id: response.Session.ID, generation: current.generation, settings: response.Settings}
	room.eventsConnected = false
	room.eventsGeneration = 0
	room.pendingBuildNotice = room.options.ManagedContext == nil && room.options.ManagedMemberID == "" && response.Member.ConnectorBuildState == "different"
	room.connected = false
	if room.pendingRoomInstructions != nil {
		room.signalRoomInstructionsLocked()
	}
	room.mu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}
	return nil
}

func (room *Room) bootstrapOnce(parent context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
	connect := room.connectSession
	if connect == nil {
		connect = connectRoom
	}
	room.mu.RLock()
	initial := room.connectionReady != nil
	room.mu.RUnlock()
	discovery := parent
	if initial {
		discovery = connectorchat.Use(parent)
	}
	client, err := connect(discovery, room.options)
	if err != nil {
		return nil, connectorchat.BootstrapResponse{}, err
	}
	room.mu.RLock()
	pin := room.options.PinnedMember
	room.mu.RUnlock()
	body, err := connectorchat.BootstrapBodyWithAuthority(room.options.Profile, room.options.Subject, room.options.ManagedContext, pin)
	if err == nil && room.options.ManagedContext == nil && room.options.ManagedMemberID == "" {
		// An external connector reports its build at every attach, so the
		// server can tell a session whose build differs from its own.
		body, err = connectorchat.WithConnectorBuild(body, buildinfo.CurrentIdentity())
	}
	if err != nil {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, err
	}
	var rawResponse json.RawMessage
	requestCtx, cancelRequest := context.WithTimeout(parent, room.options.RequestTimeout)
	serviceHandle := ""
	if room.options.ManagedContext != nil {
		serviceHandle = room.options.ManagedContext.SessionHandle
	}
	err = request(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, serviceHandle, nil, &rawResponse)
	cancelRequest()
	if err != nil {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, err
	}
	var response connectorchat.BootstrapResponse
	if err := json.Unmarshal(rawResponse, &response); err != nil {
		var fields map[string]json.RawMessage
		if json.Unmarshal(rawResponse, &fields) == nil {
			if raw, ok := fields["settings"]; ok && json.Unmarshal(raw, &settings.Snapshot{}) != nil {
				client.CloseIdleConnections()
				return nil, connectorchat.BootstrapResponse{}, invalidResponse("The Teamup server sent settings this connector can't use. Update Teamup and reconnect.")
			}
		}
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, fmt.Errorf("%w: %v", errResponseInvalid, err)
	}
	if response.SessionHandle == "" || response.Member.ID == "" || response.Member.AuthorityEpoch < 1 {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, fmt.Errorf("%w: incomplete Teamup agent bootstrap response", errResponseInvalid)
	}
	if err := response.Settings.Validate(); err != nil {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, invalidResponse("The Teamup server sent settings this connector can't use. Update Teamup and reconnect.")
	}
	if err := connectorprotocol.CheckRoom(connectorprotocol.RoomProtocol(response.ConnectorProtocol)); err != nil {
		// Refuse incompatible authority without deleting the issued session.
		client.CloseIdleConnections()
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, err
	}
	if response.RoomInstructions == nil {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, errors.Join(errResponseInvalid, errors.New("Teamup bootstrap omitted room policy"))
	}
	if room.options.ExpectedRoomID != "" && response.RoomInstructions.RoomID != room.options.ExpectedRoomID {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, errors.Join(errResponseInvalid, errors.New("Teamup bootstrap policy belongs to a different room"))
	}
	if pin != nil && pin.MemberID != response.Member.ID {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, errors.Join(connectorchat.ErrPinConflict)
	}
	if room.options.ManagedMemberID != "" && response.Member.ID != room.options.ManagedMemberID {
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, connectorchat.ErrPinConflict
	}
	if room.options.OnAttached != nil {
		room.options.OnAttached(parent)
	}
	return client, response, nil
}

// connectRoom is connect; tests replace it to reach a fake server without
// runtime discovery.
var connectRoom = connect

// probeRuntime and ensureRuntime are the two discovery modes connect picks
// between; tests replace them to observe the choice.
var (
	probeRuntime  = runtimecore.Probe
	ensureRuntime = runtimecore.Ensure
)

// connect verifies the expected room, finds the local server (Ensure for a
// use, Probe for passive work), and returns a client bound to its verified
// socket. Each phase is bounded by RequestTimeout.
func connect(parent context.Context, options Options) (*http.Client, error) {
	if options.ExpectedRoomID != "" {
		root := options.ProjectRoot
		if root == "" {
			var err error
			root, err = os.Getwd()
			if err != nil {
				return nil, err
			}
		}
		discoverCtx, cancel := context.WithTimeout(parent, options.RequestTimeout)
		selected, err := project.Discover(discoverCtx, root)
		cancel()
		if err != nil {
			return nil, err
		}
		if selected.Binding.ProjectID != options.ExpectedRoomID {
			return nil, fmt.Errorf("connector is installed for Teamup room %s, but this directory belongs to room %s; reinstall the connector for this room", options.ExpectedRoomID, selected.Binding.ProjectID)
		}
	}
	// A use may start the server; passive work only finds a running one.
	discoverCtx, cancelDiscover := context.WithTimeout(parent, options.RequestTimeout)
	var status runtimecore.Status
	var err error
	if connectorchat.IsPassive(parent) {
		status, err = probeRuntime(discoverCtx, options.ProjectRoot)
	} else {
		status, err = ensureRuntime(discoverCtx, options.ProjectRoot)
	}
	cancelDiscover()
	if err != nil {
		return nil, err
	}
	if options.ExpectedRoomID != "" && status.ProjectID != options.ExpectedRoomID {
		return nil, fmt.Errorf("connector is installed for Teamup room %s, but the discovered server is room %s; reinstall the connector for this room", options.ExpectedRoomID, status.ProjectID)
	}
	transport := &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: options.RequestTimeout,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localruntime.DialVerified(ctx, status.SocketPath)
		},
	}
	return &http.Client{Transport: transport}, nil
}

func (room *Room) statusBody() []byte {
	room.mu.RLock()
	status := room.status
	runtime := room.runtime
	hold := room.limitHold
	if hold != nil {
		status = AgentStatus{Status: "unavailable", ObservedAt: &hold.Since, Reason: &connectorchat.Reason{Code: "usage_limited", Summary: room.limitApp + " reached its usage limit."}}
	}
	room.mu.RUnlock()
	document := map[string]any{
		"status": status.Status, "reason": status.Reason, "observed_at": status.ObservedAt,
		"native_support": room.options.NativeSupport, "limit_hold": hold,
	}
	if !runtime.Empty() {
		document["runtime"] = runtime
	}
	body, _ := json.Marshal(document)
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
	room.notifyDelivery("state")
	// A status report is background work, whoever triggers it.
	return room.putStatus(connectorchat.Passive(ctx))
}

// putStatus sends the newest stored status, one PUT at a time.
func (room *Room) putStatus(ctx context.Context) error {
	room.statusMu.Lock()
	defer room.statusMu.Unlock()
	return room.sendStatus(ctx)
}

// sendStatus sends the stored status; the caller holds statusMu.
func (room *Room) sendStatus(ctx context.Context) error {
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

// WaitConnected waits for the connection actor without a project HTTP read.
// Status uses this seam to start its shared read budget at the HTTP boundary.
func (room *Room) WaitConnected(ctx context.Context) error { return room.awaitConnected(ctx) }

func (room *Room) EnsureConnected(ctx context.Context) error {
	var project map[string]string
	return room.do(ctx, http.MethodGet, "/v1/project", nil, nil, &project)
}

// Connected reports whether the current session can both serve requests and
// receive live events. In particular, a successful status or snapshot request
// cannot hide a refused mailbox-wake stream.
func (room *Room) Connected() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.connectionState == connectionConnected && room.connected && room.eventsConnected && room.eventsGeneration == room.session.generation
}

// sessionConnected is published by the connection actor only after the
// current stream opens. Delivery must wait through attach and stream retry.
func (room *Room) sessionConnected() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.connectionState == connectionConnected && room.connected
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

// beginEventWatch binds one event request to the exact current generation.
// Its cleanup cannot clear a newer watch.
func (room *Room) beginEventWatch(parent context.Context, generation uint64) (context.Context, func(), bool) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed || room.session.generation != generation {
		return nil, nil, false
	}
	if room.eventsCancel != nil {
		room.eventsCancel()
	}
	watchCtx, cancel := context.WithCancel(parent)
	room.eventsWatch++
	token := room.eventsWatch
	room.eventsCancel = cancel
	return watchCtx, func() {
		cancel()
		room.mu.Lock()
		if room.eventsWatch == token {
			room.eventsCancel = nil
		}
		room.mu.Unlock()
	}, true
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
			room.queueInstructionLocked(instruction)
		}
	}
	for _, instruction := range room.attachment.Instructions {
		if !currentChannels[instruction.ChannelID] {
			instruction.Text, instruction.Removed = "", true
			room.queueInstructionLocked(instruction)
		}
	}
}

// queueInstructionLocked keeps one unread update per channel: the latest
// replaces an older one (a removal included), so unread storage is bounded
// by the channel count however many revisions arrive between reads.
func (room *Room) queueInstructionLocked(update connectorchat.Instruction) {
	for index, pending := range room.pendingInstructions {
		if pending.ChannelID == update.ChannelID {
			room.pendingInstructions[index] = update
			return
		}
	}
	room.pendingInstructions = append(room.pendingInstructions, update)
}

func (room *Room) nextConnectionBackoff() time.Duration {
	if room.connectionRetryDelay == 0 {
		room.connectionRetryDelay = defaultReconnectFloor
	} else {
		room.connectionRetryDelay *= 2
		if room.connectionRetryDelay > defaultReconnectCeiling {
			room.connectionRetryDelay = defaultReconnectCeiling
		}
	}
	return room.connectionRetryDelay
}

func (room *Room) heartbeat(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	refusals := make(map[string]bool)
	for {
		room.mu.Lock()
		interval := room.options.HeartbeatInterval
		if timeout := room.session.settings.Values.ConnectionTimeoutMS; timeout > 0 && interval == defaultHeartbeat {
			interval = time.Duration(timeout) * time.Millisecond / 3
		}
		room.mu.Unlock()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			room.heartbeatOnce(ctx, refusals)
		}
	}
}

// refusals belongs to the heartbeat worker and is reset only by success.
func (room *Room) heartbeatOnce(ctx context.Context, refusals map[string]bool) {
	requestCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), room.options.RequestTimeout)
	defer cancel()
	generation, err := room.doOnSession(requestCtx, http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
	var transportFailure *transportError
	if requestCtx.Err() == nil && errors.As(err, &transportFailure) {
		room.signalConnection(generation, "a heartbeat failed: "+transportFailure.cause.Error())
	}
	var refusal *apiError
	if errors.As(err, &refusal) {
		text := fmt.Sprintf("Heartbeat refused: %d %s.", refusal.status, refusal.code)
		if !refusals[text] {
			room.LogDiagnostic(text)
			refusals[text] = true
		}
	}
	if err == nil {
		clear(refusals)
		_ = room.putStatus(requestCtx)
	}
}

func (room *Room) do(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	_, err := room.doOnSession(ctx, method, path, body, headers, target)
	return err
}

// doOnSession is do, also reporting the generation of the session whose
// response it returns, so a caller can tell an old session's late response
// from one that followed a reattach.
func (room *Room) doOnSession(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) (uint64, error) {
	return room.attemptOnSession(ctx, method, path, func(client *http.Client, handle string) error {
		return request(ctx, client, method, path, body, handle, headers, target)
	})
}

// attemptOnSession executes exactly once under a generation fence. Only the
// connection actor may attach; this call preserves the route's original result.
func (room *Room) attemptOnSession(ctx context.Context, method, path string, attempt func(client *http.Client, handle string) error) (uint64, error) {
	if err := room.closedErr(); err != nil {
		return 0, err
	}
	if !connectorchat.IsPassive(ctx) {
		if err := room.awaitConnected(ctx); err != nil {
			return room.SessionGeneration(), err
		}
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return current.generation, errSessionRetired
	}
	err := attempt(room.generationClient(current), current.handle)
	// A late response is never a receipt or authority for local state, including
	// error-triggered reconnects, settings, Seen and native delivery.
	if !room.IsCurrentSession(current.generation) {
		if ctx.Err() != nil {
			return current.generation, ctx.Err()
		}
		return current.generation, errSessionRetired
	}
	connectorchat.RecordOperationSettings(ctx, current.settings)
	if ctx.Err() == nil && reconnectable(err) {
		var failure *apiError
		errors.As(err, &failure)
		room.signalConnection(current.generation, fmt.Sprintf("%s %s answered %d %s", method, strings.SplitN(path, "?", 2)[0], failure.status, failure.code))
	}
	return current.generation, err
}

// Close exits: one best-effort DELETE of the currently held generation, with
// its own two-second budget, then the caller-bounded worker drain.
func (room *Room) Close(ctx context.Context) error {
	defer room.closeDiagnosticLog()
	room.mu.RLock()
	alreadyEnded := room.stopLogged
	room.mu.RUnlock()
	room.markFenced(nil)
	room.exitOnce.Do(func() {
		current := room.currentSession()
		if reason := connectorchat.ExitReason(); reason != "" && !alreadyEnded {
			room.LogDiagnostic(fmt.Sprintf("Closing room session %d: %s.", current.generation, reason))
		}
		room.exitDone = make(chan struct{})
		go func() {
			defer close(room.exitDone)
			if current.client == nil || current.handle == "" {
				return
			}
			cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := request(cleanup, current.client, http.MethodDelete, "/v1/session", nil, current.handle, nil, nil)
			cancel()
			if err != nil && (terminalCause(err) != nil || isUnauthorized(err)) {
				err = nil
			}
			if err != nil {
				room.exitError = fmt.Errorf("delete Teamup session: %w", err)
			}
			current.client.CloseIdleConnections()
		}()
	})
	_ = room.finishFence()
	<-room.exitDone
	room.drainOnce.Do(func() {
		room.drainDone = make(chan struct{})
		go func() { room.group.Wait(); close(room.drainDone) }()
	})
	select {
	case <-room.drainDone:
		return room.exitError
	default:
	}
	select {
	case <-room.drainDone:
		return room.exitError
	case <-ctx.Done():
		return errors.Join(room.exitError, fmt.Errorf("Teamup room loops did not stop: %w", ctx.Err()))
	}
}

func (room *Room) isClosed() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.closed
}

// markFenced decides, atomically under mu, that the room is permanently
// closed and records the first terminal cause. It does no network work,
// the connection actor may decide a terminal outcome without I/O.
func (room *Room) markFenced(cause error) {
	room.mu.Lock()
	generation, first := room.session.generation, !room.closed
	room.markFencedLocked(cause)
	if first && cause != nil {
		room.stopLogged = true
	}
	room.mu.Unlock()
	if first && cause != nil {
		text := cause.Error()
		if errors.Is(cause, ErrReplaced) {
			text = "another connection for this member replaced this one"
		}
		room.LogDiagnostic(fmt.Sprintf("Stopped serving the room after session %d: %s", generation, oneSentenceLine(text)))
	}
}

func (room *Room) markFencedLocked(cause error) {
	if room.closed {
		return
	}
	room.closed = true
	room.connectionState = connectionStopped
	room.broadcastConnectionLocked()
	room.terminal = cause
	room.connected = false
	if room.fenced != nil {
		close(room.fenced)
	}
}

// finishFence is local-only and does not wait for the calling worker.
func (room *Room) finishFence() error {
	if room.cancel != nil {
		room.cancel()
	}
	room.mu.Lock()
	if room.eventsCancel != nil {
		room.eventsCancel()
		room.eventsCancel = nil
	}
	client := room.session.client
	room.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
	return nil
}

// A fenced root refusal keeps its exact recovery text and both error identities.
type closedRootRefusal struct{ cause error }

func (err closedRootRefusal) Error() string   { return err.cause.Error() }
func (err closedRootRefusal) Unwrap() []error { return []error{errClosed, err.cause} }

// closedErr reports why a fenced room refuses work: the typed terminal cause
// when there is one (still matching errClosed), otherwise errClosed.
func (room *Room) closedErr() error {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if !room.closed {
		return nil
	}
	if room.terminal != nil {
		if localruntime.IsRootRefusal(room.terminal) {
			return closedRootRefusal{cause: room.terminal}
		}
		return fmt.Errorf("%w: %w", errClosed, room.terminal)
	}
	return errClosed
}

// Fenced is closed once the room is permanently closed, by Close or by a
// terminal attachment outcome. Pump owners select on it and stop their
// native work; a closed Room alone does not stop a pump.
func (room *Room) Fenced() <-chan struct{} { return room.fenced }

// TerminalCause is the typed reason the room fenced itself (ErrNotEnrolled,
// ErrMemberDismissed or ErrManagedOwned), or nil.
func (room *Room) TerminalCause() error {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.terminal
}

// oneSentenceLine keeps a refusal's own wording on one line with one closing
// stop: a name in it (a moved folder) may hold line breaks, and some refusals
// already end their sentence.
func oneSentenceLine(text string) string {
	text = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(strings.TrimSpace(text))
	if text == "" || strings.HasSuffix(text, ".") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "?") {
		return text
	}
	return text + "."
}
