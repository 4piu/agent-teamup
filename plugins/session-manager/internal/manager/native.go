package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/cursoracp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

const (
	codexSubjectNamespace = codex.SubjectNamespace
	onboardingText        = "Call the configured Teamup MCP room_snapshot or status tool once for this conversation, review the room's current context, then finish this onboarding turn. Do not call the continuous chat watch command; future directed tasks will be delivered separately. " + askUserInstruction
	// askUserInstruction is how a managed worker reaches the user: questions
	// are for the human user, sent as ordinary Teamup messages, never through
	// a native ask-the-user tool that nobody in the room would see.
	askUserInstruction = "When you need a decision or information from the user, send a Teamup message to the room's human member and end your turn; do not use your harness's built-in ask-the-user tool."
)

// CodexController is the exact native surface used by the first manager
// slice. It deliberately contains no generic cross-harness abstraction.
type CodexController interface {
	nativeControllerLifecycle
	Preflight(context.Context, codex.PreflightOptions) (codex.PreflightObservation, error)
	AccountContext(context.Context) (string, error)
	ListModels(context.Context) ([]codex.ModelOption, error)
	ListThreads(context.Context, string, *string) (codex.ThreadListPage, error)
	UpdateSettings(context.Context, string, string, string) (codex.SettingsObservation, error)
	Start(context.Context, codex.StartOptions) (codex.ControllerObservation, error)
	Resume(context.Context, codex.ResumeOptions) (codex.ControllerObservation, error)
	StartOnboarding(context.Context, string, string, string) (codex.Turn, error)
	WaitTurnTerminal(context.Context, string, string) (codex.Turn, error)
	Read(context.Context, string, bool) (codex.Thread, error)
	Steer(context.Context, string, string, string, string) (codex.SteerReceipt, error)
}

type ProxyLifecycle interface {
	Path() string
	WaitConnected(context.Context) error
	ArmContext(context.Context, string) error
	AwaitAttach(context.Context) (codexproxy.AttachEvidence, error)
	Drain(context.Context) (codexproxy.DrainResult, error)
	Close() error
}

// CodexControlPlane owns the binding-scoped lifecycle evidence and native
// delivery endpoints. It is opened before Codex so both paths can be embedded
// in the request-local MCP configuration, then bound exactly once to the
// observed native thread.
type CodexControlPlane interface {
	SetManagedContext(teamup.ManagedContext) error
	Lifecycle() ProxyLifecycle
	DriverPath() string
	Bind(CodexController, string) error
	Close() error
}

// CodexRuntime owns local executable resolution, process launch, and private
// request-local control IPC. Tests replace it without importing Teamup core.
type CodexRuntime interface {
	Prepare(config.Profile) (config.Profile, error)
	Launch(context.Context, RegisteredBinding, config.Profile) (CodexController, error)
	LaunchProbe(context.Context, config.Profile) (CodexCatalogProbe, error)
	OpenControl(string) (CodexControlPlane, error)
	ProxyConfig(config.Profile, string, string, string) (map[string]any, error)
}

type codexAttachPublisher interface {
	PublishAttach(config.Profile, string, CodexController) error
}

// codexNotificationObserver is optional for controller implementations, but
// every retained controller that exposes notification history is observed.
// Observation is non-destructive so request-specific notification waiters
// remain independent.
type codexNotificationObserver interface {
	NotificationCursor() uint64
	WaitNotificationAfter(context.Context, uint64) (codex.Notification, error)
}

// ClaudeController is intentionally separate from CodexController. Claude's
// managed surface is one persistent stream rather than an app-server client,
// and only the operations proven for that stream belong here.
type ClaudeController interface {
	nativeControllerLifecycle
	Submit(context.Context, string, string) (claude.Receipt, error)
	WaitResult(context.Context, string) (claude.Result, error)
	Idle() bool
	Activity() string
	// Runtime is what the native stream reported (the driver's status).
	Runtime() claude.Runtime
	WaitIdle(context.Context) error
	SessionID() string
}

// ClaudeControlPlane owns the two binding-scoped private endpoints. It is
// opened before Claude so its paths can be embedded in the request-local MCP
// configuration, then bound exactly once to the launched controller.
type ClaudeControlPlane interface {
	SetManagedContext(teamup.ManagedContext) error
	Lifecycle() ProxyLifecycle
	DriverPath() string
	Bind(ClaudeController) error
	Close() error
}

type ClaudeRuntime interface {
	Prepare(config.Profile) (config.Profile, error)
	OpenControl(string, string) (ClaudeControlPlane, error)
	ProxyConfig(config.Profile, string, string, string, string) (string, error)
	LaunchNew(context.Context, RegisteredBinding, config.Profile, string, string) (ClaudeController, error)
	LaunchResume(context.Context, RegisteredBinding, config.Profile, string, string) (ClaudeController, error)
}

type CopilotController interface {
	nativeControllerLifecycle
	Initialize(context.Context) (acp.Capabilities, error)
	NewSession(context.Context, string, []acp.MCPServer) (acp.Session, error)
	LoadSession(context.Context, string, string, []acp.MCPServer) (acp.Session, error)
	Prompt(context.Context, string, string) (acp.PromptResult, error)
	Idle() bool
	WaitIdle(context.Context) error
	Faulted() <-chan struct{}
}

type CopilotBridge interface {
	SetManagedContext(teamup.ManagedContext) error
	MCPServer() acp.MCPServer
	Bind(string, copilotbridge.PromptController) error
	AwaitAttach(context.Context) (copilotbridge.AttachEvidence, error)
	EnableDeliveries() error
	Drain(context.Context) error
	Done() <-chan struct{}
	Close(context.Context) error
}

type CopilotRuntime interface {
	Prepare(config.Profile) (config.Profile, error)
	OpenBridge(context.Context, config.Profile) (CopilotBridge, error)
	Launch(context.Context, RegisteredBinding, config.Profile) (CopilotController, error)
	LaunchProbe(context.Context, config.Profile) (CopilotCatalogProbe, error)
}

