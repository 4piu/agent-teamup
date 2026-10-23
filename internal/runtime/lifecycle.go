//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

var ErrOnDemandDisabled = errors.New("on-demand activation is disabled")
var errServerStopping = errors.New("server is stopping")

const stopTimeout = 5 * time.Second

// Status is a non-secret snapshot of one project runtime.
type Status struct {
	ProjectID         string `json:"project_id"`
	State             string `json:"state"`
	PID               int    `json:"pid"`
	SocketPath        string `json:"socket_path"`
	ProcessStartTicks uint64 `json:"process_start_ticks,omitempty"`
	ProtocolVersion   int    `json:"protocol_version,omitempty"`
	Compatibility     string `json:"compatibility"`
	Reachable         bool   `json:"reachable"`
	LiveDataAvailable bool   `json:"live_data_available"`
	OnDemand          bool   `json:"on_demand"`
	// OnDemandUnknown is local presentation state. It is never serialized;
	// callers omit OnDemand rather than presenting a value the file did not
	// provide.
	OnDemandUnknown  bool   `json:"-"`
	LifecycleWarning string `json:"-"`
	ManualHold       bool   `json:"manual_hold"`
	// Phase is startup_grace, active or held while the server is running,
	// and null otherwise. Unavailable timestamps and a missing hold
	// observation are explicit nulls.
	Phase          *string            `json:"phase"`
	LastUseAt      *string            `json:"last_use_at"`
	IdleDeadlineAt *string            `json:"idle_deadline_at"`
	WorkHolds      *workHoldsDocument `json:"work_holds"`
}

// ErrNotRunning means no ready, verified server was found. Probe never starts
// one.
var ErrNotRunning = errors.New("teamup server is not running")

// inspectLiveProcess is a package-local test seam. Production always uses the
// single-sample local runtime inspector.
var inspectLiveProcess = localruntime.InspectLiveProcess

// PassiveServerState classifies a read-only server inspection for callers
// that must distinguish proven absence from an inspection failure. It is not
// a lifecycle state and is not exposed on the wire.
type PassiveServerState string

const (
	PassiveServerRunning PassiveServerState = "running"
	PassiveServerAbsent  PassiveServerState = "absent"
	PassiveServerUnknown PassiveServerState = "unknown"
)

// Probe reports a running, ready and verified server for the project at start,
// without starting it, taking the lifecycle lock or cleaning stale files. A
// connector uses it on every passive path.
func Probe(ctx context.Context, start string) (Status, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	// cleanStale=false keeps this a read: it never removes files, so it needs
	// no lock.
	status, _, err := inspectDescriptorLocked(ctx, resolved, false)
	if err != nil {
		return Status{}, fmt.Errorf("%w: %v", ErrNotRunning, err)
	}
	if status.State != "running" {
		return Status{}, fmt.Errorf("%w: server state is %s", ErrNotRunning, status.State)
	}
	return status, nil
}

// InspectPassive classifies the server without starting it, taking the
// lifecycle lock or cleaning stale files. Missing descriptors and descriptors
// whose process is confirmed dead prove absence. Malformed descriptors,
// identity failures and unavailable health remain unknown and return their
// inspection error.
func InspectPassive(ctx context.Context, start string) (Status, PassiveServerState, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, PassiveServerUnknown, err
	}
	status, _, err := inspectDescriptorPassive(ctx, resolved)
	if err != nil {
		return Status{}, PassiveServerUnknown, err
	}
	switch status.State {
	case "running":
		return status, PassiveServerRunning, nil
	case "not_running", "stale":
		return status, PassiveServerAbsent, nil
	default:
		return Status{}, PassiveServerUnknown, fmt.Errorf("teamup server state is %s", status.State)
	}
}

// SavedProjectSettings inspects the saved file without starting or using a
// server. It is the offline half of the CLI settings display.
func SavedProjectSettings(ctx context.Context, start string) (httpapi.SavedProjectSettings, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return httpapi.SavedProjectSettings{}, err
	}
	return ProjectSettingsReader{Path: filepath.Join(resolved.paths.ConfigDir, "config.json")}.ReadProjectSettings(ctx), nil
}

// DormantProbeInterval reads the project's dormant probe interval. A dormant
// connector reads it each time it becomes dormant.
func DormantProbeInterval(start string) (time.Duration, error) {
	resolved, err := resolveLifecycle(context.Background(), start)
	if err != nil {
		return 0, err
	}
	return time.Duration(resolved.config.Settings.DormantProbeIntervalMS) * time.Millisecond, nil
}

