package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

const (
	MaxBootstrapBytes = 64 << 10
	// MaxServiceBootstrapBytes bounds a service's bootstrap document: the
	// ordinary document plus bundle templates, folder templates, and plugin
	// settings. Encoding may escape one byte to six (for example, '<').
	MaxServiceBootstrapBytes = MaxBootstrapBytes + 3*6*configprovider.MaxJSONSectionBytes
	DefaultPluginStopGrace   = 2 * time.Second
	defaultBootstrapTimeout  = 2 * time.Second
	bootstrapFDEnvironment   = "TEAMUP_BOOTSTRAP_FD"
	maxUnexpectedRestarts    = 3
	recoveryResetAfter       = time.Minute
)

var (
	ErrProcessAlreadyRunning = errors.New("plugin process is already running")
	ErrProcessNotRunning     = errors.New("plugin process is not running")
	ErrProcessHostDraining   = errors.New("plugin process host is draining")
	// ErrPluginBusy refuses a request while another transition of the same
	// plugin is in flight. Requests are never queued.
	ErrPluginBusy = errors.New("plugin lifecycle transition is in flight")
	// ErrStopUnconfirmed means the previous process may still be running, so
	// nothing was started in its place.
	ErrStopUnconfirmed = errors.New("plugin process stop is unconfirmed")
	// ErrLaunchValidation wraps a refusal of the selected bundle before any
	// running process was touched.
	ErrLaunchValidation = errors.New("selected plugin bundle failed validation")
)

// BusyError names the transition that made a request busy.
type BusyError struct{ Transition string }

func (err *BusyError) Error() string {
	return fmt.Sprintf("plugin lifecycle transition is in flight: %s", err.Transition)
}

func (err *BusyError) Is(target error) bool { return target == ErrPluginBusy }

// RuntimeReasonStopUnconfirmed explains a service left stopping because its
// process was not proven gone.
const RuntimeReasonStopUnconfirmed = "stop_unconfirmed"

type RuntimeState string

const (
	RuntimeNotStarted RuntimeState = "not_started"
	RuntimeStarting   RuntimeState = "starting"
	RuntimeRunning    RuntimeState = "running"
	RuntimeStopping   RuntimeState = "stopping"
	RuntimeExited     RuntimeState = "exited"
)

// ProcessStatus deliberately excludes the OS PID, entrypoint arguments, and
// service credential. Process ownership is proven only by retained handles.
type ProcessStatus struct {
	PluginID     string       `json:"plugin_id"`
	ServiceID    string       `json:"service_id"`
	SessionID    string       `json:"session_id,omitempty"`
	State        RuntimeState `json:"state"`
	StartedAt    *time.Time   `json:"started_at,omitempty"`
	ExitedAt     *time.Time   `json:"exited_at,omitempty"`
	LastFailure  string       `json:"last_failure,omitempty"`
	Version      string       `json:"version,omitempty"`
	ManifestPath string       `json:"manifest_path,omitempty"`
	ExpectedStop bool         `json:"-"`
	// RuntimeReason qualifies State; it is reported on PluginStatus only.
	RuntimeReason string `json:"-"`
}

type HostConfig struct {
	// BeforeStart loads settings for a newly selected bundle before launch.
	BeforeStart        func(string) error
	OnHostSessionEnded func(hostID, sessionID string)
	ProjectID          string
	SocketPath         string
	StopGrace          time.Duration
	BootstrapTimeout   time.Duration
	Now                func() time.Time
	SchemaProblem      func(bundleID string) (string, bool)
}

// Host owns only processes that it started. It never persists or reconstructs
// a PID and never supervises an independently launched process.
type Host struct {
	beforeStart      func(string) error
	schemaProblem    func(string) (string, bool)
	schemaBlocked    map[string]bool
	repository       *ProjectRepository
	projectID        string
	socketPath       string
	stopGrace        time.Duration
	bootstrapTimeout time.Duration
	now              func() time.Time
	startCommand     func(*exec.Cmd) error
	// afterRecoveryStart is a package-test scheduling seam. Production leaves
	// it nil; it has no authority over process or bundle selection.
	afterRecoveryStart func()
	// afterLaunchCapture and terminateProcess are package-test seams for a
	// selection change after capture and a kill that never takes effect.
	afterLaunchCapture func()
	terminateProcess   func(*exec.Cmd) error
	// afterServiceChangeAdmission is a package-test scheduling seam. Production
	// leaves it nil; it runs after a bucket debit and before repository commit.
	afterServiceChangeAdmission func()

	lifecycleMu sync.Mutex
	mu          sync.Mutex
	draining    bool
	// transitions marks a plugin whose start, restart, enable, disable or
	// recovery is in flight. It is taken without waiting; lifecycleMu still
	// serializes execution.
	transitions      map[string]string
	processes        map[string]*ownedProcess
	last             map[string]ProcessStatus
	recoveryAttempts map[string]int
	recoveryPending  map[string]bool
	recoveryEpoch    map[string]uint64
	// changeBuckets is read and written only while repository.mu is held. That
	// lock spans admission through the service-resource commit or refund.
	changeBuckets map[string]serviceChangeBucket
}

type ownedProcess struct {
	identity           localruntime.ProcessIdentity
	pluginID           string
	serviceID          string
	sessionID          string
	launchID           string
	cmd                *exec.Cmd
	done               chan struct{}
	waitErr            error
	state              RuntimeState
	startedAt          time.Time
	stopReason         string
	runtimeReason      string
	operations         []Operation
	publishedResources []PublishedResource
	publication        *ServicePublication
	version            string
	manifestPath       string
	diagnostics        *serviceLog
}