// CursorController is kept separate from CopilotController even though both
// speak ACP. Cursor has a distinct authentication step, capability envelope,
// settings surface, and exact-version policy.
type CursorController interface {
	nativeControllerLifecycle
	Initialize(context.Context) (cursoracp.Capabilities, error)
	Authenticate(context.Context) error
	NewSession(context.Context, string, []cursoracp.MCPServer) (cursoracp.Session, error)
	LoadSession(context.Context, string, string, []cursoracp.MCPServer) (cursoracp.Session, error)
	SetMode(context.Context, string, string) error
	SetModel(context.Context, string, string) error
	SetConfigOption(context.Context, string, string, string) error
	Prompt(context.Context, string, string) (cursoracp.PromptResult, error)
	Idle() bool
	WaitIdle(context.Context) error
	Faulted() <-chan struct{}
}

type CursorRuntime interface {
	Prepare(config.Profile) (config.Profile, error)
	OpenBridge(context.Context, config.Profile) (CopilotBridge, error)
	Launch(context.Context, RegisteredBinding, config.Profile) (CursorController, error)
}

// CandidateACPDescriptor is fixed by Teamup rather than supplied by project
// configuration. It keeps shared ACP lifecycle code from erasing each
// harness's identity and compatibility boundary.
type CandidateACPDescriptor struct {
	AdapterID, Version, SubjectNamespace string
	Label, ConnectorName, DisplayName    string
}

// CandidateACPRuntime owns harness-specific launch, authentication, and
// settings semantics around the common bounded ACP transport. Candidate
// runtimes are injected explicitly and are not enabled by the installed
// service until their authenticated promotion gates pass.
type CandidateACPRuntime interface {
	Descriptor() CandidateACPDescriptor
	Prepare(config.Profile) (config.Profile, error)
	OpenBridge(context.Context, config.Profile) (CopilotBridge, error)
	Launch(context.Context, RegisteredBinding, config.Profile) (CopilotController, error)
	Authenticate(context.Context, CopilotController, acp.Capabilities, config.Profile) error
	Configure(context.Context, CopilotController, CopilotBridge, config.Profile, acp.Session) (acp.Session, error)
}

type OpenCodeController interface {
	nativeControllerLifecycle
	AttachManaged(context.Context, string, teamup.ManagedContext) (managedopencode.Attachment, error)
	CreateSession(context.Context, managedopencode.CreateOptions) (managedopencode.Session, error)
	GetSession(context.Context, string) (managedopencode.Session, error)
	MoveSession(context.Context, string, string) error
	ListModels(context.Context) ([]managedopencode.ModelOption, error)
	ListSessions(context.Context, *string) (managedopencode.SessionListPage, error)
	SessionActive(context.Context, string) (bool, error)
	SwitchModel(context.Context, string, managedopencode.ModelRef) (managedopencode.Session, error)
	WaitIdle(context.Context, string) error
	DrainManaged(context.Context, string) error
}

type OpenCodeRuntime interface {
	Prepare(config.Profile) (config.Profile, error)
	Launch(context.Context, RegisteredBinding, config.Profile) (OpenCodeController, error)
	LaunchProbe(context.Context, config.Profile) (OpenCodeCatalogProbe, error)
}

type ServiceContextClient interface {
	ServiceContext(context.Context) (teamup.ServiceContext, error)
}

type NativeManager struct {
	// commandContexts cancels a running command once a control cut it off.
	commandContexts commandContexts
	// holds is the work-hold coordinator; nil without a core client.
	holds *workHolds
	// memberDetails holds a running spawn or enroll command's requested
	// member name and description until its claim is prepared, which then
	// persists them (store.ControlClaim). Keyed by command ID.
	memberDetails       sync.Map
	registrationClient  BindingRegistrationClient
	recoveryAuthorities RecoveryAuthorityClient
	// controlCore is the core's service-control surface; nil disables the
	// dismissal control path (unit tests without a core).
	controlCore    ControlCoreClient
	launchLifetime *launchLifetime
	// settles tracks the post-acquire turn-log reconcile so shutdown can stop and wait for it.
	settles settleTracker
	// launchGate spaces Claude launches; it is built from the configured gap on first use, or set by a test.
	launchGateOnce    sync.Once
	launchGate        *launchGate
	commandFlightMu   sync.Mutex
	commandFlights    map[string]*commandFlight
	restartOnce       sync.Once
	restartErr        error
	store             *store.Store
	owners            ControlOwnerClient
	processObserver   nativeprocess.Observer
	fences            PauseFenceClient
	config            config.Document
	runtime           CodexRuntime
	claudeRuntime     ClaudeRuntime
	copilotRuntime    CopilotRuntime
	cursorRuntime     CursorRuntime
	candidateRuntimes map[string]CandidateACPRuntime
	openCodeRuntime   OpenCodeRuntime
	serviceContexts   ServiceContextClient
	serviceContext    teamup.ServiceContext
	hasServiceContext bool
	mu                sync.Mutex
	serviceMu         sync.RWMutex
	// templates are the named worker templates the room last served, built
	// from its configuration; nil until the first refresh, when the profiles
	// the manager started with apply. Guarded by templatesMu.
	// watch is what the configuration watcher has confirmed; watchBackoff
	// and configWait are test seams for its pacing.
	watch             configWatchState
	watchBackoff      func(attempt int) time.Duration
	configWait        time.Duration
	templatesMu       sync.RWMutex
	templates         map[string]config.Profile
	templatesRevision string
	recoveryMu        sync.Mutex
	recoveryWait      sync.WaitGroup
	recoveryInFlight  map[string]bool
	pauseActions      map[string]*pauseActionLock
	pauseWait         sync.WaitGroup
	pauseInFlight     map[string]bool
	controls          map[string]*managedControl
	claudeControls    map[string]*managedClaudeControl
	copilotControls   map[string]*managedCopilotControl
	cursorControls    map[string]*managedCursorControl
	candidateControls map[string]*managedCandidateACPControl
	openCodeControls  map[string]*managedOpenCodeControl
	pauseDrained      map[string]bool
	// members names a direct message's author; directLocks serialize a worker's
	// submissions.
	messageBytes int64
	members      MemberDirectory
	directLocks  map[string]*sync.Mutex
	// turnReaders settle open turn records after a restart.
	turnReaders turnlog.Reconciliation
	// settling holds the settlement pass running for each Claude native session, so calls arriving during it coalesce.
	settleMu sync.Mutex
	settling map[string]*sessionSettle
	// reportSender and reconcileSignal serve the P3b reconciler.
	reportSender    ReportSender
	reconcileSignal reconcileSignal
}