// DormantProbeIntervalStatus also reports whether the saved interval could be
// decoded. Dormant connectors use that bit only to make the compiled-default
// fallback visible; no last-valid value is retained.
func DormantProbeIntervalStatus(start string) (time.Duration, bool, error) {
	resolved, err := resolveLifecycle(context.Background(), start)
	if err != nil {
		return 0, false, err
	}
	data, missing, readErr := readSafeConfigBytes(filepath.Join(resolved.paths.ConfigDir, "config.json"))
	if missing {
		return time.Duration(settings.Defaults().DormantProbeIntervalMS) * time.Millisecond, false, nil
	}
	if readErr != nil {
		return time.Duration(settings.Defaults().DormantProbeIntervalMS) * time.Millisecond, true, nil
	}
	values, decodeErr := decodeLifecycleProjection(data)
	value, ok := values["dormant_probe_interval_ms"].(int64)
	if decodeErr != nil || !ok {
		return time.Duration(settings.Defaults().DormantProbeIntervalMS) * time.Millisecond, true, nil
	}
	return time.Duration(value) * time.Millisecond, false, nil
}

type resolvedProject struct {
	project        project.Project
	paths          localruntime.Paths
	config         projectConfig
	onDemandKnown  bool
	lifecycleError error
}

type startOptions struct {
	manual          bool
	foreground      bool
	requireOnDemand bool
	idleGrace       time.Duration
}

type healthUnavailableError struct{ err error }

func (err healthUnavailableError) Error() string { return err.err.Error() }
func (err healthUnavailableError) Unwrap() error { return err.err }

