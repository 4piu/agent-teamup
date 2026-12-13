//go:build linux || darwin || windows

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
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

var ErrOnDemandDisabled = errors.New("on-demand activation is disabled")
var errServerStopping = errors.New("server is stopping")

const stopTimeout = 5 * time.Second

// Status is a non-secret snapshot of one project runtime.
type Status struct {
	RunningVersion    string `json:"running_version,omitempty"`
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
	// JobBound is set only for a detached room started by this invocation.
	JobBound bool `json:"-"`
	// Phase is active or held while the server is running,
	// and null otherwise. Unavailable timestamps and a missing hold
	// observation are explicit nulls.
	Phase          *string `json:"phase"`
	LastUseAt      *string `json:"last_use_at"`
	IdleDeadlineAt *string `json:"idle_deadline_at"`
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
		if localruntime.IsRootRefusal(err) {
			return Status{}, err
		}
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

type resolvedProject struct {
	stopping       bool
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
	_, bindingErr := os.Lstat(filepath.Join(path, ".teamup", "project.json"))
	newRoom := errors.Is(bindingErr, os.ErrNotExist)
	selected, err := project.Init(ctx, path)
	if err != nil {
		return project.Project{}, err
	}
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return project.Project{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	if err != nil {
		return project.Project{}, err
	}
	defer lock.Release()
	if err := localruntime.PreparePathsAfterLock(paths); err != nil {
		return project.Project{}, err
	}
	// The built-in room instructions are written once, for a new room. A
	// room that is initialized again keeps whatever was done with the file.
	if newRoom {
		if err := configprovider.WriteBuiltInRoomInstructions(configFolder(paths.ConfigDir)); err != nil {
			return project.Project{}, fmt.Errorf("write the built-in room instructions: %w", err)
		}
	}
	return selected, nil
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
		status, _, err := startOrReuse(waitCtx, resolved, startOptions{requireOnDemand: true})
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

// Up starts or reuses a server with an in-memory manual hold. It calls onReady
// with the project root and job membership when the server is ready.
// In foreground mode, Up then waits for a child it started to exit.
func Up(ctx context.Context, start string, foreground bool, onReady func(root string, jobBound bool)) (Status, error) {
	return UpWithReady(ctx, start, foreground, func(root string, status Status) error {
		if onReady != nil {
			onReady(root, status.JobBound)
		}
		return nil
	})
}

// UpWithReady permits the launcher to complete operator startup before
// reporting readiness or waiting for a foreground child.
func UpWithReady(ctx context.Context, start string, foreground bool, onReady func(string, Status) error) (Status, error) {
	resolved, err := resolveLifecycle(ctx, start)
	if err != nil {
		return Status{}, err
	}
	status, child, err := startOrReuse(ctx, resolved, startOptions{manual: true, foreground: foreground})
	if err != nil {
		return status, err
	}
	if child != nil {
		defer child.parentPipe.Close()
	}
	if err := onReady(resolved.project.Root, status); err != nil {
		if child != nil {
			child.parentPipe.Close()
			_ = parentexit.WaitOwned(child.Cmd)
		}
		return status, err
	}
	if child == nil || !foreground {
		return status, nil
	}
	err = parentexit.WaitOwned(child.Cmd)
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
	resolved.stopping = true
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
		if err := checkUnpublishedIdentity(ctx, resolved); err != nil {
			return Status{}, nil, false, err
		}
		base.State = "not_running"
		return base, nil, false, nil
	}
	if err != nil {
		return Status{}, nil, false, err
	}
	if descriptor.ProjectID != resolved.project.Binding.ProjectID || descriptor.SocketPath != resolved.paths.SocketPath {
		return Status{}, nil, false, errors.New("runtime descriptor does not match selected project paths")
	}
	processState, processErr := inspectLiveProcess(descriptor)
	if processState != localruntime.LiveProcessAbsent {
		if err := checkDescriptorRoot(resolved, descriptor); err != nil {
			return Status{}, nil, false, err
		}
	}
	if err := processErr; err != nil {
		if identityErr := checkUnpublishedIdentity(ctx, resolved); identityErr != nil {
			return Status{}, nil, false, identityErr
		}
		return Status{}, nil, false, err
	}
	if err := validateSocket(descriptor.SocketPath); err != nil {
		return Status{}, nil, false, fmt.Errorf("room socket cannot be used; restart the room: %w", err)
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
	if err := checkHealthRoot(resolved, health); err != nil {
		return Status{}, nil, false, err
	}
	if err := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
		ProjectRoot: health.ProjectRoot, ProjectRootDevice: health.ProjectRootDevice, ProjectRootInode: health.ProjectRootInode,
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
	config, err := readConfig(resolved.paths.ConfigDir)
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
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return resolvedProject{}, err
	}
	defaults := settings.Defaults()
	room := configprovider.DefaultRoom()
	config := projectConfig{OnDemand: true, Settings: &defaults, Room: room}
	resolved := resolvedProject{project: selected, paths: paths, config: config, onDemandKnown: true}
	// Parent and child use the same schema source and startup classification.
	// Only a whole settings-file refusal prevents launching the child.
	state, problems := checkRoomConfig(configFolder(paths.ConfigDir))
	if fatal := configprovider.Refusals(problems); len(fatal) > 0 {
		resolved.lifecycleError = ConfigProblems(fatal)
		resolved.onDemandKnown = false
	} else {
		resolved.config = fromState(state)
	}
	return resolved, nil
}

type foregroundChild struct {
	*exec.Cmd
	parentPipe *parentexit.Pipe
}

func startOrReuse(ctx context.Context, resolved resolvedProject, options startOptions) (Status, *foregroundChild, error) {
	lock, err := localruntime.AcquireLifecycleLock(ctx, resolved.paths.LifecycleLock)
	if err != nil {
		return Status{}, nil, err
	}
	defer lock.Release()
	if err := localruntime.PreparePathsAfterLock(resolved.paths); err != nil {
		return Status{}, nil, err
	}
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
	if err := reconcileUnpublishedSocket(ctx, resolved); err != nil {
		return Status{}, nil, err
	}
	plugininstall.MaintainLocked(ctx, resolved.project.Root, os.Stderr)
	launcherCore, _ := ctx.Value(launcherCoreContext{}).(string)
	executable, err := selectedCoreExecutable(resolved.project.Root, resolved.project.Binding.ProjectID, launcherCore)
	if err != nil {
		return Status{}, nil, err
	}
	resolved.config, err = readConfig(resolved.paths.ConfigDir)
	if err != nil {
		return Status{}, nil, err
	}
	resolved.onDemandKnown = true
	resolved.lifecycleError = nil
	if options.requireOnDemand && !resolved.config.OnDemand {
		return Status{}, nil, ErrOnDemandDisabled
	}

	nonce, err := localruntime.NewInstanceNonce()
	if err != nil {
		return Status{}, nil, err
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
	command.Env = append(os.Environ(),
		childMarkerEnvironment+"=1",
		childRootEnvironment+"="+resolved.project.Root,
		childProjectEnvironment+"="+resolved.project.Binding.ProjectID,
		childNonceEnvironment+"="+nonce,
		childSocketEnvironment+"="+resolved.paths.SocketPath,
		childLockEnvironment+"="+resolved.paths.LifecycleLock,
		childDescEnvironment+"="+resolved.paths.DescriptorPath,
		childManualEnvironment+"="+boolEnvironment(options.manual),
	)
	command.Stdin = nil
	command.Stdout = nil
	// The child's own error (an unsupported database, for one) is kept in a
	// private log and reported if it never becomes ready.
	stderrLog, err := prepareServerLog(resolved.paths.StateDir, buildinfo.Current().Version, time.Now(), os.Stderr)
	if err != nil {
		return Status{}, nil, err
	}
	command.Stderr = stderrLog
	configureServerChildCommand(command, resolved.project.Root, options.foreground)
	if err := parentexit.Inherit(command, handshakeRead, childHandshakeEnvironment); err != nil {
		stderrLog.Close()
		return Status{}, nil, err
	}
	var parentPipe *parentexit.Pipe
	keepParentPipe := false
	defer func() {
		if !keepParentPipe {
			parentPipe.Close()
		}
	}()
	if options.foreground {
		parentPipe, err = parentexit.Attach(command)
		if err != nil {
			stderrLog.Close()
			return Status{}, nil, err
		}
	}
	jobBound, err := startServerCommand(command, parentPipe, options.foreground, resolved.paths.SocketPath)
	stderrLog.Close()
	if err != nil {
		return Status{}, nil, err
	}
	parentPipe.Started()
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
		_ = parentexit.WaitOwned(command)
		return Status{}, nil, err
	}
	rootDevice, rootInode, err := localruntime.RootFileIdentity(resolved.project.Root)
	if err != nil {
		abortStarted(command, resolved.paths)
		return Status{}, nil, err
	}
	descriptorValue := localruntime.Descriptor{
		ProjectRoot: resolved.project.Root, ProjectRootDevice: rootDevice, ProjectRootInode: rootInode,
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
				ProjectRoot: health.ProjectRoot, ProjectRootDevice: health.ProjectRootDevice, ProjectRootInode: health.ProjectRootInode,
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
				ProjectRoot: health.ProjectRoot, ProjectRootDevice: health.ProjectRootDevice, ProjectRootInode: health.ProjectRootInode,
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
	status = statusFrom(resolved, descriptorValue, health)
	status.JobBound = jobBound
	if !options.foreground {
		// A long-lived activator, such as a connector, would otherwise keep
		// the exited server as a zombie whose PID and start identity still
		// match the descriptor, so stop would report it alive. The server's
		// own session keeps it independent of this process's lifetime.
		go func() { _ = parentexit.WaitOwned(command) }()
		return status, nil, nil
	}
	keepParentPipe = true
	return status, &foregroundChild{Cmd: command, parentPipe: parentPipe}, nil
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
		if err := checkUnpublishedIdentity(ctx, resolved); err != nil {
			return Status{}, err
		}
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
	processState, processErr := inspectLiveProcess(descriptor)
	if processState != localruntime.LiveProcessAbsent {
		if err := checkDescriptorRoot(resolved, descriptor); err != nil {
			return Status{}, err
		}
	}
	if processErr != nil {
		base.State = "stale"
		return base, nil
	}
	if err := validateSocket(descriptor.SocketPath); err != nil {
		return Status{}, fmt.Errorf("room socket cannot be used; restart the room: %w", err)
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
	if err := checkHealthRoot(resolved, health); err != nil {
		return Status{}, err
	}
	if err := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
		ProjectRoot: health.ProjectRoot, ProjectRootDevice: health.ProjectRootDevice, ProjectRootInode: health.ProjectRootInode,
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
		if err := checkUnpublishedIdentity(ctx, resolved); err != nil {
			return Status{}, nil, err
		}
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
	if processState != localruntime.LiveProcessAbsent {
		if err := checkDescriptorRoot(resolved, descriptor); err != nil {
			return Status{}, nil, err
		}
	}
	if processState != localruntime.LiveProcessSame {
		if preserveProcessUncertainty && processState == localruntime.LiveProcessUnknown {
			return Status{}, nil, processErr
		}
		base.State = "stale"
		if cleanStale {
			if err := reconcileStaleSocket(ctx, resolved); err != nil {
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
		return Status{}, nil, fmt.Errorf("room socket cannot be used; restart the room: %w", err)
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
	if err := checkHealthRoot(resolved, health); err != nil {
		return Status{}, nil, err
	}
	if err := localruntime.ValidateHealthIdentity(descriptor, localruntime.HealthIdentity{
		ProjectRoot: health.ProjectRoot, ProjectRootDevice: health.ProjectRootDevice, ProjectRootInode: health.ProjectRootInode,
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
		RunningVersion:    health.Version,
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
	decoder := json.NewDecoder(io.LimitReader(response.Body, 16*1024))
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

func connectionRefused(err error) bool {
	return isUnboundEndpoint(err)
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

func boolEnvironment(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

type launcherCoreContext struct{}

// WithLauncherCore lets a launcher start the same verified executable it
// would otherwise dispatch to. Direct core calls still verify themselves.
func WithLauncherCore(ctx context.Context, executable string) context.Context {
	return context.WithValue(ctx, launcherCoreContext{}, executable)
}

func selectedCoreExecutable(projectRoot, projectID, launcherCore string) (string, error) {
	bin := filepath.Join(projectRoot, ".teamup", "programs", "core")
	selected := filepath.Join(bin, toolchain.ProgramName("teamup-core"))
	launch, err := toolchain.CoreForLaunch(projectRoot, selected)
	if err != nil {
		return "", fmt.Errorf("verify selected project executable: %w", err)
	}
	if launcherCore != "" {
		if launcherCore != launch {
			return "", errors.New("project core selection changed before startup")
		}
		return launch, nil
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
	if !os.SameFile(currentInfo, selectedInfo) && !toolchain.IsCoreCopy(projectID, current) {
		return "", errors.New("current executable is not the selected project executable")
	}
	return launch, nil
}

func abortStarted(command *exec.Cmd, paths localruntime.Paths) {
	_ = command.Process.Kill()
	_ = parentexit.WaitOwned(command)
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
				ProjectRoot: health.ProjectRoot, ProjectRootDevice: health.ProjectRootDevice, ProjectRootInode: health.ProjectRootInode,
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

func checkDescriptorRoot(resolved resolvedProject, descriptor localruntime.Descriptor) error {
	return localruntime.CheckProjectRoot(resolved.project.Root, descriptor.ProjectRoot, descriptor.ProjectRootDevice, descriptor.ProjectRootInode, resolved.stopping)
}

func checkHealthRoot(resolved resolvedProject, health healthDocument) error {
	if health.ProtocolVersion != localruntime.ProtocolVersion {
		return fmt.Errorf("%w: unsupported health protocol_version %d", localruntime.ErrIncompatibleVersion, health.ProtocolVersion)
	}
	return localruntime.CheckProjectRoot(resolved.project.Root, health.ProjectRoot, health.ProjectRootDevice, health.ProjectRootInode, resolved.stopping)
}

// A missing descriptor does not prove the shared endpoint is absent.
func checkUnpublishedIdentity(ctx context.Context, resolved resolvedProject) error {
	health, err := getHealth(ctx, resolved.paths.SocketPath)
	if err != nil {
		return nil
	}
	return checkHealthRoot(resolved, health)
}