type bootstrapDocument struct {
	ProtocolVersion     int    `json:"protocol_version"`
	ProjectID           string `json:"project_id"`
	SocketPath          string `json:"socket_path"`
	PluginID            string `json:"plugin_id"`
	ServiceID           string `json:"service_id"`
	ConfigPath          string `json:"config_path,omitempty"`
	DataPath            string `json:"data_path"`
	SessionHandle       string `json:"session_handle"`
	ExpiresAt           string `json:"expires_at"`
	HeartbeatIntervalMS int64  `json:"heartbeat_interval_ms"`
	// MaxMessageBytes is the project's max_message_bytes, which the session
	// manager applies to a direct message's text. It is fixed for the life of
	// the server, so the launch carries it.
	MaxMessageBytes int64 `json:"max_message_bytes,omitempty"`
	// Config is the room's configuration revision and the sections the plugin
	// uses. Only the session manager reads it at launch; other plugins decode
	// their bootstrap strictly and learn their config from the service context.
	Config *PluginConfig `json:"config,omitempty"`
}

// encodeServiceBootstrap marshals a service's bootstrap document within its
// derived bound.
func encodeServiceBootstrap(document bootstrapDocument) ([]byte, error) {
	payload, err := json.Marshal(document)
	if err != nil || len(payload) == 0 || len(payload) > MaxServiceBootstrapBytes {
		return nil, errors.New("plugin bootstrap document exceeds its bound")
	}
	return payload, nil
}

// bootstrapMessageLimit is the message size limit a launch carries: only the
// session manager reads it, and other plugins decode their bootstrap strictly.
func bootstrapMessageLimit(pluginID string, limits settings.Settings) int64 {
	if pluginID != SessionManagerPluginID {
		return 0
	}
	return limits.MaxMessageBytes
}