// Init creates or reuses the binding for path.
func Init(ctx context.Context, path string) (project.Project, error) {
	if path == "" {
		var err error
		path, err = os.Getwd()
		if err != nil {
			return project.Project{}, err
		}
	}
	selected, err := project.Init(ctx, path)
	if err != nil {
		return project.Project{}, err
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return project.Project{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	if err != nil {
		return project.Project{}, err
	}
	defer lock.Release()
	configPath := filepath.Join(paths.ConfigDir, "config.json")
	config, err := readConfig(configPath)
	if err != nil {
		return project.Project{}, err
	}
	if _, err := os.Lstat(configPath); errors.Is(err, os.ErrNotExist) {
		// A newly created project config is the editable source of truth, so
		// materialize every default instead of hiding policy in the binary.
		// Existing sparse configs remain sparse when unrelated preferences are
		// changed; readConfig records their explicitly present settings.
		config.AgentsAfterServerRestart = plugins.DefaultAgentsAfterServerRestart
		config.explicitSettings = nil
		if err := writeConfig(configPath, config); err != nil {
			return project.Project{}, err
		}
	} else if err != nil {
		return project.Project{}, err
	}
	return selected, nil
}

// SetOnDemand persists the activation preference without changing a server.
func SetOnDemand(ctx context.Context, start string, enabled bool) (Status, error) {
	resolved, err := resolve(ctx, start)
	if err != nil {
		return Status{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return Status{}, err
	}
	defer lock.Release()
	resolved.config, err = readConfig(filepath.Join(resolved.paths.ConfigDir, "config.json"))
	if err != nil {
		return Status{}, err
	}
	resolved.config.OnDemand = enabled
	if err := writeConfig(filepath.Join(resolved.paths.ConfigDir, "config.json"), resolved.config); err != nil {
		return Status{}, err
	}
	return statusUnlocked(resolved), nil
}

// Ensure starts without a manual hold only when on-demand is enabled.
func Ensure(ctx context.Context, start string) (Status, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	// An idle server may enter drain after discovery, while still holding its
	// descriptor. Wait outside the lifecycle lock so that child can finish
	// shutdown and a subsequent attempt can start a fresh instance.
	waitCtx, cancel := context.WithTimeout(ctx, stopTimeout+localruntime.DefaultReadinessTimeout)
	defer cancel()
	for {
		status, _, err := startOrReuse(waitCtx, resolved, startOptions{requireOnDemand: true, idleGrace: selectedIdleGrace()})
		if !errors.Is(err, errServerStopping) {
			return status, err
		}
		select {
		case <-waitCtx.Done():
			return Status{}, fmt.Errorf("server did not finish stopping: %w", waitCtx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Up starts or reuses a server with an in-memory manual hold. When foreground
// is true and this call starts the child, Up waits for that child to exit.
func Up(ctx context.Context, start string, foreground bool) (Status, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	status, child, err := startOrReuse(ctx, resolved, startOptions{manual: true, foreground: foreground, idleGrace: selectedIdleGrace()})
	if err != nil || child == nil || !foreground {
		return status, err
	}
	err = child.Wait()
	if err == nil {
		status = statusUnlocked(resolved)
	}
	return status, err
}

// GetStatus validates descriptor, process identity, socket, and health.
func GetStatus(ctx context.Context, start string) (Status, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return Status{}, err
	}
	defer lock.Release()
	status, err := inspectStatusLocked(ctx, resolved)
	if err == nil && status.State == "not_running" && resolved.lifecycleError != nil {
		return Status{}, resolved.lifecycleError
	}
	if errors.Is(err, localruntime.ErrIncompatibleVersion) {
		status = statusUnlocked(resolved)
		status.State = "incompatible"
		status.Compatibility = "incompatible"
		return status, nil
	}
	return status, err
}

// Down stops the current server without changing on-demand configuration.
func Down(ctx context.Context, start string, force bool) (Status, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return Status{}, err
	}
	defer lock.Release()
	var status Status
	var descriptor *localruntime.Descriptor
	healthAvailable := true
	if force {
		status, descriptor, healthAvailable, err = inspectForceDescriptorLocked(ctx, resolved)
	} else {
		status, descriptor, err = inspectDescriptorLocked(ctx, resolved, true)
	}
	if err != nil {
		return Status{}, err
	}
	if descriptor == nil {
		if resolved.lifecycleError != nil {
			return Status{}, resolved.lifecycleError
		}
		status.State = "not_running"
		return status, nil
	}
	activator, err := localruntime.NewActivator(resolved.paths, lock)
	if err != nil {
		return Status{}, err
	}
	readyDescriptor := *descriptor
	descriptor.State = localruntime.StateStopping
	if err := activator.Publish(*descriptor); err != nil {
		return Status{}, err
	}
	var requestErr error
	if healthAvailable {
		requestErr = postControl(ctx, descriptor.SocketPath, "/control/shutdown", true)
	} else {
		requestErr = errors.New("live server health is unavailable")
	}
	if requestErr != nil && !force {
		_ = activator.Publish(readyDescriptor)
		return Status{}, requestErr
	}
	if requestErr != nil && force {
		if err := signalIdentifiedProcess(*descriptor, syscall.SIGTERM); err != nil {
			return Status{}, err
		}
	}
	deadline := time.Now().Add(stopTimeout)
	for processMatches(*descriptor) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return Status{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if processMatches(*descriptor) {
		if !force {
			return Status{}, errors.New("server did not stop before timeout; retry with --force")
		}
		if err := signalIdentifiedProcess(*descriptor, syscall.SIGKILL); err != nil {
			return Status{}, err
		}
		killDeadline := time.Now().Add(time.Second)
		for processMatches(*descriptor) && time.Now().Before(killDeadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if processMatches(*descriptor) {
			return Status{}, errors.New("server process remained alive after forced termination")
		}
	}
	if err := cleanupPublishedFiles(resolved.paths.SocketPath, resolved.paths.DescriptorPath); err != nil {
		return Status{}, err
	}
	return statusUnlocked(resolved), nil
}

// inspectForceDescriptorLocked preserves descriptor, process-start and socket
// ownership checks while allowing an explicitly forced shutdown to target a
// verified process that cannot answer health. A server that does answer must
// still match the descriptor identity exactly.
func inspectForceDescriptorLocked(ctx context.Context, resolved resolvedProject) (Status, *localruntime.Descriptor, bool, error) {
	base := statusUnlocked(resolved)
	descriptor, err := localruntime.ReadDescriptor(resolved.paths.DescriptorPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		base.State = "not_running"
		return base, nil, false, nil
	}
	if err != nil {
		return Status{}, nil, false, err
	}
	if descriptor.ProjectID != resolved.project.Binding.ProjectID || descriptor.SocketPath != resolved.paths.SocketPath {
		return Status{}, nil, false, errors.New("runtime descriptor does not match selected project paths")
	}
	if err := localruntime.ValidateLiveProcess(descriptor); err != nil {
		return Status{}, nil, false, err
	}
	if err := validateSocket(descriptor.SocketPath); err != nil {
		return Status{}, nil, false, fmt.Errorf("live server has unsafe socket: %w", err)
	}
	health, err := getHealth(ctx, descriptor.SocketPath)
	if err != nil {
		if ctx.Err() != nil {
			return Status{}, nil, false, ctx.Err()
		}
		var unavailable healthUnavailableError
		if !errors.As(err, &unavailable) {
			return Status{}, nil, false, fmt.Errorf("live server returned invalid health: %w", err)
		}
		base.PID = descriptor.PID
		base.ProcessStartTicks = descriptor.ProcessStartTicks
		base.ProtocolVersion = descriptor.ProtocolVersion
		base.SocketPath = descriptor.SocketPath
		base.Compatibility = "compatible"
		base.State = "stale"
		return base, &descriptor, false, nil
	}
	if err := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
		ProtocolVersion: health.ProtocolVersion,
		ProjectID:       health.ProjectID,
		InstanceNonce:   health.InstanceNonce,
	}); err != nil {
		return Status{}, nil, false, err
	}
	status := statusFrom(resolved, descriptor, health)
	return status, &descriptor, true, nil
}

func resolve(ctx context.Context, start string) (resolvedProject, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return resolvedProject{}, err
	}
	config, err := readConfig(filepath.Join(resolved.paths.ConfigDir, "config.json"))
	if err != nil {
		return resolvedProject{}, err
	}
	resolved.config = config
	return resolved, nil
}

func resolveLifecycle(ctx context.Context, start string) (resolvedProject, error) {
	if start == "" {
		var err error
		start, err = os.Getwd()
		if err != nil {
			return resolvedProject{}, err
		}
	}
	selected, err := project.Discover(ctx, start)
	if err != nil {
		return resolvedProject{}, err
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return resolvedProject{}, err
	}
	defaults := settings.Defaults()
	config := projectConfig{FormatVersion: configFormatVersion, OnDemand: true, Settings: &defaults, explicitSettings: map[string]bool{}}
	resolved := resolvedProject{project: selected, paths: paths, config: config}
	data, missing, readErr := readSafeConfigBytes(filepath.Join(paths.ConfigDir, "config.json"))
	if missing {
		resolved.onDemandKnown = true
	} else if readErr != nil {
		resolved.lifecycleError = readErr
	} else {
		values, decodeErr := decodeLifecycleProjection(data)
		if decodeErr != nil {
			resolved.lifecycleError = decodeErr
		} else {
			value, valueErr := lifecycleOnDemand(data)
			if valueErr == nil {
				resolved.config.OnDemand = value
				resolved.onDemandKnown = true
			} else {
				resolved.lifecycleError = valueErr
			}
			if value, ok := values["dormant_probe_interval_ms"].(int64); ok {
				resolved.config.Settings.DormantProbeIntervalMS = value
			}
			if value, ok := values["agents_after_server_restart"].(string); ok {
				resolved.config.AgentsAfterServerRestart = plugins.AgentsAfterServerRestart(value)
			}
		}
	}
	return resolved, nil
}

func lifecycleOnDemand(data []byte) (bool, error) {
	fields, err := rawObject(data)
	if err != nil {
		return false, err
	}
	raw, ok := fields["on_demand"]
	if !ok {
		return false, errors.New("invalid project config version or fields")
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, err
	}
	return value, nil
}

func startOrReuse(ctx context.Context, resolved resolvedProject, options startOptions) (Status, *exec.Cmd, error) {
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return Status{}, nil, err
	}
	defer lock.Release()
	status, descriptor, err := inspectDescriptorLocked(ctx, resolved, true)
	if err != nil {
		return Status{}, nil, err
	}
	if descriptor != nil {
		if descriptor.State == localruntime.StateStarting {
			completed, completeErr := completeStartingLocked(ctx, resolved, lock, *descriptor)
			if completeErr != nil {
				return Status{}, nil, completeErr
			}
			status = completed
			descriptor.State = localruntime.StateReady
		}
		if descriptor.State == localruntime.StateStopping || status.State == "stopping" {
			return Status{}, nil, errServerStopping
		}
		if options.manual && !status.ManualHold {
			if err := postControl(ctx, descriptor.SocketPath, "/control/manual-hold", false); err != nil {
				return Status{}, nil, err
			}
			status.ManualHold = true
		}
		return status, nil, nil
	}
	executable, err := selectedCoreExecutable(resolved.project.Root)
	if err != nil {
		return Status{}, nil, err
	}
	resolved.config, err = readConfig(filepath.Join(resolved.paths.ConfigDir, "config.json"))
	if err != nil {
		return Status{}, nil, err
	}
	resolved.onDemandKnown = true
	resolved.lifecycleError = nil
	if options.requireOnDemand && !resolved.config.OnDemand {
		return Status{}, nil, ErrOnDemandDisabled
	}
	if err := reconcileUnpublishedSocket(ctx, resolved.paths.SocketPath); err != nil {
		return Status{}, nil, err
	}

	nonce, err := localruntime.NewInstanceNonce()
	if err != nil {
		return Status{}, nil, err
	}
	if options.idleGrace <= 0 {
		options.idleGrace = DefaultIdleGrace
	}
	handshakeRead, handshakeWrite, err := os.Pipe()
	if err != nil {
		return Status{}, nil, err
	}
	defer handshakeRead.Close()
	handshakeConfirmed := false
	defer func() {
		if !handshakeConfirmed {
			handshakeWrite.Close()
		}
	}()
	command := exec.Command(executable, "__server-child")
	command.ExtraFiles = []*os.File{handshakeRead}
	command.Env = append(os.Environ(),
		childMarkerEnvironment+"=1",
		childRootEnvironment+"="+resolved.project.Root,
		childProjectEnvironment+"="+resolved.project.Binding.ProjectID,
		childNonceEnvironment+"="+nonce,
		childSocketEnvironment+"="+resolved.paths.SocketPath,
		childLockEnvironment+"="+resolved.paths.LifecycleLock,
		childDescEnvironment+"="+resolved.paths.DescriptorPath,
		childManualEnvironment+"="+boolEnvironment(options.manual),
		childIdleEnvironment+"="+options.idleGrace.String(),
		childHandshakeEnvironment+"=3",
	)
	command.Stdin = nil
	command.Stdout = nil
	// The child's own error (an unsupported database, for one) is kept in a
	// private log and reported if it never becomes ready.
	stderrLog, err := openServerStderr(resolved.paths.StateDir)
	if err != nil {
		return Status{}, nil, err
	}
	command.Stderr = stderrLog
	configureServerChildCommand(command, resolved.project.Root, options.foreground)
	err = command.Start()
	stderrLog.Close()
	if err != nil {
		return Status{}, nil, err
	}
	startupFailed := func(stage string, err error) error {
		if childExited(command.Process.Pid) {
			if printed := serverStartupFailure(resolved.paths.StateDir); printed != "" {
				return fmt.Errorf("the server exited during startup: %s", printed)
			}
			return fmt.Errorf("%s: the server exited during startup: %w", stage, err)
		}
		return fmt.Errorf("%s: %w", stage, err)
	}
	handshakeRead.Close()
	startTicks, err := localruntime.ProcessStartTicks(command.Process.Pid)
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return Status{}, nil, err
	}
	descriptorValue := localruntime.Descriptor{
		FormatVersion:     localruntime.DescriptorFormatVersion,
		ProtocolVersion:   localruntime.ProtocolVersion,
		ProjectID:         resolved.project.Binding.ProjectID,
		PID:               command.Process.Pid,
		ProcessStartTicks: startTicks,
		InstanceNonce:     nonce,
		SocketPath:        resolved.paths.SocketPath,
		State:             localruntime.StateStarting,
	}
	readyContext, cancel := context.WithTimeout(ctx, localruntime.DefaultReadinessTimeout)
	defer cancel()
	var health healthDocument
	for {
		health, err = getHealth(readyContext, resolved.paths.SocketPath)
		if err == nil {
			err = localruntime.ValidateHealthIdentity(descriptorValue, localruntime.HealthIdentity{
				ProtocolVersion: health.ProtocolVersion,
				ProjectID:       health.ProjectID,
				InstanceNonce:   health.InstanceNonce,
			})
		}
		if err == nil && health.State != "starting" {
			err = fmt.Errorf("server reported unexpected pre-publication state %q", health.State)
		}
		if err == nil {
			break
		}
		if readyContext.Err() != nil || !processMatches(descriptorValue) || childExited(command.Process.Pid) {
			failure := startupFailed("server readiness failed", err)
			abortStarted(command, resolved.paths)
			return Status{}, nil, failure
		}
		time.Sleep(10 * time.Millisecond)
	}
	activator, err := localruntime.NewActivator(resolved.paths, lock)
	if err != nil {
		abortStarted(command, resolved.paths)
		return Status{}, nil, err
	}
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" && os.Getenv("TEAMUP_TEST_CRASH_BEFORE_PUBLISH") == "1" {
		os.Exit(87)
	}
	if err := activator.Publish(descriptorValue); err != nil {
		abortStarted(command, resolved.paths)
		return Status{}, nil, err
	}
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" && os.Getenv("TEAMUP_TEST_CRASH_BEFORE_HANDSHAKE") == "1" {
		os.Exit(88)
	}
	if _, err := handshakeWrite.Write([]byte{1}); err != nil {
		abortStarted(command, resolved.paths)
		return Status{}, nil, fmt.Errorf("confirm descriptor publication: %w", err)
	}
	_ = handshakeWrite.Close()
	handshakeConfirmed = true
	for {
		health, err = getHealth(readyContext, resolved.paths.SocketPath)
		if err == nil {
			err = localruntime.ValidateHealthIdentity(descriptorValue, localruntime.HealthIdentity{
				ProtocolVersion: health.ProtocolVersion,
				ProjectID:       health.ProjectID,
				InstanceNonce:   health.InstanceNonce,
			})
		}
		if err == nil && health.State == "ready" {
			break
		}
		if err == nil {
			err = fmt.Errorf("server reported post-publication state %q", health.State)
		}
		if readyContext.Err() != nil || !processMatches(descriptorValue) || childExited(command.Process.Pid) {
			failure := startupFailed("server publication handshake failed", err)
			abortStarted(command, resolved.paths)
			return Status{}, nil, failure
		}
		time.Sleep(10 * time.Millisecond)
	}
	descriptorValue.State = localruntime.StateReady
	if err := activator.Publish(descriptorValue); err != nil {
		abortStarted(command, resolved.paths)
		return Status{}, nil, err
	}
	if err := writeStartupDiagnostic(resolved.paths.StateDir, startupDiagnostic{
		Time: time.Now().UTC(), RoomID: resolved.project.Binding.ProjectID,
		ExecutableVersion: buildinfo.Current().Version,
		ProtocolVersion:   localruntime.ProtocolVersion,
		OnDemand:          resolved.config.OnDemand, ManualHold: options.manual,
		IdleGrace: options.idleGrace.String(),
	}); err != nil {
		// A missing diagnostic must not turn a healthy room into an unavailable
		// one. Keep the warning fixed so paths or sensitive filesystem details
		// cannot escape through a connector's stderr.
		_, _ = fmt.Fprintln(os.Stderr, "teamup: startup diagnostic unavailable")
	}
	status = statusFrom(resolved, descriptorValue, health)
	if !options.foreground {
		// A long-lived activator, such as a connector, would otherwise keep
		// the exited server as a zombie whose PID and start identity still
		// match the descriptor, so stop would report it alive. The server's
		// own session keeps it independent of this process's lifetime.
		go func() { _ = command.Wait() }()
		return status, nil, nil
	}
	return status, command, nil
}