type managedControl struct {
	mu               sync.Mutex
	owner            *store.ControlRelease
	exit             *nativeExitProof
	controller       CodexController
	plane            CodexControlPlane
	observeExternal  bool
	threadID         string
	workspace        string
	sandbox          string
	accountContext   string
	openTurnID       string
	activityRebuilt  bool
	activityEpoch    uint64
	activityObserver codexNotificationObserver
}

type managedClaudeControl struct {
	owner      *store.ControlRelease
	exit       *nativeExitProof
	controller ClaudeController
	plane      ClaudeControlPlane
}

type managedCopilotControl struct {
	owner      *store.ControlRelease
	exit       *nativeExitProof
	controller CopilotController
	bridge     CopilotBridge
}

type managedCursorControl struct {
	owner      *store.ControlRelease
	exit       *nativeExitProof
	controller CursorController
	bridge     CopilotBridge
}

type managedCandidateACPControl struct {
	owner      *store.ControlRelease
	exit       *nativeExitProof
	controller CopilotController
	bridge     CopilotBridge
	descriptor CandidateACPDescriptor
}

type managedOpenCodeControl struct {
	controller OpenCodeController
	owner      *store.ControlRelease
	exit       *nativeExitProof
}

func NewNativeManager(state *store.Store, document config.Document, runtime CodexRuntime) (*NativeManager, error) {
	return NewMultiHarnessManager(state, document, runtime, nil)
}

func NewMultiHarnessManager(state *store.Store, document config.Document, runtime CodexRuntime, claudeRuntime ClaudeRuntime, copilotRuntimes ...CopilotRuntime) (*NativeManager, error) {
	var copilotRuntime CopilotRuntime
	if len(copilotRuntimes) > 1 {
		return nil, errors.New("at most one Copilot runtime is allowed")
	}
	if len(copilotRuntimes) == 1 {
		copilotRuntime = copilotRuntimes[0]
	}
	return NewAllHarnessManager(state, document, runtime, claudeRuntime, copilotRuntime, nil)
}

func NewAllHarnessManager(state *store.Store, document config.Document, runtime CodexRuntime, claudeRuntime ClaudeRuntime, copilotRuntime CopilotRuntime, openCodeRuntime OpenCodeRuntime) (*NativeManager, error) {
	return NewAllHarnessManagerWithCursor(state, document, runtime, claudeRuntime, copilotRuntime, openCodeRuntime, nil)
}

// NewAllHarnessManagerWithCursor enables the fixture-complete Cursor
// candidate explicitly. The installed service continues to use
// NewAllHarnessManager until the authenticated promotion gate passes.
func NewAllHarnessManagerWithCursor(state *store.Store, document config.Document, runtime CodexRuntime, claudeRuntime ClaudeRuntime, copilotRuntime CopilotRuntime, openCodeRuntime OpenCodeRuntime, cursorRuntime CursorRuntime) (*NativeManager, error) {
	return NewAllHarnessManagerWithCandidates(state, document, runtime, claudeRuntime, copilotRuntime, openCodeRuntime, cursorRuntime)
}

// NewAllHarnessManagerWithCandidates is the explicit test/promotion seam for
// fixture-complete ACP candidates. Merely configuring a candidate profile does
// not enable it; a matching runtime must be injected by the caller.
func NewAllHarnessManagerWithCandidates(state *store.Store, document config.Document, runtime CodexRuntime, claudeRuntime ClaudeRuntime, copilotRuntime CopilotRuntime, openCodeRuntime OpenCodeRuntime, cursorRuntime CursorRuntime, candidates ...CandidateACPRuntime) (*NativeManager, error) {
	if state == nil || runtime == nil {
		return nil, errors.New("manager store and Codex runtime are required")
	}
	if err := document.Validate(); err != nil {
		return nil, err
	}
	candidateRuntimes := make(map[string]CandidateACPRuntime, len(candidates))
	for _, candidate := range candidates {
		if candidate == nil {
			return nil, errors.New("candidate ACP runtime is nil")
		}
		descriptor := candidate.Descriptor()
		if !validCandidateACPDescriptor(descriptor) {
			return nil, errors.New("candidate ACP runtime has an unrecognized descriptor")
		}
		if candidateRuntimes[descriptor.AdapterID] != nil {
			return nil, fmt.Errorf("candidate ACP runtime %q is duplicated", descriptor.AdapterID)
		}
		candidateRuntimes[descriptor.AdapterID] = candidate
	}
	return &NativeManager{
		launchLifetime:  &launchLifetime{},
		processObserver: nativeprocess.LocalObserver(),
		store:           state, config: document, runtime: runtime, claudeRuntime: claudeRuntime, copilotRuntime: copilotRuntime, cursorRuntime: cursorRuntime, openCodeRuntime: openCodeRuntime,
		candidateRuntimes: candidateRuntimes,
		controls:          make(map[string]*managedControl), claudeControls: make(map[string]*managedClaudeControl), copilotControls: make(map[string]*managedCopilotControl),
		cursorControls: make(map[string]*managedCursorControl), candidateControls: make(map[string]*managedCandidateACPControl), openCodeControls: make(map[string]*managedOpenCodeControl),
		pauseDrained:     make(map[string]bool),
		recoveryInFlight: make(map[string]bool),
	}, nil
}