func NewHost(repository *ProjectRepository, config HostConfig) (*Host, error) {
	if repository == nil {
		return nil, errors.New("plugin process host requires a project repository")
	}
	if repository.store.ProjectID() != config.ProjectID || config.SocketPath == "" {
		return nil, errors.New("plugin process host requires matching project and socket identity")
	}
	if config.OnHostSessionEnded != nil {
		repository.mu.Lock()
		repository.onHostSessionEnded = config.OnHostSessionEnded
		repository.mu.Unlock()
	}
	if config.StopGrace == 0 {
		config.StopGrace = DefaultPluginStopGrace
	}
	if config.BootstrapTimeout == 0 {
		config.BootstrapTimeout = defaultBootstrapTimeout
	}
	if config.StopGrace <= 0 || config.BootstrapTimeout <= 0 {
		return nil, errors.New("plugin process host timeouts must be positive")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &Host{
		repository: repository, projectID: config.ProjectID, socketPath: config.SocketPath,
		stopGrace: config.StopGrace, bootstrapTimeout: config.BootstrapTimeout, now: config.Now,
		startCommand:     func(command *exec.Cmd) error { return command.Start() },
		terminateProcess: terminateOwnedProcess,
		processes:        make(map[string]*ownedProcess), last: make(map[string]ProcessStatus),
		recoveryAttempts: make(map[string]int), recoveryPending: make(map[string]bool),
		recoveryEpoch: make(map[string]uint64), transitions: make(map[string]string),
		changeBuckets: make(map[string]serviceChangeBucket), beforeStart: config.BeforeStart, schemaProblem: config.SchemaProblem, schemaBlocked: map[string]bool{},
	}, nil
}

// beginTransition marks a plugin's transition in flight, or refuses at once
// when another one is. The returned function clears the mark.
func (host *Host) beginTransition(pluginID, transition string) (func(), error) {
	host.mu.Lock()
	defer host.mu.Unlock()
	if current := host.transitions[pluginID]; current != "" {
		return nil, &BusyError{Transition: current}
	}
	host.transitions[pluginID] = transition
	return func() {
		host.mu.Lock()
		delete(host.transitions, pluginID)
		host.mu.Unlock()
	}, nil
}

// Start launches one explicit launch. The child is considered running
// only after its complete bootstrap document has been written and the secret
// bearing descriptor has been closed in the parent.
func (host *Host) Start(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	if err := host.repository.authorizeOperatorCurrent(ctx, actor); err != nil {
		return ProcessStatus{}, err
	}
	release, err := host.beginTransition(pluginID, "start")
	if err != nil {
		return ProcessStatus{}, err
	}
	defer release()
	if host.beforeStart != nil {
		if err := host.beforeStart(pluginID); err != nil {
			return ProcessStatus{}, err
		}
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	host.cancelRecovery(pluginID)
	return host.requestedLaunch(ctx, pluginID, "")
}

// Restart applies the bundle selected now. It also restarts a failed service.
func (host *Host) Restart(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	if err := host.repository.authorizeOperatorCurrent(ctx, actor); err != nil {
		return ProcessStatus{}, err
	}
	release, err := host.beginTransition(pluginID, "restart")
	if err != nil {
		return ProcessStatus{}, err
	}
	defer release()
	if host.beforeStart != nil {
		if err := host.beforeStart(pluginID); err != nil {
			return ProcessStatus{}, err
		}
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	host.cancelRecovery(pluginID)
	return host.requestedLaunch(ctx, pluginID, "operator_restart")
}

// requestedLaunch is an owner's start or restart. It captures and validates
// the selected bundle before touching a running process, stops that process
// with proof that it is gone, and only then makes the captured bundle the
// launched one and starts it. A refused validation leaves the old process
// running; an unconfirmed stop starts nothing; a failed start stays failed on
// the new bundle and never falls back to the old one. With an empty stopCode
// a running process is not stopped and the launch is refused.
func (host *Host) requestedLaunch(ctx context.Context, pluginID, stopCode string) (ProcessStatus, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return ProcessStatus{}, fmt.Errorf("plugin ID: %w", err)
	}
	host.mu.Lock()
	_, running := host.processes[pluginID]
	draining := host.draining
	host.mu.Unlock()
	if draining {
		return ProcessStatus{}, ErrProcessHostDraining
	}
	if running && stopCode == "" {
		return ProcessStatus{}, ErrProcessAlreadyRunning
	}
	pin, err := host.repository.captureSelectedPin(ctx, pluginID)
	if err != nil {
		return ProcessStatus{}, fmt.Errorf("%w: %w", ErrLaunchValidation, err)
	}
	if host.afterLaunchCapture != nil {
		host.afterLaunchCapture()
	}
	if stopCode != "" {
		if status, err := host.stopProven(ctx, pluginID, stopCode); err != nil {
			return status, err
		}
	}
	host.repository.replacePin(pluginID, pin)
	return host.startSerialized(ctx, pluginID, LaunchRequested)
}

// stopProven stops a running process and reports success only when it has
// exited and been reaped. Otherwise the process stays stopping with reason
// stop_unconfirmed and ErrStopUnconfirmed is returned.
func (host *Host) stopProven(ctx context.Context, pluginID, code string) (ProcessStatus, error) {
	host.mu.Lock()
	process := host.processes[pluginID]
	host.mu.Unlock()
	if process == nil {
		return host.RuntimeStatus(pluginID), nil
	}
	status, err := host.stopLaunch(ctx, process, code)
	select {
	case <-process.done:
		return status, err
	default:
	}
	host.mu.Lock()
	current := host.processes[pluginID] == process
	host.mu.Unlock()
	if !current {
		// Only the wait callback removes a process, and it closes done right
		// after: the process has been reaped.
		<-process.done
		return host.RuntimeStatus(pluginID), err
	}
	return host.RuntimeStatus(pluginID), errors.Join(ErrStopUnconfirmed, err)
}

func (host *Host) Statuses(ctx context.Context) ([]PluginStatus, error) {
	statuses, err := host.repository.Statuses(ctx)
	if err != nil {
		return nil, err
	}
	for index := range statuses {
		host.overlayRuntime(&statuses[index])
	}
	return statuses, nil
}

func (host *Host) Status(ctx context.Context, pluginID string) (PluginStatus, error) {
	status, err := host.repository.Status(ctx, pluginID)
	if err != nil {
		return PluginStatus{}, err
	}
	host.overlayRuntime(&status)
	return status, nil
}

func (host *Host) Enable(
	ctx context.Context,
	actor session.Session,
	pluginID string,
	request EnableRequest,
) (EnablementResult, error) {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	release, err := host.beginTransition(pluginID, "enable")
	if err != nil {
		return EnablementResult{}, err
	}
	defer release()
	observed := host.RuntimeStatus(pluginID)
	if host.beforeStart != nil && observed.State != RuntimeRunning && observed.State != RuntimeStarting && observed.State != RuntimeStopping {
		if err := host.beforeStart(pluginID); err != nil {
			return EnablementResult{}, err
		}
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	prior := host.RuntimeStatus(pluginID)
	result, err := host.repository.Enable(ctx, actor, pluginID, request)
	if err != nil {
		return result, err
	}
	// A redundant enable of a running service has no process effect; a newer
	// selection then shows as a pending update that Restart applies.
	if result.Enablement.ComponentKind != ComponentService || prior.State == RuntimeRunning ||
		prior.State == RuntimeStarting || prior.State == RuntimeStopping {
		return result, nil
	}
	host.cancelRecovery(pluginID)
	if _, startErr := host.requestedLaunch(ctx, pluginID, ""); startErr != nil {
		result.StartFailure = startErr.Error()
		host.mu.Lock()
		if host.processes[pluginID] == nil {
			host.last[pluginID] = ProcessStatus{
				PluginID: pluginID, ServiceID: result.Enablement.ServiceID,
				State: RuntimeNotStarted, LastFailure: "start_failed",
			}
		}
		host.mu.Unlock()
	}
	return result, nil
}

func (host *Host) Disable(ctx context.Context, actor session.Session, pluginID string) (EnablementResult, error) {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	release, err := host.beginTransition(pluginID, "disable")
	if err != nil {
		return EnablementResult{}, err
	}
	defer release()
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	result, err := host.repository.Disable(ctx, actor, pluginID)
	if err != nil {
		return result, err
	}
	host.cancelRecovery(pluginID)
	_, stopErr := host.stopIfRunning(ctx, pluginID, "plugin_disabled")
	return result, stopErr
}

func (host *Host) startSerialized(ctx context.Context, pluginID string, purpose LaunchPurpose) (ProcessStatus, error) {
	if host.schemaProblem != nil {
		if problem, blocked := host.schemaProblem(pluginID); blocked {
			host.mu.Lock()
			host.schemaBlocked[pluginID] = true
			host.mu.Unlock()
			log.Printf("teamup: warning: %s", problem)
			return ProcessStatus{}, errors.New(problem)
		}
	}

	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return ProcessStatus{}, fmt.Errorf("plugin ID: %w", err)
	}
	var status ProcessStatus
	host.mu.Lock()
	if host.draining {
		host.mu.Unlock()
		return ProcessStatus{}, ErrProcessHostDraining
	}
	if _, exists := host.processes[pluginID]; exists {
		host.mu.Unlock()
		return ProcessStatus{}, ErrProcessAlreadyRunning
	}
	host.mu.Unlock()

	bootstrap, err := host.repository.IssueServiceSession(ctx, pluginID, purpose)
	if err != nil {
		if errors.Is(err, ErrServiceSessionConflict) {
			return ProcessStatus{}, ErrProcessAlreadyRunning
		}
		return ProcessStatus{}, err
	}
	if err := ensurePluginConfigActive(host.repository.registry.root, pluginID, bootstrap.ConfigPath); err != nil {
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "config_unavailable")
		return ProcessStatus{}, fmt.Errorf("prepare plugin configuration directory: %w", err)
	}
	document := bootstrapDocument{
		ProtocolVersion: PluginProtocolVersion, ProjectID: host.projectID, SocketPath: host.socketPath,
		PluginID: bootstrap.PluginID, ServiceID: bootstrap.ServiceID,
		ConfigPath:          bootstrap.ConfigPath,
		DataPath:            bootstrap.ConfigPath,
		SessionHandle:       string(bootstrap.Issued.Handle),
		ExpiresAt:           bootstrap.Issued.Session.ExpiresAt.UTC().Format(time.RFC3339Nano),
		HeartbeatIntervalMS: host.repository.serviceSessions.HeartbeatRecommendation().Milliseconds(),
	}
	document.MaxMessageBytes = bootstrapMessageLimit(bootstrap.PluginID, host.repository.Settings())
	if bootstrap.PluginID == SessionManagerPluginID {
		document.Config = host.repository.config(bootstrap.PluginID)
	}
	payload, err := encodeServiceBootstrap(document)
	if err != nil {
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "bootstrap_invalid")
		return ProcessStatus{}, err
	}
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "bootstrap_pipe_failed")
		return ProcessStatus{}, fmt.Errorf("create plugin bootstrap pipe: %w", err)
	}
	defer writePipe.Close()
	diagnostics, logErr := openServiceLog(host.repository.registry.root, pluginID)
	if logErr != nil {
		// A failed diagnostic destination must not stop the service. The shared
		// writer refuses unsafe paths, reports the first failed line, and retries.
		diagnostics = &serviceLog{path: filepath.Join(host.repository.registry.root, ".teamup", "logs", "plugins", pluginID+".stderr.log")}
	}
	if diagnostics.writer != nil {
		diagnostics.writer.Close()
	}
	diagnostics.writer = logrotate.New(diagnostics.path, func() logrotate.Policy {
		s := host.repository.Settings()
		return logrotate.Policy{MaxBytes: s.LogMaxBytes, Keep: int(s.LogKeep)}
	}, os.Stderr)
	started := false
	defer func() {
		if !started {
			_ = diagnostics.Close()
		}
	}()
	command := exec.Command(bootstrap.Entrypoint.Executable, bootstrap.Entrypoint.Arguments...)
	command.Env = bootstrapEnvironment(os.Environ())
	command.Stderr, command.WaitDelay = diagnostics, host.stopGrace
	if err := parentexit.Inherit(command, readPipe, bootstrapFDEnvironment); err != nil {
		readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "process_start_failed")
		return ProcessStatus{}, err
	}
	configureOwnedProcess(command)
	parentPipe, err := parentexit.Attach(command)
	if err != nil {
		readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "process_start_failed")
		return ProcessStatus{}, err
	}
	defer func() {
		if !started {
			parentPipe.Close()
		}
	}()

	var launchBytes [16]byte
	if _, err := io.ReadFull(rand.Reader, launchBytes[:]); err != nil {
		_ = readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "launch_id_failed")
		return ProcessStatus{}, fmt.Errorf("generate launch ID: %w", err)
	}
	launchID := hex.EncodeToString(launchBytes[:])
	host.mu.Lock()
	if host.draining {
		host.mu.Unlock()
		readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "host_draining")
		return ProcessStatus{}, ErrProcessHostDraining
	}
	if _, exists := host.processes[pluginID]; exists {
		host.mu.Unlock()
		readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "start_conflict")
		return ProcessStatus{}, ErrProcessAlreadyRunning
	}
	if err := parentexit.StartOwned(command, parentPipe, false, host.startCommand); err != nil {
		host.mu.Unlock()
		readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(
			context.WithoutCancel(ctx), bootstrap.ServiceID, bootstrap.Issued.Session.ID, "process_start_failed",
		)
		return ProcessStatus{}, fmt.Errorf("start plugin process: %w", err)
	}
	started = true
	parentPipe.Started()
	identity, _ := localruntime.IdentifyProcess(command.Process.Pid)
	process := &ownedProcess{
		pluginID: pluginID, serviceID: bootstrap.ServiceID, sessionID: bootstrap.Issued.Session.ID,
		launchID: launchID, cmd: command, identity: identity, done: make(chan struct{}), state: RuntimeStarting,
		startedAt:          host.now().UTC(),
		operations:         cloneOperations(bootstrap.Operations),
		publishedResources: append([]PublishedResource(nil), bootstrap.PublishedResources...),
		version:            bootstrap.Version, manifestPath: bootstrap.ManifestPath,
		diagnostics: diagnostics,
	}
	host.processes[pluginID] = process
	host.mu.Unlock()
	readPipe.Close()
	go host.wait(process, parentPipe)

	writeDone := make(chan error, 1)
	go func() {
		writeErr := writeAll(writePipe, payload)
		closeErr := writePipe.Close()
		writeDone <- errors.Join(writeErr, closeErr)
	}()
	timer := time.NewTimer(host.bootstrapTimeout)
	defer timer.Stop()
	select {
	case err = <-writeDone:
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = errors.New("plugin bootstrap write timed out")
	}
	if err != nil {
		_ = writePipe.Close()
		host.mu.Lock()
		if host.processes[pluginID] == process {
			process.state = RuntimeStopping
			process.stopReason = "bootstrap_failed"
		}
		host.mu.Unlock()
		killErr := terminateOwnedProcess(process.cmd)
		_ = host.waitAfterKill(ctx, process, killErr)
		return ProcessStatus{}, fmt.Errorf("write plugin bootstrap: %w", err)
	}

	host.mu.Lock()
	if current := host.processes[pluginID]; current != nil && current.launchID == process.launchID {
		if process.state == RuntimeStarting {
			process.state = RuntimeRunning
		}
		status = host.processStatusLocked(process, time.Time{}, "")
		host.last[pluginID] = status
	} else {
		status = host.last[pluginID]
	}
	host.mu.Unlock()
	if status.State == RuntimeExited {
		return status, errors.New("plugin process exited during bootstrap")
	}
	if status.State != RuntimeRunning {
		return status, errors.New("plugin process stopped during bootstrap")
	}
	return status, nil
}