func configureServerChildCommand(command *exec.Cmd, workingDirectory string, foreground bool) {
	command.Dir = workingDirectory
	if foreground {
		command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
		return
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func inspectLocked(ctx context.Context, resolved resolvedProject, cleanStale bool) (Status, error) {
	status, _, err := inspectDescriptorLocked(ctx, resolved, cleanStale)
	return status, err
}

// inspectStatusLocked reports descriptor facts even when a live process has
// stopped answering health probes. Effectful callers use the stricter
// inspectDescriptorLocked path and never act on this partial snapshot.
func inspectStatusLocked(ctx context.Context, resolved resolvedProject) (Status, error) {
	base := statusUnlocked(resolved)
	descriptor, err := localruntime.ReadDescriptor(resolved.paths.DescriptorPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		return base, nil
	}
	if err != nil {
		return Status{}, err
	}
	if descriptor.ProjectID != resolved.project.Binding.ProjectID || descriptor.SocketPath != resolved.paths.SocketPath {
		return Status{}, errors.New("runtime descriptor does not match selected project paths")
	}
	base.PID = descriptor.PID
	base.ProcessStartTicks = descriptor.ProcessStartTicks
	base.ProtocolVersion = descriptor.ProtocolVersion
	base.SocketPath = descriptor.SocketPath
	base.Compatibility = "compatible"
	if err := localruntime.ValidateLiveProcess(descriptor); err != nil {
		base.State = "stale"
		return base, nil
	}
	if err := validateSocket(descriptor.SocketPath); err != nil {
		return Status{}, fmt.Errorf("live server has unsafe socket: %w", err)
	}
	health, err := getHealth(ctx, descriptor.SocketPath)
	if err != nil {
		if ctx.Err() != nil {
			return Status{}, ctx.Err()
		}
		switch descriptor.State {
		case localruntime.StateStarting:
			base.State = "starting"
		case localruntime.StateStopping:
			base.State = "stopping"
		default:
			base.State = "stale"
		}
		return base, nil
	}
	if err := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
		ProtocolVersion: health.ProtocolVersion,
		ProjectID:       health.ProjectID,
		InstanceNonce:   health.InstanceNonce,
	}); err != nil {
		return Status{}, err
	}
	return statusFrom(resolved, descriptor, health), nil
}