func validCandidateACPDescriptor(value CandidateACPDescriptor) bool {
	want, ok := candidateACPDescriptors[value.AdapterID]
	return ok && value == want
}

func (manager *NativeManager) spawn(ctx context.Context, request SpawnRequest) (outcome service.Outcome) {
	defer manager.singleCommand(request.CommandID)()
	defer manager.holdMemberDetails(request.CommandID, request.Input.MemberDetails)()
	if manager.owners == nil {
		return failure("setup_required", "the native ownership service client is unavailable")
	}
	acquisition := nativeAcquisition{manager: manager, commandID: request.CommandID}
	if journal, found, err := manager.store.Journal(ctx, request.CommandID); err != nil {
		return failure("internal_error", "the operation journal could not be read")
	} else if found {
		return manager.replay(ctx, journal, request.InputDigest, "worker.spawn", "")
	}
	// The room's configuration must be applied up to this command, or the
	// Create fails instead of using a template the room has since changed.
	if err := manager.awaitConfig(ctx, request.CreationSequence); err != nil {
		return failure("setup_required", err.Error())
	}
	profile, selected, err := manager.selectedSpawn(request.Input)
	if err != nil {
		if errors.Is(err, errUnobservedDefaultModel) {
			return failure("setup_required", err.Error())
		}
		return failure("unsupported_configuration", err.Error())
	}
	request.Input = selected
	if profile.Adapter == config.ClaudeAdapterID {
		if manager.claudeRuntime == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.spawnClaude(ctx, request, profile)
	}
	if profile.Adapter == config.CopilotAdapterID {
		if manager.copilotRuntime == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.spawnCopilot(ctx, request, profile)
	}
	if profile.Adapter == config.CursorAdapterID {
		if manager.cursorRuntime == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.spawnCursor(ctx, request, profile)
	}
	if candidate := manager.candidateRuntimes[profile.Adapter]; candidate != nil {
		return manager.spawnCandidateACP(ctx, request, profile, candidate)
	}
	if profile.Adapter == config.OpenCodeAdapterID {
		if manager.openCodeRuntime == nil {
			return failure("setup_required", "the requested adapter is recognized but not enabled by this manager")
		}
		return manager.spawnOpenCode(ctx, request, profile)
	}
	if profile.Adapter != config.CodexAdapterID {
		return failure("setup_required", "the requested adapter is recognized but not yet enabled by this manager")
	}
	profile, err = prepareRuntime(ctx, manager.runtime, profile)
	if err != nil {
		return failure("setup_required", "the worker executables could not be resolved")
	}
	defer func() { outcome = acquisition.settleReservation(ctx, outcome) }()
	if err = acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.spawn", ProfileID: request.Input.ProfileID, AdapterID: codex.AdapterID, SubjectNamespace: codexSubjectNamespace}); err != nil {
		return storeFailure(err)
	}
	launchCtx, cancelLaunch := boundedContext(ctx, controllerStartupTimeout)
	controller, err := manager.runtime.Launch(launchCtx, acquisition.authority, profile)
	acquisition.launchError = err
	cancelLaunch()
	launchErr := err
	retained := false
	defer func() {
		if !retained && controller != nil {
			acquisition.close(controller)
		}
	}()
	if err = acquisition.captureProcess(controller); err != nil {
		return failure("process_observation_failed", err.Error())
	}
	if launchErr != nil || controller == nil {
		return failure("provider_unavailable", "Codex App Server could not be started")
	}
	if profile.ReasoningEffort == "" {
		catalogCtx, cancelCatalog := boundedContext(ctx, configurationStepTimeout)
		models, catalogErr := controller.ListModels(catalogCtx)
		cancelCatalog()
		if catalogErr != nil {
			return failure("provider_unavailable", "the Codex model catalog could not be validated before creation")
		}
		selected := false
		for _, option := range models {
			if option.Model == profile.Model {
				profile.ReasoningEffort = option.DefaultReasoningEffort
				selected = true
				break
			}
		}
		if !selected {
			return failure("unsupported_configuration", "the selected Codex model is not in the live catalog")
		}
	}

	preflightCtx, cancelPreflight := boundedContext(ctx, controllerStartupTimeout)
	preflight, err := controller.Preflight(preflightCtx, preflightOptions(profile))
	cancelPreflight()
	if err != nil {
		return preEffectOutcome(err)
	}
	snapshot, err := encodeCodexProfileSnapshot(profile, preflight.AccountContext, manager.codexNativeStore())
	if err != nil {
		return failure("internal_error", "the worker profile could not be recorded")
	}
	binding, journal, replay, err := manager.createSpawn(ctx, store.SpawnRequest{
		ReservedBindingID: acquisition.reservation.reservation.BindingID, ReservationAttempt: acquisition.reservation.attempt,
		CommandID: request.CommandID, InputDigest: request.InputDigest, ProfileID: request.Input.ProfileID,
		AdapterID: codex.AdapterID, AdapterVersion: managedAdapterVersion,
		SubjectNamespace: codexSubjectNamespace, ProfileSnapshot: snapshot,
		ServiceContext: manager.currentStoreServiceContext(),
	})
	if err != nil {
		return storeFailure(err)
	}
	if replay {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.spawn", "")
	}

	plane, err := manager.runtime.OpenControl(binding.ID)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "private connector control could not be initialized")
	}
	planeRetained := false
	defer func() {
		if !planeRetained {
			_ = plane.Close()
		}
	}()
	lifecycle := plane.Lifecycle()
	proxyConfig, err := manager.runtime.ProxyConfig(profile, binding.ID, lifecycle.Path(), plane.DriverPath())
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "setup_required", "the managed connector could not be configured")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if err = manager.store.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native creation boundary could not be recorded")
	}
	startCtx, cancelStart := boundedContext(ctx, controllerStartupTimeout)
	observation, err := controller.Start(startCtx, startOptions(profile, proxyConfig))
	cancelStart()
	if err != nil {
		return manager.finishNativeError(ctx, request.CommandID, err)
	}
	threadID := observation.Thread.ID
	persistCtx, cancelPersist := persistenceContext(ctx)
	err = manager.store.SetNativeIdentity(persistCtx, request.CommandID, codexSubjectNamespace, threadID)
	cancelPersist()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the created conversation could not be durably recorded")
	}
	if err = acquisition.recordProcess(ctx, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "process_observation_failed", err.Error())
	}
	if err = acquisition.claim(ctx, binding.ID, binding.ProfileID); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = plane.SetManagedContext(acquisition.context); err != nil {
		return manager.finishOwnershipError(ctx, request.CommandID, err)
	}
	if err = plane.Bind(controller, threadID); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the native delivery controller could not be bound to the created conversation")
	}
	connectCtx, cancelConnect := boundedContext(ctx, proxyHandshakeTimeout)
	err = lifecycle.WaitConnected(connectCtx)
	cancelConnect()
	if err != nil {
		patch := store.Patch{}
		unavailable, idle := "unavailable", "idle"
		patch.ConversationState, patch.TurnState = &unavailable, &idle
		return manager.finishFailurePatch(ctx, request.CommandID, "failed", "provider_unavailable", "the managed connector lifecycle could not be established before onboarding", patch)
	}
	armCtx, cancelArm := boundedContext(ctx, proxyHandshakeTimeout)
	err = lifecycle.ArmContext(armCtx, threadID)
	cancelArm()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "connector evidence could not be bound to the created conversation")
	}
	onboardCtx, cancelOnboard := boundedContext(ctx, onboardingTimeout)
	member, _, err := manager.onboard(onboardCtx, controller, lifecycle, request.CommandID, "native_identity_recorded", threadID, true)
	cancelOnboard()
	if err != nil {
		return manager.finishOnboardingError(ctx, request.CommandID, err)
	}
	settings := effectiveSettings(observation, preflight.AccountContext)
	if err = manager.publishAttach(profile, binding.ID, controller); err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the private Codex attach endpoint could not be published")
	}
	persistCtx, cancelPersist = persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{MemberID: &member, EffectiveSettings: &settings})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	manager.retainControl(done.ID, newManagedControl(profile, threadID, preflight.AccountContext, controller, plane, acquisition.owner, &acquisition.exit))
	retained = true
	planeRetained = true
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) mutate(ctx context.Context, request MutationRequest) service.Outcome {
	defer manager.singleCommand(request.CommandID)()
	if request.Operation == "worker.clear" || request.Operation == "worker.compact" {
		return manager.quotaControl(ctx, request)
	}
	if request.Operation == "controller.acquire" && manager.owners == nil {
		return failure("setup_required", "the native ownership service client is unavailable")
	}
	if request.Operation == "controller.pause" {
		return manager.pause(ctx, request)
	}
	if request.Operation == "controller.stop-task" {
		return manager.stopTask(ctx, request)
	}
	if request.Operation == "controller.acquire" {
		prior, err := manager.store.Get(ctx, request.Input.BindingID)
		if err != nil {
			return storeFailure(err)
		}
		if prior.PauseState == "resuming" {
			journal, found, journalErr := manager.store.Journal(ctx, request.CommandID)
			if journalErr != nil {
				return storeFailure(journalErr)
			}
			if found && journal.Operation == request.Operation && journal.BindingID == request.Input.BindingID &&
				journal.InputDigest == request.InputDigest && journal.TargetRevision == request.Input.ExpectedRevision &&
				journal.Phase == "resume_attached" && journal.Terminal == "" {
				return manager.finishPausedAcquire(ctx, request.CommandID, request.Input.BindingID)
			}
		}
		outcome := manager.mutateController(ctx, request)
		if outcome.Terminal == "succeeded" && (prior.PauseState == "paused" || prior.PauseState == "resuming") {
			return manager.finishPausedAcquire(ctx, request.CommandID, request.Input.BindingID)
		}
		return outcome
	}
	return manager.mutateController(ctx, request)
}