// Services without packaged defaults still need a private conventional
// directory for their own state. Create only the known project-owned path;
// never follow an existing symlink or loosen an existing directory.
func ensurePluginConfigActive(projectRoot, pluginID, configPath string) error {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return err
	}
	state := filepath.Join(projectRoot, ".teamup")
	active := filepath.Join(state, "data", "plugins", pluginID)
	if configPath != active {
		return errors.New("plugin configuration path differs from the selected project directory")
	}
	info, err := os.Stat(state)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("project state %s must be a directory", state)
	}
	for _, directory := range []string{filepath.Join(state, "data"), filepath.Dir(active), active} {
		if err := project.MakePrivateDirectoryIfAbsent(directory); err != nil {
			return err
		}
	}
	return nil
}

// bootstrapEnvironment gives a service plugin a clean, predictable
// environment: locale, time zone, home and XDG directories, PATH, and the
// Claude, Codex and Copilot store overrides, plus the bootstrap descriptor.
// Passing the rest of the core's environment would make plugin behaviour depend on
// how the core happened to be started.
func bootstrapEnvironment(environment []string) []string {
	allowed := map[string]struct{}{
		"HOME": {}, "PATH": {}, "LANG": {}, "LC_ALL": {}, "LC_CTYPE": {}, "TZ": {}, "TMPDIR": {},
		"CLAUDE_CONFIG_DIR": {}, "CODEX_HOME": {}, "COPILOT_HOME": {},
		"XDG_CONFIG_HOME": {}, "XDG_DATA_HOME": {}, "XDG_CACHE_HOME": {}, "XDG_RUNTIME_DIR": {},
	}
	result := filterBootstrapEnvironment(environment, allowed)
	// Test seam : only a room started with test commands enabled lets the host see them.
	if slices.Contains(environment, "TEAMUP_ENABLE_TEST_COMMANDS=1") {
		result = append(result, "TEAMUP_ENABLE_TEST_COMMANDS=1")
		for _, value := range environment {
			if strings.HasPrefix(value, "TEAMUP_TEST_HOLD_HOST_STREAM=") {
				result = append(result, value)
			}
		}
	}
	return append(result, bootstrapFDEnvironment+"=3")
}