func inspectDescriptorLocked(ctx context.Context, resolved resolvedProject, cleanStale bool) (Status, *localruntime.Descriptor, error) {
	return inspectDescriptor(ctx, resolved, cleanStale, false)
}

func inspectDescriptorPassive(ctx context.Context, resolved resolvedProject) (Status, *localruntime.Descriptor, error) {
	return inspectDescriptor(ctx, resolved, false, true)
}

func inspectDescriptor(ctx context.Context, resolved resolvedProject, cleanStale, preserveProcessUncertainty bool) (Status, *localruntime.Descriptor, error) {
	base := statusUnlocked(resolved)
	descriptor, err := localruntime.ReadDescriptor(resolved.paths.DescriptorPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		base.State = "not_running"
		return base, nil, nil
	}
	if err != nil {
		return Status{}, nil, err
	}
	if descriptor.ProjectID != resolved.project.Binding.ProjectID || descriptor.SocketPath != resolved.paths.SocketPath {
		return Status{}, nil, errors.New("runtime descriptor does not match selected project paths")
	}
	processState, processErr := inspectLiveProcess(descriptor)
	if processState != localruntime.LiveProcessSame {
		if preserveProcessUncertainty && processState == localruntime.LiveProcessUnknown {
			return Status{}, nil, processErr
		}
		base.State = "stale"
		if cleanStale {
			if err := reconcileStaleSocket(ctx, resolved.paths.SocketPath); err != nil {
				return Status{}, nil, err
			}
			if err := removeDescriptor(resolved.paths.DescriptorPath); err != nil {
				return Status{}, nil, err
			}
			base.State = "not_running"
		}
		return base, nil, nil
	}
	if err := validateSocket(resolved.paths.SocketPath); err != nil {
		if cleanStale && descriptor.State == localruntime.StateStarting && errors.Is(err, os.ErrNotExist) {
			if waitForProcessMismatch(ctx, descriptor, 2*time.Second) {
				if cleanupErr := cleanupPublishedFiles(resolved.paths.SocketPath, resolved.paths.DescriptorPath); cleanupErr != nil {
					return Status{}, nil, cleanupErr
				}
				base.State = "not_running"
				return base, nil, nil
			}
		}
		return Status{}, nil, fmt.Errorf("live server has unsafe socket: %w", err)
	}
	health, err := getHealth(ctx, resolved.paths.SocketPath)
	if err != nil {
		if cleanStale && descriptor.State == localruntime.StateStarting && connectionRefused(err) {
			if waitForProcessMismatch(ctx, descriptor, 2*time.Second) {
				if cleanupErr := cleanupPublishedFiles(resolved.paths.SocketPath, resolved.paths.DescriptorPath); cleanupErr != nil {
					return Status{}, nil, cleanupErr
				}
				base.State = "not_running"
				return base, nil, nil
			}
		}
		return Status{}, nil, fmt.Errorf("live server health is unavailable: %w", err)
	}
	if err := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
		ProtocolVersion: health.ProtocolVersion,
		ProjectID:       health.ProjectID,
		InstanceNonce:   health.InstanceNonce,
	}); err != nil {
		return Status{}, nil, err
	}
	status := statusFrom(resolved, descriptor, health)
	return status, &descriptor, nil
}