func (manager *NativeManager) mutateController(ctx context.Context, request MutationRequest) service.Outcome {
	if request.Operation == "controller.acquire" || request.Operation == "controller.release" {
		binding, err := manager.store.Get(ctx, request.Input.BindingID)
		if err != nil {
			return storeFailure(err)
		}
		if binding.AdapterID == claude.AdapterID {
			if manager.claudeRuntime == nil {
				return failure("setup_required", "the binding's Claude adapter is not enabled by this manager")
			}
			if request.Operation == "controller.acquire" {
				return manager.acquireClaude(ctx, request)
			}
			return manager.releaseClaude(ctx, request)
		}
		if binding.AdapterID == acp.AdapterID {
			if manager.copilotRuntime == nil {
				return failure("setup_required", "the binding's Copilot adapter is not enabled by this manager")
			}
			if request.Operation == "controller.acquire" {
				return manager.acquireCopilot(ctx, request)
			}
			return manager.releaseCopilot(ctx, request)
		}
		if binding.AdapterID == cursoracp.AdapterID {
			if manager.cursorRuntime == nil {
				return failure("setup_required", "the binding's Cursor adapter is not enabled by this manager")
			}
			if request.Operation == "controller.acquire" {
				return manager.acquireCursor(ctx, request)
			}
			return manager.releaseCursor(ctx, request)
		}
		if candidate := manager.candidateRuntimes[binding.AdapterID]; candidate != nil {
			if request.Operation == "controller.acquire" {
				return manager.acquireCandidateACP(ctx, request, candidate)
			}
			return manager.releaseCandidateACP(ctx, request, candidate)
		}
		if _, knownCandidate := candidateACPDescriptors[binding.AdapterID]; knownCandidate {
			return failure("setup_required", "the binding's candidate ACP adapter is not enabled by this manager")
		}
		if binding.AdapterID == managedopencode.AdapterID {
			if manager.openCodeRuntime == nil {
				return failure("setup_required", "the binding's OpenCode adapter is not enabled by this manager")
			}
			if request.Operation == "controller.acquire" {
				return manager.acquireOpenCode(ctx, request)
			}
			return manager.releaseOpenCode(ctx, request)
		}
	}
	switch request.Operation {
	case "controller.acquire":
		return manager.acquire(ctx, request)
	case "controller.release":
		return manager.release(ctx, request)
	default:
		return failure("unsupported_operation", "the requested operation is not supported")
	}
}