func (host *Host) wait(process *ownedProcess, parentPipe *parentexit.Pipe) {
	endContext, deliverEnds := host.repository.collectHostSessionEnds(context.Background())
	defer deliverEnds()
	waitErr := parentexit.WaitOwned(process.cmd)
	parentPipe.Close()
	// Close the sole writer after bounded pipe draining, before publishing
	// exit/removing the launch. A successor may then open the same logs.
	waitErr = errors.Join(waitErr, process.diagnostics.Close())
	exitedAt := host.now().UTC()
	fenceContext, cancelFence := context.WithTimeout(endContext, host.bootstrapTimeout)
	host.mu.Lock()
	current := host.processes[process.pluginID]
	if current == nil || current.launchID != process.launchID {
		host.mu.Unlock()
		cancelFence()
		close(process.done)
		return
	}
	lifecycleState := "exited"
	if unexpectedProcessLoss(process.stopReason) {
		lifecycleState = "crashed"
	}
	_ = host.repository.recordRuntimeState(fenceContext, process.serviceID, lifecycleState)
	fenceErr := host.repository.RevokeServiceSessionIfCurrent(fenceContext, process.serviceID, process.sessionID, "process_exit")
	cancelFence()
	process.waitErr = waitErr
	process.state = RuntimeExited
	process.runtimeReason = ""
	if host.processes[process.pluginID] == process {
		delete(host.processes, process.pluginID)
		failure := ""
		if fenceErr != nil {
			failure = "session_fence_failed"
		} else if process.stopReason == "lease_expired" {
			failure = "lease_expired"
		} else if process.stopReason == "" {
			failure = "unexpected_process_exit"
			if waitErr != nil {
				failure = "process_exit_unsuccessful"
			}
		}
		host.last[process.pluginID] = host.processStatusLocked(process, exitedAt, failure)
		if unexpectedProcessLoss(process.stopReason) && !host.draining {
			host.scheduleRecoveryLocked(process)
		}
	}
	host.mu.Unlock()
	close(process.done)
}

func unexpectedProcessLoss(stopReason string) bool {
	return stopReason == "" || stopReason == "lease_expired"
}

// A service is retried only after an unexpected owned-process or heartbeat loss. The
// bounded burst prevents an invalid executable or persistent crash from
// becoming a hot loop; a stable minute starts a fresh burst.
func (host *Host) scheduleRecoveryLocked(process *ownedProcess) {
	if host.recoveryPending[process.pluginID] || host.draining {
		return
	}
	if host.now().Sub(process.startedAt) >= recoveryResetAfter {
		host.recoveryAttempts[process.pluginID] = 0
	}
	if host.recoveryAttempts[process.pluginID] >= maxUnexpectedRestarts {
		return
	}
	host.recoveryAttempts[process.pluginID]++
	attempt := host.recoveryAttempts[process.pluginID]
	epoch := host.recoveryEpoch[process.pluginID]
	host.recoveryPending[process.pluginID] = true
	go host.recoverAfterDelay(process.pluginID, process.serviceID, epoch, attempt)
}