func statusUnlocked(resolved resolvedProject) Status {
	return Status{ProjectID: resolved.project.Binding.ProjectID, State: "not_running", OnDemand: resolved.config.OnDemand, OnDemandUnknown: !resolved.onDemandKnown, LifecycleWarning: lifecycleWarning(resolved), Compatibility: "unknown"}
}

func statusFrom(resolved resolvedProject, descriptor localruntime.Descriptor, health healthDocument) Status {
	state := "running"
	if descriptor.State == localruntime.StateStarting || health.State == "starting" {
		state = "starting"
	} else if descriptor.State == localruntime.StateStopping || health.State == "stopping" {
		state = "stopping"
	} else if health.State != "ready" {
		state = "starting"
	}
	return Status{
		ProjectID:         resolved.project.Binding.ProjectID,
		State:             state,
		PID:               descriptor.PID,
		SocketPath:        descriptor.SocketPath,
		ProcessStartTicks: descriptor.ProcessStartTicks,
		ProtocolVersion:   descriptor.ProtocolVersion,
		Compatibility:     "compatible",
		Reachable:         true,
		LiveDataAvailable: true,
		OnDemand:          resolved.config.OnDemand,
		OnDemandUnknown:   !resolved.onDemandKnown,
		LifecycleWarning:  lifecycleWarning(resolved),
		ManualHold:        health.ManualHold,
		Phase:             health.Phase,
		LastUseAt:         health.LastUseAt,
		IdleDeadlineAt:    health.IdleDeadlineAt,
		WorkHolds:         health.WorkHolds,
	}
}

