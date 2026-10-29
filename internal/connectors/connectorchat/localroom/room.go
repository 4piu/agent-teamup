// Package localroom implements the provider-neutral project-local Teamup room
// session used by harness connectors. Native identity and delivery effects stay
// in adapter packages.
package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

const invalidDormantSettingsWarning = "The saved settings file can't be read; waiting for the server at the default interval."

type Room struct {
	mu              sync.RWMutex
	attachment      connectorchat.Attachment
	contextSnapshot connectorchat.ContextSnapshot
	session         session
	options         Options
	cancel          context.CancelFunc
	group           sync.WaitGroup
	reconnectMu     sync.Mutex
	// statusMu keeps one status PUT in flight per Room. Each PUT builds its
	// body under the lock, so it carries the newest stored status and a
	// session's publications reach the server in order.
	statusMu        sync.Mutex
	nextRetry       time.Time
	retryDelay      time.Duration
	eventRetryDelay time.Duration
	connected       bool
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
	// One cleanup per fence: cleanupDone is created by markFenced and closed
	// when the claimed DELETE completes; cleanupResult then stays stable.
	cleanupTarget  session
	cleanupDone    chan struct{}
	cleanupClaimed bool
	cleanupResult  error
	ctx            context.Context
	drainOnce      sync.Once
	drainDone      chan struct{}
	// Optional per-instance connection dependency for contract fixtures;
	// existing tests using connectRoom remain supported.
	connectSession func(context.Context, Options) (*http.Client, error)
	// dormantWake starts the dormant loop after background contact is lost.
	dormantWake chan struct{}
	// Pending wake hints are bounded independently for normal and priority.
	// They belong to session, and are retired with it under mu.
	normalWake          *connectorchat.MailboxWake
	priorityWake        *connectorchat.MailboxWake
	mailboxReady        chan struct{}
	delivery            *deliveryActor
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
	if options.PinnedMember == nil && options.ManagedContext == nil {
		options.PinnedMember = connectorchat.PinnedMemberFromContext(lifetime)
	}
	if err := options.normalize(); err != nil {
		return nil, err
	}
	roomCtx, cancel := context.WithCancel(lifetime)
	room := &Room{options: options, ctx: roomCtx, cancel: cancel, status: options.InitialStatus,
		fenced: make(chan struct{}), dormantWake: make(chan struct{}, 1)}
	if err := room.initializeWithSetup(setup, roomCtx); err != nil {
		// A terminal outcome (not enrolled, dismissed, managed) is returned
		// typed; no Room exists, so recovery is a new explicit join and New.
		return nil, err
	}
	return room, nil
}

func (room *Room) initialize(roomCtx context.Context) error {
	return room.initializeWithSetup(roomCtx, roomCtx)
}

func (room *Room) initializeWithSetup(setup, roomCtx context.Context) error {
	if room.options.PassiveStartup {
		setup = connectorchat.Passive(setup)
	}
	if err := room.establish(setup, 0, false); err != nil {
		room.cancel()
		return err
	}
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return room.closedErr()
	}
	room.group.Add(3)
	room.mu.Unlock()
	background := connectorchat.Passive(roomCtx)
	go func() {
		defer room.group.Done()
		room.heartbeat(background)
	}()
	go func() {
		defer room.group.Done()
		room.events(background)
	}()
	go func() {
		defer room.group.Done()
		room.dormant(background)
	}()
	return nil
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
// an owner can retire it while holding its own lock. Close still performs
// the session cleanup and drain.
func (room *Room) Fence() { room.markFenced(nil) }

// IsCurrentSession reports, in one step under the room lock, whether the room
// is open and still on session generation. Adapters use it to admit a native
// effect only on the session that claimed the input.
func (room *Room) IsCurrentSession(generation uint64) bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return !room.closed && room.session.generation == generation
}

// wakeDormant hands a lost background connection to the dormant loop.
func (room *Room) wakeDormant() {
	select {
	case room.dormantWake <- struct{}{}:
	default:
	}
}