func (host *Host) recoverAfterDelay(pluginID, serviceID string, epoch uint64, attempt int) {
	endContext, deliverEnds := host.repository.collectHostSessionEnds(context.Background())
	defer deliverEnds()
	delay := time.Duration(1<<(attempt-1)) * 200 * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	<-timer.C
	// A requested transition in flight owns the plugin; this attempt stands
	// down rather than running after it.
	release, busy := host.beginTransition(pluginID, "recovery")
	if busy != nil {
		host.mu.Lock()
		if host.recoveryEpoch[pluginID] == epoch {
			host.recoveryPending[pluginID] = false
		}
		host.mu.Unlock()
		return
	}
	defer release()
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	host.mu.Lock()
	if host.recoveryEpoch[pluginID] != epoch {
		// An intentional stop/restart invalidated this timer. A later crash
		// may already have queued a new recovery under the next epoch.
		host.mu.Unlock()
		return
	}
	if host.draining || !host.recoveryPending[pluginID] || host.processes[pluginID] != nil {
		host.recoveryPending[pluginID] = false
		host.mu.Unlock()
		return
	}
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(endContext, host.bootstrapTimeout+host.stopGrace)
	// Recovery relaunches the launched bundle unchanged.
	_, err := host.startSerialized(ctx, pluginID, LaunchRecovery)
	cancel()
	if host.afterRecoveryStart != nil {
		host.afterRecoveryStart()
	}
	host.mu.Lock()
	host.recoveryPending[pluginID] = false
	// The replacement may have exited before startSerialized returned. Its
	// wait callback saw recoveryPending and deliberately did not enqueue a
	// second worker; claim that handoff here after clearing the pending bit.
	if (err != nil || host.processes[pluginID] == nil) && host.recoveryEpoch[pluginID] == epoch && !host.draining {
		if err != nil {
			host.recordRecoveryFailureLocked(pluginID, serviceID)
		}
		host.scheduleRecoveryLocked(&ownedProcess{pluginID: pluginID, serviceID: serviceID, startedAt: host.now()})
	}
	host.mu.Unlock()
}

func (host *Host) recordRecoveryFailureLocked(pluginID, serviceID string) {
	if host.processes[pluginID] != nil {
		return
	}
	status := host.last[pluginID]
	if status.PluginID == "" {
		status = ProcessStatus{PluginID: pluginID, ServiceID: serviceID, State: RuntimeNotStarted}
	}
	status.LastFailure = "unexpected_restart_failed"
	host.last[pluginID] = status
}

func (host *Host) cancelRecovery(pluginID string) bool {
	host.mu.Lock()
	pending := host.recoveryPending[pluginID]
	host.recoveryEpoch[pluginID]++
	host.recoveryAttempts[pluginID] = 0
	host.recoveryPending[pluginID] = false
	host.mu.Unlock()
	return pending
}

func (host *Host) processStatusLocked(process *ownedProcess, exitedAt time.Time, failure string) ProcessStatus {
	startedAt := process.startedAt
	status := ProcessStatus{
		PluginID: process.pluginID, ServiceID: process.serviceID, SessionID: process.sessionID,
		State: process.state, StartedAt: &startedAt, LastFailure: failure,
		ExpectedStop: !unexpectedProcessLoss(process.stopReason), RuntimeReason: process.runtimeReason,
		Version: process.version, ManifestPath: process.manifestPath,
	}
	if !exitedAt.IsZero() {
		value := exitedAt
		status.ExitedAt = &value
	}
	return status
}

func (host *Host) RuntimeStatus(pluginID string) ProcessStatus {
	host.mu.Lock()
	defer host.mu.Unlock()
	if process := host.processes[pluginID]; process != nil {
		return host.processStatusLocked(process, time.Time{}, "")
	}
	if status, present := host.last[pluginID]; present {
		return status
	}
	return ProcessStatus{PluginID: pluginID, State: RuntimeNotStarted}
}

func (host *Host) overlayRuntime(status *PluginStatus) {
	runtimeStatus := host.RuntimeStatus(status.PluginID)
	host.repository.mu.Lock()
	pin, pinned := host.repository.servicePins[status.PluginID]
	host.repository.mu.Unlock()
	if pinned {
		// The pin is the launched bundle. A different selection is a pending
		// update that a plugin restart applies.
		status.PinnedVersion = pin.manifest.PluginVersion
		status.PinnedManifestPath = pin.manifest.Path
		status.DisplayName = pin.manifest.DisplayName
		status.RestartNeeded = status.ObservedVersion != pin.manifest.PluginVersion ||
			status.ManifestPath != pin.manifest.Path
		status.ManagedAdapters = append([]ManagedAdapter{}, pin.manifest.ManagedAdapters...)
		if status.Enabled && (runtimeStatus.State == RuntimeRunning || runtimeStatus.State == RuntimeStarting || runtimeStatus.State == RuntimeStopping) {
			// The selected bundle is prospective; the owned process still runs
			// the validated pin and must not inherit a newer selection's state.
			status.State = PluginStateInactive
			status.ComponentKind = pin.manifest.ComponentKind
		}
	}
	if runtimeStatus.State == RuntimeRunning {
		status.RunningVersion = runtimeStatus.Version
	}
	status.RuntimeState = runtimeStatus.State
	status.RuntimeReason = runtimeStatus.RuntimeReason
	status.RuntimeStartedAt = runtimeStatus.StartedAt
	status.RuntimeExitedAt = runtimeStatus.ExitedAt
	status.LastFailure = runtimeStatus.LastFailure
	if status.Enabled && status.ComponentKind == ComponentService {
		status.ServiceAvailability = ServiceAvailabilityOffline
	}
	if status.State != PluginStateInactive {
		return
	}
	if runtimeStatus.State == RuntimeExited {
		if !runtimeStatus.ExpectedStop {
			status.State = PluginStateUnavailable
		}
		return
	}
	if runtimeStatus.State == RuntimeNotStarted && runtimeStatus.LastFailure != "" {
		status.State = PluginStateUnavailable
		return
	}
	host.mu.Lock()
	process := host.processes[status.PluginID]
	if process == nil || process.state != RuntimeStarting && process.state != RuntimeRunning {
		host.mu.Unlock()
		return
	}
	if process.publication == nil {
		status.ServiceAvailability = ServiceAvailabilityAwaitingHealth
		host.mu.Unlock()
		return
	}
	publication := cloneServicePublication(*process.publication)
	host.mu.Unlock()
	if !host.now().UTC().Before(publication.FreshUntil) {
		status.ServiceAvailability = ServiceAvailabilityStale
	} else if publication.Ready {
		status.ServiceAvailability = ServiceAvailabilityReady
	} else {
		status.ServiceAvailability = ServiceAvailabilityNotReady
	}
	status.HealthPublishedAt = &publication.PublishedAt
	status.HealthFreshUntil = &publication.FreshUntil
	if status.ServiceAvailability != ServiceAvailabilityReady {
		status.State = PluginStateUnavailable
		return
	}
	status.State = PluginStateActive
}