func lifecycleWarning(resolved resolvedProject) string {
	if resolved.lifecycleError == nil {
		return ""
	}
	return resolved.lifecycleError.Error()
}

func getHealth(ctx context.Context, socketPath string) (healthDocument, error) {
	if err := validateSocket(socketPath); err != nil {
		return healthDocument{}, err
	}
	client := unixHTTPClient(socketPath)
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://teamup/health", nil)
	if err != nil {
		return healthDocument{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return healthDocument{}, healthUnavailableError{err: err}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return healthDocument{}, fmt.Errorf("health returned HTTP %d", response.StatusCode)
	}
	var health healthDocument
	decoder := json.NewDecoder(io.LimitReader(response.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&health); err != nil {
		return healthDocument{}, err
	}
	return health, nil
}

func postControl(ctx context.Context, socketPath, endpoint string, lockHeld bool) error {
	if err := validateSocket(socketPath); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamup"+endpoint, nil)
	if err != nil {
		return err
	}
	if lockHeld {
		request.Header.Set("X-Teamup-Lifecycle-Lock", "held")
	}
	client := unixHTTPClient(socketPath)
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("control request returned HTTP %d", response.StatusCode)
	}
	return nil
}

func unixHTTPClient(socketPath string) *http.Client {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return localruntime.DialVerified(ctx, socketPath)
	}, DisableKeepAlives: true}
	return &http.Client{Transport: transport, Timeout: 2 * time.Second}
}

func validateSocket(path string) error {
	return localruntime.ValidateSocketPath(path)
}

func cleanupSocket(path string) error {
	return validateSocket(path)
}

