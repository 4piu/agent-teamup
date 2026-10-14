package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

const (
	MaxBootstrapBytes       = 64 << 10
	DefaultPluginStopGrace  = 2 * time.Second
	defaultBootstrapTimeout = 2 * time.Second
	bootstrapFDEnvironment  = "TEAMUP_BOOTSTRAP_FD"
	maxUnexpectedRestarts   = 3
	recoveryResetAfter      = time.Minute
)

var (
	ErrProcessAlreadyRunning = errors.New("plugin process is already running")
	ErrProcessNotRunning     = errors.New("plugin process is not running")
	ErrProcessHostDraining   = errors.New("plugin process host is draining")
)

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
	Generation   uint64       `json:"generation"`
	State        RuntimeState `json:"state"`
	StartedAt    *time.Time   `json:"started_at,omitempty"`
	ExitedAt     *time.Time   `json:"exited_at,omitempty"`
	LastFailure  string       `json:"last_failure,omitempty"`
	Version      string       `json:"version,omitempty"`
	ManifestPath string       `json:"manifest_path,omitempty"`
	ExpectedStop bool         `json:"-"`
}

type HostConfig struct {
	ProjectID        string
	SocketPath       string
	StopGrace        time.Duration
	BootstrapTimeout time.Duration
	Now              func() time.Time
}

// Host owns only processes that it started. It never persists or reconstructs
// a PID and never supervises an independently launched process.
type Host struct {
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

	lifecycleMu      sync.Mutex
	mu               sync.Mutex
	draining         bool
	nextGeneration   uint64
	processes        map[string]*ownedProcess
	last             map[string]ProcessStatus
	recoveryAttempts map[string]int
	recoveryPending  map[string]bool
	recoveryEpoch    map[string]uint64
}

type ownedProcess struct {
	pluginID          string
	serviceID         string
	sessionID         string
	generation        uint64
	cmd               *exec.Cmd
	done              chan struct{}
	waitErr           error
	state             RuntimeState
	startedAt         time.Time
	stopReason        string
	operations        []Operation
	publication       *ServicePublication
	version           string
	manifestPath      string
	controlSocketPath string
	diagnostics       *serviceLog
}

type bootstrapDocument struct {
	ProtocolVersion     int    `json:"protocol_version"`
	ProjectID           string `json:"project_id"`
	SocketPath          string `json:"socket_path"`
	PluginID            string `json:"plugin_id"`
	ServiceID           string `json:"service_id"`
	ConfigPath          string `json:"config_path,omitempty"`
	SessionHandle       string `json:"session_handle"`
	ExpiresAt           string `json:"expires_at"`
	HeartbeatIntervalMS int64  `json:"heartbeat_interval_ms"`
	ControlSocketPath   string `json:"control_socket_path,omitempty"`
}

func NewHost(repository *ProjectRepository, config HostConfig) (*Host, error) {
	if repository == nil {
		return nil, errors.New("plugin process host requires a project repository")
	}
	if repository.store.ProjectID() != config.ProjectID || config.SocketPath == "" {
		return nil, errors.New("plugin process host requires matching project and socket identity")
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
		startCommand: func(command *exec.Cmd) error { return command.Start() },
		processes:    make(map[string]*ownedProcess), last: make(map[string]ProcessStatus),
		recoveryAttempts: make(map[string]int), recoveryPending: make(map[string]bool),
		recoveryEpoch: make(map[string]uint64),
	}, nil
}

// Start launches one explicit generation. The child is considered running
// only after its complete bootstrap document has been written and the secret
// bearing descriptor has been closed in the parent.
func (host *Host) Start(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	if err := host.repository.authorizeOperatorCurrent(ctx, actor); err != nil {
		return ProcessStatus{}, err
	}
	return host.start(ctx, pluginID)
}