func (host *Host) Stop(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	if err := host.repository.authorizeOperatorCurrent(ctx, actor); err != nil {
		return ProcessStatus{}, err
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	cancelledRecovery := host.cancelRecovery(pluginID)
	status, err := host.stop(ctx, pluginID, "operator_stop")
	if cancelledRecovery && errors.Is(err, ErrProcessNotRunning) {
		// The child already exited, but Stop did prevent its scheduled
		// replacement. Report that completed operator action as success.
		return status, nil
	}
	return status, err
}

func (host *Host) stop(ctx context.Context, pluginID, code string) (ProcessStatus, error) {
	host.mu.Lock()
	process := host.processes[pluginID]
	if process == nil {
		status := host.last[pluginID]
		host.mu.Unlock()
		return status, ErrProcessNotRunning
	}
	host.mu.Unlock()
	return host.stopLaunch(ctx, process, code)
}

func (host *Host) stopLaunch(ctx context.Context, process *ownedProcess, code string) (ProcessStatus, error) {
	host.mu.Lock()
	if host.processes[process.pluginID] != process {
		status := host.last[process.pluginID]
		host.mu.Unlock()
		return status, nil
	}
	process.state = RuntimeStopping
	process.stopReason = code
	host.mu.Unlock()
	fenceErr := host.repository.RevokeServiceSessionIfCurrent(ctx, process.serviceID, process.sessionID, code)
	_ = signalOwnedProcess(process.cmd)
	grace := time.NewTimer(host.stopGrace)
	defer grace.Stop()
	select {
	case <-process.done:
	case <-ctx.Done():
		killErr := host.terminateProcess(process.cmd)
		if waitErr := host.waitAfterKill(ctx, process, killErr); waitErr != nil {
			host.markStopUnconfirmed(process)
			return host.RuntimeStatus(process.pluginID), errors.Join(fenceErr, waitErr)
		}
	case <-grace.C:
		killErr := host.terminateProcess(process.cmd)
		if waitErr := host.waitAfterKill(ctx, process, killErr); waitErr != nil {
			host.markStopUnconfirmed(process)
			return host.RuntimeStatus(process.pluginID), errors.Join(fenceErr, waitErr)
		}
	}
	return host.RuntimeStatus(process.pluginID), fenceErr
}

// markStopUnconfirmed records why a process is still stopping. Its exit, when
// it comes, removes the process and the reason with it.
func (host *Host) markStopUnconfirmed(process *ownedProcess) {
	host.mu.Lock()
	if host.processes[process.pluginID] == process {
		process.runtimeReason = RuntimeReasonStopUnconfirmed
	}
	host.mu.Unlock()
}

func (host *Host) waitAfterKill(ctx context.Context, process *ownedProcess, killErr error) error {
	if killErr != nil {
		return killErr
	}
	timer := time.NewTimer(host.bootstrapTimeout)
	defer timer.Stop()
	select {
	case <-process.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("plugin process did not exit after termination")
	}
}

func (host *Host) stopIfRunning(ctx context.Context, pluginID, code string) (ProcessStatus, error) {
	status, err := host.stop(ctx, pluginID, code)
	if errors.Is(err, ErrProcessNotRunning) {
		return status, nil
	}
	return status, err
}

// StartAutomatic starts enabled services once at server startup. Unexpected
// subsequent process loss is handled by the bounded recovery policy.
func (host *Host) StartAutomatic(ctx context.Context) map[string]error {
	statuses, err := host.repository.Statuses(ctx)
	if err != nil {
		return map[string]error{"": err}
	}
	result := make(map[string]error)
	for _, status := range statuses {
		if !status.Enabled || status.ComponentKind != ComponentService {
			continue
		}
		if _, startErr := host.startAutomatic(ctx, status.PluginID); startErr != nil {
			result[status.PluginID] = startErr
			host.recordFailure(status.PluginID, status.ServiceID, "automatic_start_failed")
		}
	}
	return result
}

// startAutomatic launches one service for the server start. The first launch
// in a server instance uses the selected bundle.
func (host *Host) startAutomatic(ctx context.Context, pluginID string) (ProcessStatus, error) {
	return host.startAutomaticWithConfig(ctx, pluginID, false)
}

// A successful configuration reload already loaded the declarations and files.
// Its notification must not reenter the provider while it still owns its locks.
func (host *Host) startAutomaticWithConfig(ctx context.Context, pluginID string, loaded bool) (ProcessStatus, error) {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	release, err := host.beginTransition(pluginID, "server_start")
	if err != nil {
		return ProcessStatus{}, err
	}
	defer release()
	if !loaded && host.beforeStart != nil {
		if err := host.beforeStart(pluginID); err != nil {
			return ProcessStatus{}, err
		}
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	return host.startSerialized(ctx, pluginID, LaunchServerStart)
}

func (host *Host) recordFailure(pluginID, serviceID, code string) {
	host.mu.Lock()
	defer host.mu.Unlock()
	if _, running := host.processes[pluginID]; running {
		return
	}
	current := host.last[pluginID]
	if current.PluginID == "" {
		current = ProcessStatus{PluginID: pluginID, ServiceID: serviceID, State: RuntimeNotStarted}
	}
	current.LastFailure = code
	host.last[pluginID] = current
}

func (host *Host) ReapExpired(ctx context.Context) error {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	if err := host.repository.ReapExpiredServiceSessions(ctx); err != nil {
		return err
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	active := make(map[string]struct{})
	for _, snapshot := range host.repository.serviceSessions.Snapshots() {
		if snapshot.Status == session.StatusActive {
			active[snapshot.ID] = struct{}{}
		}
	}
	host.mu.Lock()
	pluginIDs := make([]string, 0)
	now := host.now().UTC()
	for pluginID, process := range host.processes {
		if _, present := active[process.sessionID]; !present {
			pluginIDs = append(pluginIDs, pluginID)
		}
		if process.publication != nil && process.publication.Ready && !now.Before(process.publication.FreshUntil) {
			if err := host.repository.recordRuntimeState(ctx, process.serviceID, "stale"); err != nil {
				host.mu.Unlock()
				return err
			}
		}
	}
	host.mu.Unlock()
	for _, pluginID := range pluginIDs {
		if _, err := host.stopIfRunning(ctx, pluginID, "lease_expired"); err != nil {
			return err
		}
	}
	return host.repository.reapEventModel(ctx)
}

func (host *Host) BeginDrain() bool {
	host.mu.Lock()
	first := !host.draining
	host.draining = true
	for pluginID := range host.recoveryEpoch {
		host.recoveryEpoch[pluginID]++
	}
	host.mu.Unlock()
	host.repository.BeginDrain()
	return first
}

// Shutdown signals every retained child before waiting, then kills only the
// retained survivors under the caller's common deadline. Every room stop
// uses server_stop; the worker host owns restart policy.
func (host *Host) Shutdown(ctx context.Context) error {
	ctx, deliverEnds := host.repository.collectHostSessionEnds(ctx)
	defer deliverEnds()
	code := "server_stop"
	host.BeginDrain()
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	var shutdownErr error
	host.mu.Lock()
	processes := make([]*ownedProcess, 0, len(host.processes))
	for _, process := range host.processes {
		process.state = RuntimeStopping
		process.stopReason = code
		processes = append(processes, process)
	}
	host.mu.Unlock()
	sort.Slice(processes, func(left, right int) bool { return processes[left].pluginID < processes[right].pluginID })
	for _, process := range processes {
		shutdownErr = errors.Join(shutdownErr, host.repository.RevokeServiceSessionIfCurrent(
			ctx, process.serviceID, process.sessionID, code,
		))
		shutdownErr = errors.Join(shutdownErr, signalOwnedProcess(process.cmd))
	}
	grace := time.NewTimer(host.stopGrace)
	defer grace.Stop()
	remaining := append([]*ownedProcess(nil), processes...)
	for len(remaining) > 0 {
		next := remaining[:0]
		for _, process := range remaining {
			select {
			case <-process.done:
			default:
				next = append(next, process)
			}
		}
		remaining = next
		if len(remaining) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			for _, process := range remaining {
				killErr := terminateOwnedProcess(process.cmd)
				shutdownErr = errors.Join(shutdownErr, host.waitAfterKill(ctx, process, killErr))
			}
		case <-grace.C:
			for _, process := range remaining {
				killErr := terminateOwnedProcess(process.cmd)
				shutdownErr = errors.Join(shutdownErr, host.waitAfterKill(ctx, process, killErr))
			}
		case <-time.After(time.Millisecond):
			continue
		}
		break
	}
	return errors.Join(shutdownErr, ctx.Err(), host.repository.ShutdownServiceSessions(ctx))
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrNoProgress
		}
		data = data[written:]
	}
	return nil
}

// RetryBlocked retries only enabled bundles suppressed by a schema problem.
func (host *Host) RetryBlocked(ctx context.Context) map[string]error {
	host.mu.Lock()
	ids := []string{}
	for id := range host.schemaBlocked {
		ids = append(ids, id)
	}
	host.mu.Unlock()
	sort.Strings(ids)
	result := map[string]error{}
	for _, id := range ids {
		if host.schemaProblem != nil {
			if _, blocked := host.schemaProblem(id); blocked {
				continue
			}
		}
		enabled, err := host.repository.Get(ctx, id)
		if err != nil {
			result[id] = err
			continue
		}
		if !enabled.Enabled {
			continue
		}
		if _, err = host.startAutomaticWithConfig(ctx, id, true); err != nil {
			result[id] = err
			continue
		}
		host.mu.Lock()
		delete(host.schemaBlocked, id)
		host.mu.Unlock()
	}
	return result
}

// ResourceProcess returns the identity captured when the host launched the service.
func (host *Host) ResourceProcess(pluginID string) localruntime.ProcessIdentity {
	host.mu.Lock()
	defer host.mu.Unlock()
	if process := host.processes[pluginID]; process != nil {
		return process.identity
	}
	return localruntime.ProcessIdentity{}
}