type onboardingError struct {
	err            error
	code, summary  string
	outcomeUnknown bool
}

func (failure *onboardingError) Error() string { return failure.summary }
func (failure *onboardingError) Unwrap() error { return failure.err }

func (manager *NativeManager) onboard(ctx context.Context, controller CodexController, lifecycle ProxyLifecycle, commandID, phase, threadID string, recordMember bool) (string, codex.Turn, error) {
	correlation := "teamup-onboarding:" + commandID
	if err := manager.store.RecordCorrelation(ctx, commandID, phase, "onboarding_requested", correlation); err != nil {
		return "", codex.Turn{}, &onboardingError{err: err, code: "state_unknown", summary: "the onboarding correlation could not be recorded", outcomeUnknown: true}
	}
	evidenceCtx, cancelEvidence := context.WithCancel(ctx)
	var waiters sync.WaitGroup
	defer func() { cancelEvidence(); waiters.Wait() }()
	type evidenceResult struct {
		value codexproxy.AttachEvidence
		err   error
	}
	evidenceChannel := make(chan evidenceResult, 1)
	waiters.Add(1)
	go func() {
		defer waiters.Done()
		value, acceptErr := lifecycle.AwaitAttach(evidenceCtx)
		evidenceChannel <- evidenceResult{value: value, err: acceptErr}
	}()

	record := manager.beginOnboardingRecord(ctx, commandID, threadID, correlation, onboardingText)
	turn, err := controller.StartOnboarding(ctx, threadID, correlation, onboardingText)
	if err != nil {
		native, isNative := codex.AsControllerError(err)
		record.fault(ctx, isNative && native.DefiniteNoEffect, "native_not_executed", err.Error())
		return "", codex.Turn{}, classifyOnboardingNative(err)
	}
	record.admitted(ctx, turn.ID, true)
	type terminalResult struct {
		value codex.Turn
		err   error
	}
	terminalChannel := make(chan terminalResult, 1)
	waiters.Add(1)
	go func() {
		defer waiters.Done()
		value, waitErr := controller.WaitTurnTerminal(evidenceCtx, threadID, turn.ID)
		if waitErr == nil {
			record.endedCodex(context.Background(), value)
		} else if native, isNative := codex.AsControllerError(waitErr); isNative && native.Kind == codex.ErrorTransport {
			record.ended(context.Background(), turnlog.Terminal{Disposition: turnlog.ConnectionLost, Error: native.Message})
		} else if isNative && native.Kind == codex.ErrorTimeout {
			record.deadline(evidenceCtx)
		}
		terminalChannel <- terminalResult{value: value, err: waitErr}
	}()
	var terminal codex.Turn
	var attached codexproxy.AttachEvidence
	terminalObserved, attachmentObserved := false, false
	for !terminalObserved || !attachmentObserved {
		select {
		case result := <-terminalChannel:
			if result.err != nil {
				return "", codex.Turn{}, &onboardingError{err: result.err, code: "state_unknown", summary: "the onboarding turn outcome could not be established", outcomeUnknown: true}
			}
			terminal = result.value
			terminalObserved = true
			if terminal.Status != "completed" {
				return "", terminal, &onboardingError{code: "provider_unavailable", summary: "the onboarding turn did not complete successfully"}
			}
		case result := <-evidenceChannel:
			if result.err != nil {
				return "", terminal, &onboardingError{err: result.err, code: "setup_required", summary: "the Teamup connector did not prove attachment"}
			}
			attached = result.value
			if attached.ThreadID != threadID || attached.NativeSubject != threadID {
				return "", terminal, &onboardingError{code: "context_mismatch", summary: "the connector attached to a different native conversation"}
			}
			if recordMember {
				persistCtx, cancelPersist := persistenceContext(ctx)
				err = manager.store.RecordMemberEvidence(persistCtx, commandID, attached.MemberID)
				cancelPersist()
				if err != nil {
					return "", terminal, &onboardingError{err: err, code: "state_unknown", summary: "the connector identity evidence could not be recorded", outcomeUnknown: true}
				}
			}
			attachmentObserved = true
		case <-ctx.Done():
			record.deadline(ctx)
			return "", terminal, &onboardingError{err: ctx.Err(), code: "state_unknown", summary: "the onboarding evidence deadline elapsed", outcomeUnknown: true}
		}
	}
	thread, err := controller.Read(ctx, threadID, true)
	if err != nil {
		return "", terminal, &onboardingError{err: err, code: "state_unknown", summary: "the durable onboarding state could not be read", outcomeUnknown: true}
	}
	durable, err := codex.HasDurableUserItem(thread, turn.ID, correlation)
	if err != nil || !durable || thread.Status.Type != "idle" {
		return "", terminal, &onboardingError{err: err, code: "state_unknown", summary: "durable idle onboarding could not be proven", outcomeUnknown: true}
	}
	return attached.MemberID, terminal, nil
}

func classifyOnboardingNative(err error) *onboardingError {
	if native, ok := codex.AsControllerError(err); ok {
		if native.OutcomeUnknown || !native.DefiniteNoEffect {
			return &onboardingError{err: err, code: "state_unknown", summary: "the onboarding request outcome is unknown", outcomeUnknown: true}
		}
	}
	return &onboardingError{err: err, code: "provider_unavailable", summary: "Codex rejected the onboarding request"}
}

func (manager *NativeManager) finishOnboardingError(ctx context.Context, commandID string, err error) service.Outcome {
	var onboarding *onboardingError
	if !errors.As(err, &onboarding) {
		return manager.finishFailure(ctx, commandID, "outcome_unknown", "state_unknown", "the onboarding outcome is unknown")
	}
	terminal := "failed"
	if onboarding.outcomeUnknown {
		terminal = "outcome_unknown"
	}
	return manager.finishFailure(ctx, commandID, terminal, onboarding.code, onboarding.summary)
}