func cleanupPublishedFiles(socketPath, descriptorPath string) error {
	if err := cleanupSocket(socketPath); err != nil {
		return err
	}
	err := os.Remove(descriptorPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func removeDescriptor(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func reconcileUnpublishedSocket(ctx context.Context, path string) error {
	if err := validateSocket(path); err != nil {
		return err
	}
	probeContext, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, healthErr := getHealth(probeContext, path)
	if connectionRefused(healthErr) {
		return nil
	}
	if healthErr == nil {
		return errors.New("live server endpoint exists without a published descriptor")
	}
	return fmt.Errorf("ambiguous unpublished server endpoint: %w", healthErr)
}

func reconcileStaleSocket(ctx context.Context, path string) error {
	if err := validateSocket(path); err != nil {
		return err
	}
	probeContext, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, healthErr := getHealth(probeContext, path)
	if healthErr == nil {
		return errors.New("stale descriptor points at a responding socket; refusing cleanup")
	}
	if !connectionRefused(healthErr) {
		return fmt.Errorf("ambiguous stale server socket: %w", healthErr)
	}
	return nil
}

func connectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}

func selectedIdleGrace() time.Duration {
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") == "1" {
		if configured := os.Getenv("TEAMUP_TEST_IDLE_GRACE"); configured != "" {
			if duration, err := time.ParseDuration(configured); err == nil && duration > 0 {
				return duration
			}
		}
	}
	return DefaultIdleGrace
}

// SetFixtureHold sets or clears the test-only work hold.
func SetFixtureHold(ctx context.Context, start string, active bool) error {
	resolved, err := resolve(ctx, start)
	if err != nil {
		return err
	}
	status, descriptor, err := inspectDescriptorLockedWithoutLock(ctx, resolved)
	_ = status
	if err != nil {
		return err
	}
	if descriptor == nil {
		return errors.New("server is not running")
	}
	return postControl(ctx, descriptor.SocketPath, "/_test/hold?active="+boolWord(active), false)
}

func inspectDescriptorLockedWithoutLock(ctx context.Context, resolved resolvedProject) (Status, *localruntime.Descriptor, error) {
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return Status{}, nil, err
	}
	defer lock.Release()
	return inspectDescriptorLocked(ctx, resolved, false)
}

func boolWord(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func processMatches(descriptor localruntime.Descriptor) bool {
	ticks, err := localruntime.ProcessStartTicks(descriptor.PID)
	return err == nil && ticks == descriptor.ProcessStartTicks
}

func signalIdentifiedProcess(descriptor localruntime.Descriptor, signal syscall.Signal) error {
	if !processMatches(descriptor) {
		return errors.New("refusing to signal process with mismatched start identity")
	}
	return syscall.Kill(descriptor.PID, signal)
}

func boolEnvironment(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

func selectedCoreExecutable(projectRoot string) (string, error) {
	bin := filepath.Join(projectRoot, ".teamup", "bin")
	info, err := os.Lstat(bin)
	if err != nil {
		return "", fmt.Errorf("inspect project executable directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o700 {
		return "", errors.New("unsafe project executable directory")
	}
	selected := filepath.Join(bin, "teamup-core")
	if err := toolchain.VerifyCore(projectRoot, selected); err != nil {
		return "", fmt.Errorf("verify selected project executable: %w", err)
	}
	current, err := os.Executable()
	if err != nil {
		return "", err
	}
	currentInfo, err := os.Stat(current)
	if err != nil {
		return "", err
	}
	selectedInfo, err := os.Stat(selected)
	if err != nil {
		return "", err
	}
	if !os.SameFile(currentInfo, selectedInfo) {
		return "", errors.New("current executable is not the selected project executable")
	}
	return selected, nil
}

func abortStarted(command *exec.Cmd, paths localruntime.Paths) {
	_ = command.Process.Kill()
	_ = command.Wait()
	_ = cleanupPublishedFiles(paths.SocketPath, paths.DescriptorPath)
}

func completeStartingLocked(ctx context.Context, resolved resolvedProject, lock *localruntime.LifecycleLock, descriptor localruntime.Descriptor) (Status, error) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !processMatches(descriptor) {
			if err := cleanupPublishedFiles(resolved.paths.SocketPath, resolved.paths.DescriptorPath); err != nil {
				return Status{}, err
			}
			return Status{}, errors.New("starting server exited before publication completed")
		}
		health, err := getHealth(ctx, descriptor.SocketPath)
		if err == nil {
			if identityErr := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
				ProtocolVersion: health.ProtocolVersion,
				ProjectID:       health.ProjectID,
				InstanceNonce:   health.InstanceNonce,
			}); identityErr != nil {
				return Status{}, identityErr
			}
			if health.State == "ready" {
				descriptor.State = localruntime.StateReady
				activator, err := localruntime.NewActivator(resolved.paths, lock)
				if err != nil {
					return Status{}, err
				}
				if err := activator.Publish(descriptor); err != nil {
					return Status{}, err
				}
				return statusFrom(resolved, descriptor, health), nil
			}
		}
		select {
		case <-ctx.Done():
			return Status{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return Status{}, errors.New("starting server did not complete publication")
}

func waitForProcessMismatch(ctx context.Context, descriptor localruntime.Descriptor, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for processMatches(descriptor) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
	return !processMatches(descriptor)
}