// dormant waits for a running server after background contact was lost, and
// never starts one. Each attempt is a passive establish: Probe, then bootstrap,
// then commitSession with its closed, generation, member, epoch and pin
// checks. A use (a tool call) may reattach first; the loop then finds the room
// connected and waits again. A terminal outcome fences the room for good.
func (room *Room) dormant(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-room.dormantWake:
		}
		for !room.sessionConnected() {
			if room.closedErr() != nil {
				return
			}
			current := room.currentSession()
			attemptCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
			err := room.establish(attemptCtx, current.generation, false)
			cancel()
			if errors.Is(err, errClosed) {
				_ = room.finishFence()
				return
			}
			if room.sessionConnected() {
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

func (room *Room) establish(ctx context.Context, observedGeneration uint64, throttle bool) error {
	if room.options.BootstrapStoppingRetry {
		var cancelBudget context.CancelFunc
		ctx, cancelBudget = context.WithTimeout(ctx, bootstrapSetupBudget)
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

	client, response, err := room.bootstrap(ctx)
	if cause := terminalCause(err); cause != nil {
		// Decide the permanent fence while still serialized, so no waiting
		// establish can recover this Room; cleanup happens after unlock.
		room.markFenced(cause)
		if errors.Is(cause, ErrReplaced) || errors.Is(cause, ErrTeamupUpdated) || errors.Is(cause, ErrRoomNeedsUpdate) {
			fmt.Fprintln(os.Stderr, cause.Error())
			var tooOld *connectorprotocol.RoomTooOldError
			if errors.As(cause, &tooOld) {
				fmt.Fprintln(os.Stderr, "detail: "+tooOld.Diagnostic())
			}
		}
		return fmt.Errorf("%w: %w", errClosed, cause)
	}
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
	if room.session.generation != current.generation {
		room.mu.Unlock()
		_ = room.closeSession(client, response.SessionHandle)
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
		return errors.Join(policyErr, room.closeSession(client, response.SessionHandle))
	}
	pin := connectorchat.PinnedMember{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch}
	if room.options.ManagedContext == nil {
		if room.options.PinnedMember != nil && room.options.PinnedMember.MemberID != pin.MemberID {
			room.mu.Unlock()
			_ = room.closeSession(client, response.SessionHandle)
			return connectorchat.ErrPinConflict
		}
		if err := connectorchat.ObservePinnedAttachment(room.ctx, pin); err != nil {
			room.mu.Unlock()
			_ = room.closeSession(client, response.SessionHandle)
			return err
		}
		room.options.PinnedMember = &pin
	}
	// Already validated above; older bootstrap/snapshot policy cannot regress
	// a newer local observation. This does not consume a presentation.
	if err := room.recordRoomInstructionsLocked(policy); err != nil {
		room.mu.Unlock()
		return errors.Join(err, room.closeSession(client, response.SessionHandle))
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
	room.normalWake, room.priorityWake = nil, nil
	if room.eventsCancel != nil {
		room.eventsCancel()
		room.eventsCancel = nil
		room.eventsWatch++
	}
	room.session = session{client: client, handle: response.SessionHandle, id: response.Session.ID, generation: current.generation + 1, settings: response.Settings}
	room.eventsConnected = false
	room.eventsGeneration = 0
	room.pendingBuildNotice = room.options.ManagedContext == nil && response.Member.ConnectorBuildState == "different"
	room.connected = true
	if room.pendingRoomInstructions != nil {
		room.signalRoomInstructionsLocked()
	}
	room.mu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}
	room.nextRetry = time.Time{}
	room.retryDelay = 0
	room.eventRetryDelay = 0
	room.notifyDelivery("connect")
	return nil
}

func (room *Room) bootstrap(parent context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
	if room.options.BootstrapStoppingRetry {
		return bootstrapWithStoppingRetry(parent, room.bootstrapOnce)
	}
	return room.bootstrapOnce(parent)
}

func (room *Room) bootstrapOnce(parent context.Context) (*http.Client, connectorchat.BootstrapResponse, error) {
	connect := room.connectSession
	if connect == nil {
		connect = connectRoom
	}
	client, err := connect(parent, room.options)
	if err != nil {
		return nil, connectorchat.BootstrapResponse{}, err
	}
	room.mu.RLock()
	pin := room.options.PinnedMember
	room.mu.RUnlock()
	body, err := connectorchat.BootstrapBodyWithAuthority(room.options.Profile, room.options.Subject, room.options.ManagedContext, pin)
	if err == nil && room.options.ManagedContext == nil {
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
				_ = room.closeSession(client, response.SessionHandle)
				return nil, connectorchat.BootstrapResponse{}, errors.New("The Teamup server sent settings this connector can't use. Update Teamup and reconnect.")
			}
		}
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, fmt.Errorf("%w: %v", errResponseInvalid, err)
	}
	if response.SessionHandle == "" || response.Member.ID == "" || response.Member.AuthorityEpoch < 1 {
		_ = room.closeSession(client, response.SessionHandle)
		return nil, connectorchat.BootstrapResponse{}, errors.New("incomplete Teamup agent bootstrap response")
	}
	if err := response.Settings.Validate(); err != nil {
		_ = room.closeSession(client, response.SessionHandle)
		return nil, connectorchat.BootstrapResponse{}, errors.New("The Teamup server sent settings this connector can't use. Update Teamup and reconnect.")
	}
	if err := connectorprotocol.CheckRoom(connectorprotocol.RoomProtocol(response.ConnectorProtocol)); err != nil {
		// The room issued a session before this connector could judge it:
		// close it, and refuse for good (no reconnect loop).
		_ = room.closeSession(client, response.SessionHandle)
		client.CloseIdleConnections()
		return nil, connectorchat.BootstrapResponse{}, err
	}
	if response.RoomInstructions == nil {
		cleanup := room.closeSession(client, response.SessionHandle)
		return nil, connectorchat.BootstrapResponse{}, errors.Join(errResponseInvalid, errors.New("Teamup bootstrap omitted room policy"), cleanup)
	}
	if room.options.ExpectedRoomID != "" && response.RoomInstructions.RoomID != room.options.ExpectedRoomID {
		cleanup := room.closeSession(client, response.SessionHandle)
		return nil, connectorchat.BootstrapResponse{}, errors.Join(errResponseInvalid, errors.New("Teamup bootstrap policy belongs to a different room"), cleanup)
	}
	if pin != nil && pin.MemberID != response.Member.ID {
		cleanup := room.closeSession(client, response.SessionHandle)
		return nil, connectorchat.BootstrapResponse{}, errors.Join(connectorchat.ErrPinConflict, cleanup)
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
		DisableKeepAlives: true,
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
	room.mu.RUnlock()
	document := map[string]any{
		"status": status.Status, "reason": status.Reason, "observed_at": status.ObservedAt,
		"native_support": room.options.NativeSupport,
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
	return room.connected && room.eventsConnected && room.eventsGeneration == room.session.generation
}

// sessionConnected is the transport-level state used by the dormant
// reattachment loop. A newly bootstrapped session is transport-connected
// before its event pump opens; treating that interval as dormant would create
// replacement sessions instead of letting the pump retry its stream.
func (room *Room) sessionConnected() bool {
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

// setConnected never marks a fenced room connected: a late response that
// completes after Close or a terminal fence must not resurrect it.
func (room *Room) setConnected(value bool) {
	room.mu.Lock()
	if !(value && room.closed) {
		room.connected = value
	}
	room.mu.Unlock()
}

// setEventsConnected changes event-stream truth only for the session that
// made the observation. A predecessor stream can finish after a replacement
// has opened and must not overwrite the replacement's state.
func (room *Room) setEventsConnected(generation uint64, value bool) {
	room.mu.Lock()
	if !room.closed && room.session.generation == generation {
		room.eventsConnected = value
		if value {
			room.eventsGeneration = generation
		} else {
			room.eventsGeneration = 0
		}
	}
	room.mu.Unlock()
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

func (room *Room) noteEventReconnectFailure() time.Duration {
	room.reconnectMu.Lock()
	defer room.reconnectMu.Unlock()
	if room.eventRetryDelay == 0 {
		room.eventRetryDelay = defaultReconnectFloor
	} else {
		room.eventRetryDelay *= 2
		if room.eventRetryDelay > defaultReconnectCeiling {
			room.eventRetryDelay = defaultReconnectCeiling
		}
	}
	return room.eventRetryDelay
}

func (room *Room) heartbeat(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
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
			requestCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
			err := room.do(requestCtx, http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
			if err == nil {
				room.replayPendingWakeReport(requestCtx)
				err = room.putStatus(requestCtx)
			}
			cancel()
			_ = err
		}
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
	return room.attemptOnSession(ctx, func(client *http.Client, handle string) error {
		return request(ctx, client, method, path, body, handle, headers, target)
	})
}

// attemptOnSession runs one request attempt on the current session and, if
// the transport failed, once more on a reattached session. attempt builds its
// request afresh each time, so a streamed body is reopened for the retry.
func (room *Room) attemptOnSession(ctx context.Context, attempt func(client *http.Client, handle string) error) (uint64, error) {
	if err := room.closedErr(); err != nil {
		return 0, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return 0, errors.New("Teamup agent session is disconnected")
	}
	err := attempt(current.client, current.handle)
	if err == nil {
		connectorchat.RecordOperationSettings(ctx, current.settings)
		room.setConnected(true)
		return current.generation, nil
	}
	if !reconnectable(err) {
		connectorchat.RecordOperationSettings(ctx, current.settings)
		var apiFailure *apiError
		if errors.As(err, &apiFailure) {
			room.setConnected(true)
		}
		return current.generation, err
	}
	if ctx.Err() != nil {
		return current.generation, err
	}
	room.setConnected(false)
	// Background work never reattaches inline: it hands the room to the
	// dormant loop, which waits for a running server.
	if connectorchat.IsPassive(ctx) {
		room.wakeDormant()
		return current.generation, err
	}
	if reconnectErr := room.establish(ctx, current.generation, true); reconnectErr != nil {
		// establish has released reconnectMu here. A terminal outcome fences
		// the room permanently without draining its loops: this may run on
		// the heartbeat or event goroutine itself.
		if errors.Is(reconnectErr, errClosed) {
			cleanup := room.finishFence()
			// reconnectErr may carry a late-bootstrap deletion failure.
			return current.generation, errors.Join(room.closedErr(), fmt.Errorf("request failed before reattach: %v", err), reconnectErr, cleanup)
		}
		return current.generation, fmt.Errorf("%w; reattach failed: %v", err, reconnectErr)
	}
	replacement := room.currentSession()
	if replacement.generation == current.generation {
		return current.generation, err
	}
	err = attempt(replacement.client, replacement.handle)
	connectorchat.RecordOperationSettings(ctx, replacement.settings)
	if err == nil || !reconnectable(err) {
		room.setConnected(true)
	} else {
		room.setConnected(false)
	}
	return replacement.generation, err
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
	if room.cancel != nil {
		room.cancel()
	} // cancel setup before acquiring mu
	room.markFenced(nil)
	room.finishFence()
	room.mu.RLock()
	cleanupDone := room.cleanupDone
	room.mu.RUnlock()
	room.drainOnce.Do(func() {
		room.drainDone = make(chan struct{})
		go func() { room.group.Wait(); close(room.drainDone) }()
	})
	// Wait for the loops and for the one cleanup, whoever claimed it (another
	// Close, a loop, or an ordinary caller that hit a terminal outcome).
	var waitErr error
	for _, wait := range []struct {
		done <-chan struct{}
		what string
	}{{room.drainDone, "Teamup room loops did not stop"}, {cleanupDone, "Teamup session cleanup did not finish"}} {
		select {
		case <-wait.done:
			continue // already complete: never report a timeout for it
		default:
		}
		select {
		case <-wait.done:
		case <-ctx.Done():
			waitErr = errors.Join(waitErr, fmt.Errorf("%s: %w", wait.what, ctx.Err()))
		}
	}
	room.mu.RLock()
	cleanupErr := room.cleanupResult
	room.mu.RUnlock()
	return errors.Join(cleanupErr, waitErr)
}

func (room *Room) isClosed() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.closed
}

// markFenced decides, atomically under mu, that the room is permanently
// closed, records the first terminal cause, and prepares exactly one cleanup
// of the captured session with a completion signal. It does no network work,
// so establish may call it while serialized under reconnectMu.
func (room *Room) markFenced(cause error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed {
		return
	}
	room.closed = true
	room.terminal = cause
	room.connected = false
	room.normalWake, room.priorityWake = nil, nil
	room.cleanupTarget = room.session
	room.cleanupDone = make(chan struct{})
	if room.fenced != nil {
		close(room.fenced)
	}
}

// finishFence cancels the loops and, if no one has claimed it yet, performs
// the single cleanup of the captured session under its own bounded context,
// outside all locks. It never waits for the loops, so a loop may call it. The
// claimant returns the cleanup failure; the result is kept stable for Close.
// Already-revoked outcomes are not failures.
func (room *Room) finishFence() error {
	if room.cancel != nil {
		room.cancel()
	}
	room.mu.Lock()
	if room.cleanupDone == nil || room.cleanupClaimed {
		room.mu.Unlock()
		return nil
	}
	room.cleanupClaimed = true
	current, done := room.cleanupTarget, room.cleanupDone
	room.cleanupTarget = session{}
	room.mu.Unlock()
	var err error
	if current.client != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), room.options.RequestTimeout)
		err = request(cleanupCtx, current.client, http.MethodDelete, "/v1/session", nil, current.handle, nil, nil)
		cancel()
		current.client.CloseIdleConnections()
		if err != nil && (terminalCause(err) != nil || isUnauthorized(err)) {
			err = nil
		}
		if err != nil {
			err = fmt.Errorf("delete Teamup session: %w", err)
		}
	}
	room.mu.Lock()
	room.cleanupResult = err
	room.mu.Unlock()
	close(done)
	return err
}

// closedErr reports why a fenced room refuses work: the typed terminal cause
// when there is one (still matching errClosed), otherwise errClosed.
func (room *Room) closedErr() error {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if !room.closed {
		return nil
	}
	if room.terminal != nil {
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