func (manager *NativeManager) finishNativeError(ctx context.Context, commandID string, err error) service.Outcome {
	terminal, code, summary := classifyNativeEffect(err)
	return manager.finishFailure(ctx, commandID, terminal, code, summary)
}

func (manager *NativeManager) finishFailure(ctx context.Context, commandID, terminal, code, summary string) service.Outcome {
	return manager.finishFailurePatch(ctx, commandID, terminal, code, summary, store.Patch{})
}

func (manager *NativeManager) finishFailurePatch(ctx context.Context, commandID, terminal, code, summary string, patch store.Patch) service.Outcome {
	persistCtx, cancelPersist := persistenceContext(ctx)
	defer cancelPersist()
	if terminal == "failed" {
		journal, found, err := manager.store.Journal(persistCtx, commandID)
		if err != nil {
			return terminalPersistenceFailure(err)
		}
		if found && journal.Operation == "worker.clear" {
			binding, err := manager.store.Get(persistCtx, journal.BindingID)
			if err != nil {
				return terminalPersistenceFailure(err)
			}
			// Only ClearConversation enters starting, after proving the old
			// controller absent and durably clearing its native identity.
			// That boundary succeeded; a definite restart refusal cannot undo it.
			if binding.ControllerState == "starting" {
				patch.ClearRestartFailure = &store.ClearRestartFailure{Code: code, Detail: summary}
				applyFailureProjection(&patch, code)
				done, err := manager.store.Complete(persistCtx, commandID, "succeeded", patch)
				if err != nil {
					return terminalPersistenceFailure(err)
				}
				return service.Outcome{Terminal: "succeeded", Result: store.ClearResult{PublicBinding: done.Projection(), Cleared: true, RestartFailure: patch.ClearRestartFailure}}
			}
		}
	}
	patch.FailureCode = code
	patch.FailureSummary = summary
	applyFailureProjection(&patch, code)
	if _, err := manager.store.Complete(persistCtx, commandID, terminal, patch); err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: terminal, Code: code, Summary: summary}
}

func terminalPersistenceFailure(err error) service.Outcome {
	return service.Outcome{Fatal: fmt.Errorf("persist manager terminal evidence: %w", err)}
}

func applyFailureProjection(patch *store.Patch, code string) {
	availability := "unknown"
	switch code {
	case "busy", "turn_active":
		availability = "busy"
	case "setup_required", "auth_required", "quota_exhausted", "provider_unavailable", "context_mismatch", "unverified":
		availability = code
	}
	if patch.AvailabilityCode == nil {
		patch.AvailabilityCode = &availability
	}
	if patch.ConversationState == nil && (code == "auth_required" || code == "context_mismatch") {
		unavailable := "unavailable"
		patch.ConversationState = &unavailable
	}
}

func (manager *NativeManager) replay(ctx context.Context, journal store.Journal, digest, operation, bindingID string) service.Outcome {
	binding, err := manager.store.Get(ctx, journal.BindingID)
	if err != nil {
		return failure("internal_error", "the replay binding could not be read")
	}
	return manager.replayBinding(binding, journal, digest, operation, bindingID)
}

func (manager *NativeManager) replayBinding(binding store.Binding, journal store.Journal, digest, operation, bindingID string) service.Outcome {
	if journal.InputDigest != digest || journal.Operation != operation || (bindingID != "" && journal.BindingID != bindingID) {
		return failure("invalid_command", "the command identity conflicts with an earlier operation")
	}
	if journal.Terminal == "" {
		return failure("state_unknown", "the earlier operation is awaiting reconciliation")
	}
	switch journal.Terminal {
	case "succeeded":
		if journal.Operation == "worker.clear" {
			var result store.ClearResult
			if json.Unmarshal(journal.Result, &result) == nil && result.BindingID != "" && result.RestartFailure != nil {
				return service.Outcome{Terminal: "succeeded", Result: result}
			}
		}
		if journal.Operation == "worker.compact" {
			var result any
			if err := json.Unmarshal(journal.Result, &result); err != nil {
				return failure("internal_error", "the recorded compaction result is invalid")
			}
			return service.Outcome{Terminal: "succeeded", Result: result}
		}
		var projection store.PublicBinding
		if len(journal.Result) == 0 || json.Unmarshal(journal.Result, &projection) != nil || projection.BindingID == "" {
			return failure("internal_error", "the recorded operation result is invalid")
		}
		return service.Outcome{Terminal: "succeeded", Result: projection}
	case "failed", "outcome_unknown":
		return service.Outcome{Terminal: journal.Terminal, Code: journal.FailureCode, Summary: journal.FailureSummary}
	default:
		return failure("internal_error", "the recorded operation terminal is invalid")
	}
}

func preflightOptions(profile config.Profile) codex.PreflightOptions {
	return codex.PreflightOptions{CWD: profile.Workspace, Model: profile.Model, ReasoningEffort: profile.ReasoningEffort}
}

func startOptions(profile config.Profile, proxyConfig map[string]any) codex.StartOptions {
	return codex.StartOptions{CWD: profile.Workspace, Model: profile.Model, ReasoningEffort: profile.ReasoningEffort, Sandbox: profile.Sandbox, Config: proxyConfig, BaseInstructions: profile.BaseInstructions}
}

func resumeOptions(profile config.Profile, threadID string, proxyConfig map[string]any) codex.ResumeOptions {
	// Exact resume never reapplies creation or requested model/effort intent.
	return codex.ResumeOptions{ThreadID: threadID, CWD: profile.Workspace, Sandbox: profile.Sandbox, Config: proxyConfig}
}

