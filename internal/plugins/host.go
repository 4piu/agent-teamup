package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

	lifecycleMu       sync.Mutex
	mu                sync.Mutex
	draining          bool
	nextGeneration    uint64
	processes         map[string]*ownedProcess
	last              map[string]ProcessStatus
	automaticAttempts map[string]struct{}
}

type ownedProcess struct {
	pluginID    string
	serviceID   string
	sessionID   string
	generation  uint64
	cmd         *exec.Cmd
	done        chan struct{}
	waitErr     error
	state       RuntimeState
	startedAt   time.Time
	stopReason  string
	operations  []Operation
	publication *ServicePublication
}

type bootstrapDocument struct {
	ProtocolVersion     int          `json:"protocol_version"`
	ProjectID           string       `json:"project_id"`
	SocketPath          string       `json:"socket_path"`
	PluginID            string       `json:"plugin_id"`
	ServiceID           string       `json:"service_id"`
	Permissions         []Permission `json:"permissions"`
	ConfigPath          string       `json:"config_path,omitempty"`
	SessionHandle       string       `json:"session_handle"`
	ExpiresAt           string       `json:"expires_at"`
	HeartbeatIntervalMS int64        `json:"heartbeat_interval_ms"`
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
		automaticAttempts: make(map[string]struct{}),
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

// Run holds the caller until the exact launched generation exits. Cancelling
// the caller stops that generation, so an external supervisor can own the
// foreground command lifetime without owning or rediscovering an OS PID.
func (host *Host) Run(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	started, err := host.Start(ctx, actor, pluginID)
	if err != nil {
		return started, err
	}
	host.mu.Lock()
	process := host.processes[pluginID]
	if process == nil || process.generation != started.Generation {
		status := host.last[pluginID]
		host.mu.Unlock()
		if status.LastFailure != "" {
			return status, errors.New("plugin process exited unsuccessfully")
		}
		return status, nil
	}
	host.mu.Unlock()
	select {
	case <-process.done:
		status := host.RuntimeStatus(pluginID)
		if status.LastFailure != "" {
			return status, errors.New("plugin process exited unsuccessfully")
		}
		return status, nil
	case <-ctx.Done():
		stopContext, cancel := context.WithTimeout(context.Background(), host.stopGrace+host.bootstrapTimeout)
		_, stopErr := host.stopGeneration(stopContext, process, "run_cancelled")
		cancel()
		return host.RuntimeStatus(pluginID), errors.Join(ctx.Err(), stopErr)
	}
}

func (host *Host) Restart(ctx context.Context, actor session.Session, pluginID string) (ProcessStatus, error) {
	if err := host.repository.authorizeOperatorCurrent(ctx, actor); err != nil {
		return ProcessStatus{}, err
	}
	host.lifecycleMu.Lock()
	defer host.lifecycleMu.Unlock()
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
	if result.Changed && (prior.State == RuntimeRunning || prior.State == RuntimeStarting) {
		// A changed grant fences the old service. Artifact/config changes never
		// silently restart a running process; the operator must disable and
		// re-enable it after inspecting the impact.
		_, stopErr := host.stopIfRunning(ctx, pluginID, "enablement_changed")
		return result, stopErr
	}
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
		Permissions: append([]Permission(nil), bootstrap.Permissions...), ConfigPath: bootstrap.ConfigPath,
		SessionHandle:       bootstrap.Issued.Handle.Value(),
		ExpiresAt:           bootstrap.Issued.Session.ExpiresAt.UTC().Format(time.RFC3339Nano),
		HeartbeatIntervalMS: host.repository.serviceSessions.HeartbeatRecommendation().Milliseconds(),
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
	command := exec.Command(bootstrap.Entrypoint.Executable, bootstrap.Entrypoint.Arguments...)
	command.Env = bootstrapEnvironment(os.Environ())
	command.ExtraFiles = []*os.File{readPipe}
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
	host.nextGeneration++
	process := &ownedProcess{
		pluginID: pluginID, serviceID: bootstrap.ServiceID, sessionID: bootstrap.Issued.Session.ID,
		generation: host.nextGeneration, cmd: command, done: make(chan struct{}), state: RuntimeStarting,
		startedAt:  host.now().UTC(),
		operations: cloneOperations(bootstrap.Operations),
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

func bootstrapEnvironment(environment []string) []string {
	allowed := map[string]struct{}{
		"HOME": {}, "PATH": {}, "LANG": {}, "LC_ALL": {}, "LC_CTYPE": {}, "TZ": {}, "TMPDIR": {},
		"CODEX_HOME": {}, "XDG_CONFIG_HOME": {}, "XDG_DATA_HOME": {}, "XDG_CACHE_HOME": {}, "XDG_RUNTIME_DIR": {},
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
		} else if waitErr != nil && process.stopReason == "" {
			failure = "process_exit_unsuccessful"
		}
		host.last[process.pluginID] = host.processStatusLocked(process, exitedAt, failure)
	}
	host.mu.Unlock()
	close(process.done)
}

func (host *Host) processStatusLocked(process *ownedProcess, exitedAt time.Time, failure string) ProcessStatus {
	startedAt := process.startedAt
	status := ProcessStatus{
		PluginID: process.pluginID, ServiceID: process.serviceID, SessionID: process.sessionID,
		Generation: process.generation, State: process.state, StartedAt: &startedAt, LastFailure: failure,
		ExpectedStop: process.stopReason != "",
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
	return host.stop(ctx, pluginID, "operator_stop")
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

// StartAutomatic consumes each with-project service's one automatic attempt
// before launch. Failures are returned for diagnostics and never retried.
func (host *Host) StartAutomatic(ctx context.Context) map[string]error {
	statuses, err := host.repository.Statuses(ctx)
	if err != nil {
		return map[string]error{"": err}
	}
	result := make(map[string]error)
	for _, status := range statuses {
		if !status.Enabled || status.ComponentKind != ComponentService || status.StartupMode != StartupWithProject {
			continue
		}
		host.mu.Lock()
		_, attempted := host.automaticAttempts[status.ServiceID]
		if !attempted {
			host.automaticAttempts[status.ServiceID] = struct{}{}
		}
		host.mu.Unlock()
		if attempted {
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