func (host *Host) Restart(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	if err := host.repository.authorizeOperatorCurrent(ctx, actor); err != nil {
		return ProcessStatus{}, err
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	host.cancelRecovery(pluginID)
	if _, err := host.stopIfRunning(ctx, pluginID, "operator_restart"); err != nil {
		return ProcessStatus{}, err
	}
	return host.startSerialized(ctx, pluginID)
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
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	prior := host.RuntimeStatus(pluginID)
	result, err := host.repository.Enable(ctx, actor, pluginID, request)
	if err != nil {
		return result, err
	}
	// An unchanged running process remains on its lifetime pin even when a
	// newer bundle has been selected. A redundant enable has no process effect.
	if result.Enablement.ComponentKind != ComponentService || prior.State == RuntimeRunning || prior.State == RuntimeStarting {
		return result, nil
	}
	if _, startErr := host.startSerialized(ctx, pluginID); startErr != nil {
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

func (host *Host) start(ctx context.Context, pluginID string) (ProcessStatus, error) {
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	return host.startSerialized(ctx, pluginID)
}

func (host *Host) startSerialized(ctx context.Context, pluginID string) (ProcessStatus, error) {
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

	bootstrap, err := host.repository.IssueServiceSession(ctx, pluginID)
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
		SessionHandle:       string(bootstrap.Issued.Handle),
		ExpiresAt:           bootstrap.Issued.Session.ExpiresAt.UTC().Format(time.RFC3339Nano),
		HeartbeatIntervalMS: host.repository.serviceSessions.HeartbeatRecommendation().Milliseconds(),
	}
	if bootstrap.PluginID == "teamup.discord-bridge" && runtime.GOOS == "linux" {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "bootstrap_invalid")
			return ProcessStatus{}, fmt.Errorf("generate private bridge control address: %w", err)
		}
		document.ControlSocketPath = fmt.Sprintf("@teamup-discord-delete-v1-u%d-%s", os.Geteuid(), hex.EncodeToString(nonce[:]))
	}
	payload, err := json.Marshal(document)
	if err != nil || len(payload) == 0 || len(payload) > MaxBootstrapBytes {
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "bootstrap_invalid")
		return ProcessStatus{}, errors.New("plugin bootstrap document exceeds its bound")
	}
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "bootstrap_pipe_failed")
		return ProcessStatus{}, fmt.Errorf("create plugin bootstrap pipe: %w", err)
	}
	defer writePipe.Close()
	diagnostics, err := openServiceLog(host.repository.registry.root, pluginID)
	if err != nil {
		_ = readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(ctx, bootstrap.ServiceID, bootstrap.Issued.Session.ID, "log_unavailable")
		return ProcessStatus{}, fmt.Errorf("prepare plugin stderr log: %w", err)
	}
	started := false
	defer func() {
		if !started {
			_ = diagnostics.Close()
		}
	}()
	command := exec.Command(bootstrap.Entrypoint.Executable, bootstrap.Entrypoint.Arguments...)
	command.Env = bootstrapEnvironment(os.Environ())
	command.ExtraFiles = []*os.File{readPipe}
	command.Stderr, command.WaitDelay = diagnostics, host.stopGrace
	configureOwnedProcess(command)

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
	if err := host.startCommand(command); err != nil {
		host.mu.Unlock()
		readPipe.Close()
		_ = host.repository.RevokeServiceSessionIfCurrent(
			context.Background(), bootstrap.ServiceID, bootstrap.Issued.Session.ID, "process_start_failed",
		)
		return ProcessStatus{}, fmt.Errorf("start plugin process: %w", err)
	}
	started = true
	host.nextGeneration++
	process := &ownedProcess{
		pluginID: pluginID, serviceID: bootstrap.ServiceID, sessionID: bootstrap.Issued.Session.ID,
		generation: host.nextGeneration, cmd: command, done: make(chan struct{}), state: RuntimeStarting,
		startedAt:  host.now().UTC(),
		operations: cloneOperations(bootstrap.Operations),
		version:    bootstrap.Version, manifestPath: bootstrap.ManifestPath,
		controlSocketPath: document.ControlSocketPath,
		diagnostics:       diagnostics,
	}
	host.processes[pluginID] = process
	host.mu.Unlock()
	readPipe.Close()
	go host.wait(process)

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
	if current := host.processes[pluginID]; current == process {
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
	active := filepath.Join(state, "plugin-config", pluginID, "active")
	if configPath != active {
		return errors.New("plugin configuration path differs from the selected project directory")
	}
	for _, directory := range []string{state, filepath.Dir(filepath.Dir(active)), filepath.Dir(active), active} {
		if directory != state {
			if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("unsafe plugin configuration directory %s", directory)
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != uint32(os.Geteuid()) {
			return fmt.Errorf("plugin configuration directory is not owned by the current user: %s", directory)
		}
	}
	return nil
}

// bootstrapEnvironment gives a service plugin a clean, predictable
// environment: the locale, time zone, home and XDG directories, PATH and
// CODEX_HOME it needs, plus the bootstrap descriptor. Anything else in the
// core's environment would make plugin behaviour depend on how the core
// happened to be started.
//
// Decision: TEAMUP_WAKE_TRACE passes through as well. Serves: the lost-wake
// investigation can trace the session manager and the managed connectors it
// starts, not only the server. Evidence: managed Claude workers missed wakes
// with no plugin-side trace possible (2026-10-14). Alternative: a plugin
// setting, which is new configuration for a diagnostic switch. Cost: one more
// inherited variable, read only by diagnostics.
func bootstrapEnvironment(environment []string) []string {
	allowed := map[string]struct{}{
		"HOME": {}, "PATH": {}, "LANG": {}, "LC_ALL": {}, "LC_CTYPE": {}, "TZ": {}, "TMPDIR": {},
		"CODEX_HOME": {}, "XDG_CONFIG_HOME": {}, "XDG_DATA_HOME": {}, "XDG_CACHE_HOME": {}, "XDG_RUNTIME_DIR": {},
		"TEAMUP_WAKE_TRACE": {},
	}
	result := make([]string, 0, len(allowed)+1)
	for _, value := range environment {
		name, _, present := strings.Cut(value, "=")
		if _, accepted := allowed[name]; present && accepted {
			result = append(result, value)
		}
	}
	return append(result, bootstrapFDEnvironment+"=3")
}

func (host *Host) wait(process *ownedProcess) {
	waitErr := process.cmd.Wait()
	// Close the sole writer after bounded pipe draining, before publishing
	// exit/removing the generation. A successor may then open the same logs.
	waitErr = errors.Join(waitErr, process.diagnostics.Close())
	exitedAt := host.now().UTC()
	fenceContext, cancelFence := context.WithTimeout(context.Background(), host.bootstrapTimeout)
	fenceErr := host.repository.RevokeServiceSessionIfCurrent(
		fenceContext, process.serviceID, process.sessionID, "process_exit",
	)
	cancelFence()
	host.mu.Lock()
	process.waitErr = waitErr
	process.state = RuntimeExited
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
	delay := time.Duration(1<<(attempt-1)) * 200 * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	<-timer.C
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
	ctx, cancel := context.WithTimeout(context.Background(), host.bootstrapTimeout+host.stopGrace)
	_, err := host.startSerialized(ctx, pluginID)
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
		Generation: process.generation, State: process.state, StartedAt: &startedAt, LastFailure: failure,
		ExpectedStop: !unexpectedProcessLoss(process.stopReason),
		Version:      process.version, ManifestPath: process.manifestPath,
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
		status.PinnedVersion = pin.manifest.PluginVersion
		status.PinnedManifestPath = pin.manifest.Path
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
	status.RuntimeGeneration = runtimeStatus.Generation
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
	return host.stopGeneration(ctx, process, code)
}

func (host *Host) stopGeneration(ctx context.Context, process *ownedProcess, code string) (ProcessStatus, error) {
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
		killErr := terminateOwnedProcess(process.cmd)
		return host.RuntimeStatus(process.pluginID), errors.Join(fenceErr, host.waitAfterKill(ctx, process, killErr))
	case <-grace.C:
		killErr := terminateOwnedProcess(process.cmd)
		if waitErr := host.waitAfterKill(ctx, process, killErr); waitErr != nil {
			return host.RuntimeStatus(process.pluginID), errors.Join(fenceErr, waitErr)
		}
	}
	return host.RuntimeStatus(process.pluginID), fenceErr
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
		if _, startErr := host.start(ctx, status.PluginID); startErr != nil {
			result[status.PluginID] = startErr
			host.recordFailure(status.PluginID, status.ServiceID, "automatic_start_failed")
		}
	}
	return result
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
	for pluginID, process := range host.processes {
		if _, present := active[process.sessionID]; !present {
			pluginIDs = append(pluginIDs, pluginID)
		}
	}
	host.mu.Unlock()
	for _, pluginID := range pluginIDs {
		if _, err := host.stopIfRunning(ctx, pluginID, "lease_expired"); err != nil {
			return err
		}
	}
	return nil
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
// retained survivors under the caller's common deadline.
func (host *Host) Shutdown(ctx context.Context) error {
	host.BeginDrain()
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
	var shutdownErr error
	host.mu.Lock()
	processes := make([]*ownedProcess, 0, len(host.processes))
	for _, process := range host.processes {
		process.state = RuntimeStopping
		process.stopReason = "server_shutdown"
		processes = append(processes, process)
	}
	host.mu.Unlock()
	sort.Slice(processes, func(left, right int) bool { return processes[left].pluginID < processes[right].pluginID })
	for _, process := range processes {
		shutdownErr = errors.Join(shutdownErr, host.repository.RevokeServiceSessionIfCurrent(
			ctx, process.serviceID, process.sessionID, "server_shutdown",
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