func effectiveSettings(observation codex.ControllerObservation, account string) store.Settings {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	model, sandbox, accountContext := observation.Model, observation.Sandbox, account
	settings := store.Settings{Model: textPointer(model), Sandbox: textPointer(sandbox), AccountContext: textPointer(accountContext), ObservedAt: &now}
	if observation.ReasoningEffort != nil {
		value := *observation.ReasoningEffort
		settings.ReasoningEffort = &value
	}
	return settings
}

func newManagedControl(profile config.Profile, threadID, account string, controller CodexController, plane CodexControlPlane, owner *store.ControlRelease, exit *nativeExitProof) *managedControl {
	return &managedControl{
		owner: owner, exit: exit, controller: controller, plane: plane, observeExternal: profile.AllowExternalClients,
		threadID: threadID, workspace: profile.Workspace, sandbox: profile.Sandbox, accountContext: account,
		activityRebuilt: true,
	}
}

func (manager *NativeManager) publishAttach(profile config.Profile, bindingID string, controller CodexController) error {
	if !profile.AllowExternalClients {
		return nil
	}
	publisher, ok := manager.runtime.(codexAttachPublisher)
	if !ok {
		return errors.New("the configured Codex runtime cannot publish an attach endpoint")
	}
	return publisher.PublishAttach(profile, bindingID, controller)
}

type profileSnapshot struct {
	config.Profile
	AccountContext string `json:"account_context"`
	// NativeStore is the exact native store the binding was created against
	// (Codex: its CODEX_HOME). Reconciliation reads only that store; a
	// snapshot without it cannot be reconciled.
	NativeStore string `json:"native_store,omitempty"`
	// NativeLocation is the OpenCode session's location directory at
	// creation; a cleanup serve runs there (B4).
	NativeLocation string `json:"native_location,omitempty"`
}

// encodeCodexProfileSnapshot records a binding's profile with the exact
// durable native store it was created against (Codex or OpenCode).
func encodeCodexProfileSnapshot(profile config.Profile, account, nativeStore string) (json.RawMessage, error) {
	encoded, err := encodeProfileSnapshot(profile, account)
	if err != nil || nativeStore == "" {
		return encoded, err
	}
	var snapshot profileSnapshot
	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		return nil, err
	}
	snapshot.NativeStore = nativeStore
	if profile.Adapter == config.OpenCodeAdapterID {
		snapshot.NativeLocation = profile.Workspace
	}
	return json.Marshal(snapshot)
}

// openCodeNativeStore is the durable OpenCode data directory the runtime
// launches against now, or empty when the runtime cannot name it.
func (manager *NativeManager) openCodeNativeStore() string {
	if scoped, ok := manager.openCodeRuntime.(interface{ NativeStore() string }); ok && manager.openCodeRuntime != nil {
		return scoped.NativeStore()
	}
	return ""
}

// codexNativeStore is the store the Codex runtime launches against now, or
// empty when the runtime cannot name it.
func (manager *NativeManager) codexNativeStore() string {
	if scoped, ok := manager.runtime.(interface{ NativeStore() string }); ok && manager.runtime != nil {
		return scoped.NativeStore()
	}
	return ""
}

func encodeProfileSnapshot(profile config.Profile, account string) (json.RawMessage, error) {
	// A selected core is room-owned. Keep its stable relative location so a
	// moved .teamup resolves the current binary, while explicit external harness
	// and manager paths remain exact and fail visibly if no longer available.
	if profile.Workspace != "" && profile.TeamupBinary == filepath.Join(profile.Workspace, projectCoreRelativePath) {
		profile.TeamupBinary = projectCoreRelativePath
	}
	return json.Marshal(profileSnapshot{Profile: profile, AccountContext: account})
}

func decodeProfileSnapshot(raw json.RawMessage) (config.Profile, string, error) {
	var snapshot profileSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Profile.Adapter != config.CodexAdapterID {
		return config.Profile{}, "", errors.New("invalid stored profile snapshot")
	}
	return snapshot.Profile, snapshot.AccountContext, nil
}

func preEffectOutcome(err error) service.Outcome {
	if preflight, ok := codex.AsPreflightError(err); ok {
		return failure(string(preflight.Code), preflight.Summary)
	}
	if native, ok := codex.AsControllerError(err); ok {
		return failure("provider_unavailable", fmt.Sprintf("Codex preflight %s failed (%s)", native.Method, native.Kind))
	}
	return failure("provider_unavailable", "Codex preflight could not be completed")
}

func classifyNativeEffect(err error) (string, string, string) {
	if native, ok := codex.AsControllerError(err); ok {
		if native.Kind == codex.ErrorBusy && native.DefiniteNoEffect {
			return "failed", "busy", "the native conversation already has an active controller"
		}
		if native.OutcomeUnknown || !native.DefiniteNoEffect {
			return "outcome_unknown", "state_unknown", "the native operation outcome is unknown"
		}
	}
	return "failed", "provider_unavailable", "Codex rejected the native operation before effect"
}

func storeFailure(err error) service.Outcome {
	var replay *reservationReplay
	if errors.As(err, &replay) {
		return replay.outcome
	}
	var registration *registrationFailure
	if errors.As(err, &registration) {
		return registrationOutcome(registration)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return failure("binding_not_found", "the requested binding does not exist")
	case errors.Is(err, store.ErrRevision):
		return failure("revision_conflict", "the binding revision has changed")
	case errors.Is(err, store.ErrReserved):
		return failure("state_unknown", "another binding operation is already in progress")
	case errors.Is(err, store.ErrUnsafeState):
		return failure("state_unknown", "the binding state does not permit this operation")
	case errors.Is(err, store.ErrAlreadyAcquired):
		return failure("already_acquired", "the binding already has a managed controller")
	case errors.Is(err, store.ErrCommandConflict):
		return failure("invalid_command", "the command identity conflicts with an earlier operation")
	case errors.Is(err, store.ErrIdentity):
		return failure("context_mismatch", "the native conversation identity conflicts with another binding")
	case errors.Is(err, store.ErrWorkerRemoving):
		return failure("worker_removing", "the worker is being removed")
	default:
		return failure("internal_error", "the binding operation failed")
	}
}
