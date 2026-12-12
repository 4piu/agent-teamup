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
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

const (
	ClientBootstrapFDEnvironment = "TEAMUP_CLIENT_BOOTSTRAP_FD"
	defaultClientBootstrapWait   = 2 * time.Second
	defaultClientStopGrace       = 2 * time.Second
)

var (
	ErrRegisteredPluginNotClient = errors.New("registered plugin is not a client")
	ErrClientStopFailed          = errors.New("client process cleanup failed")
)

// ClientLaunchContext is non-secret discovery state for one explicit
// foreground client invocation. The plugin's config directory is derived from
// the project root and selected plugin identity, never caller-supplied.
type ClientLaunchContext struct {
	ProjectID   string
	ProjectRoot string
	SocketPath  string
	// Arguments are user-supplied command-line arguments appended after the
	// manifest's own entrypoint arguments.
	Arguments []string
}

type clientBootstrapDocument struct {
	ProtocolVersion int     `json:"protocol_version"`
	ProjectID       string  `json:"project_id"`
	ProjectRoot     string  `json:"project_root"`
	SocketPath      string  `json:"socket_path"`
	PluginID        string  `json:"plugin_id"`
	ConfigPath      *string `json:"config_path"`
	DataPath        string  `json:"data_path"`
}

type clientProcess struct {
	command  *exec.Cmd
	done     chan struct{}
	waitErr  error
	jobBound bool
}

// RunRegisteredClient rereads and starts one registered client while holding
// the registry lock through process start and bootstrap publication. It then
// releases the registry and owns the exact child in the foreground until exit
// or caller cancellation. No Teamup credential is issued or passed.
func RunRegisteredClient(
	ctx context.Context,
	registry *Registry,
	pluginID string,
	launch ClientLaunchContext,
	stdout io.Writer,
	stderr io.Writer,
) error {
	process, err := startRegisteredClient(ctx, registry, pluginID, launch, stdout, stderr, false)
	if err != nil {
		return err
	}

	select {
	case <-process.done:
		if process.waitErr != nil {
			return fmt.Errorf("client process exited unsuccessfully: %w", process.waitErr)
		}
		return nil
	case <-ctx.Done():
		stopErr := stopClientProcess(process)
		return clientCancellationError(ctx.Err(), stopErr)
	}
}

// DetachedClient observes an exact client started by this invocation. The
// process is independent of the launcher after bootstrap is published.
type DetachedClient struct{ process *clientProcess }

func (client DetachedClient) PID() int              { return client.process.command.Process.Pid }
func (client DetachedClient) Done() <-chan struct{} { return client.process.done }
func (client DetachedClient) JobBound() bool        { return client.process.jobBound }

// Abort kills only the child this invocation started and waits for it to exit.
func (client DetachedClient) Abort() error {
	err := client.process.command.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	if err == nil {
		<-client.process.done
	}
	return err
}

func StartDetachedWebUI(ctx context.Context, registry *Registry, launch ClientLaunchContext) (DetachedClient, error) {
	process, err := startRegisteredClient(ctx, registry, "teamup.webui", launch, nil, nil, true)
	return DetachedClient{process: process}, err
}

func startRegisteredClient(ctx context.Context, registry *Registry, pluginID string, launch ClientLaunchContext, stdout, stderr io.Writer, detached bool) (*clientProcess, error) {
	if registry == nil {
		return nil, errors.New("client launch requires a plugin registry")
	}
	if err := validateClientLaunchContext(launch); err != nil {
		return nil, err
	}
	var process *clientProcess
	err := registry.WithRegistration(ctx, pluginID, func(registration Registration) error {
		manifest, err := resolveClientManifest(registration)
		if err != nil {
			return err
		}
		configPath := filepath.Join(launch.ProjectRoot, ".teamup", "data", "plugins", manifest.PluginID)
		document := clientBootstrapDocument{
			ProtocolVersion: PluginProtocolVersion,
			ProjectID:       launch.ProjectID, ProjectRoot: launch.ProjectRoot,
			SocketPath: launch.SocketPath, PluginID: manifest.PluginID,
			ConfigPath: &configPath,
			DataPath:   configPath,
		}
		payload, err := json.Marshal(document)
		if err != nil || len(payload) == 0 || len(payload) > MaxBootstrapBytes {
			return errors.New("client bootstrap document exceeds its bound")
		}
		process, err = startClientProcess(ctx, manifest, launch.Arguments, payload, stdout, stderr, detached)
		return err
	})
	return process, err
}

func clientCancellationError(contextErr, stopErr error) error {
	if stopErr == nil {
		return contextErr
	}
	return errors.Join(contextErr, fmt.Errorf("%w: %v", ErrClientStopFailed, stopErr))
}

func resolveClientManifest(registration Registration) (Manifest, error) {
	if registration.ComponentKind != ComponentClient {
		return Manifest{}, ErrRegisteredPluginNotClient
	}
	manifest, err := loadSelectedManifest(registration, false)
	if err != nil {
		return Manifest{}, err
	}
	if manifest.PluginID != registration.PluginID || manifest.ComponentKind != ComponentClient {
		return Manifest{}, errors.New("current client manifest identity or component kind differs from its registration")
	}
	return manifest, nil
}

func validateClientLaunchContext(launch ClientLaunchContext) error {
	if err := identity.Validate(launch.ProjectID, "prj"); err != nil {
		return fmt.Errorf("client launch project ID: %w", err)
	}
	if launch.ProjectRoot == "" || len(launch.ProjectRoot) > MaxPluginPathBytes ||
		strings.IndexByte(launch.ProjectRoot, 0) >= 0 || !filepath.IsAbs(launch.ProjectRoot) ||
		filepath.Clean(launch.ProjectRoot) != launch.ProjectRoot {
		return errors.New("client launch project root must be a canonical absolute path")
	}
	if err := localruntime.ValidateEndpoint(launch.ProjectID, os.Geteuid(), launch.SocketPath); err != nil {
		return fmt.Errorf("client launch socket address: %w", err)
	}
	return nil
}

func startClientProcess(
	ctx context.Context,
	manifest Manifest,
	arguments []string,
	payload []byte,
	stdout io.Writer,
	stderr io.Writer,
	detached bool,
) (*clientProcess, error) {
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create client bootstrap pipe: %w", err)
	}
	defer writePipe.Close()
	command := exec.Command(manifest.Entrypoint.Executable, append(append([]string(nil), manifest.Entrypoint.Arguments...), arguments...)...)
	command.Env = clientBootstrapEnvironment(os.Environ())
	if manifest.PluginID == "teamup.webui" {
		if path, declared := manifest.ConfigSchemas[configprovider.PluginFile(manifest.PluginID)]; declared {
			schema := filepath.Join(filepath.Dir(manifest.Path), path)
			command.Env = append(command.Env, webserver.SettingsSchemaEnvironment+"="+schema)
		}
	}
	command.Stdout, command.Stderr = stdout, stderr
	if err := parentexit.Inherit(command, readPipe, ClientBootstrapFDEnvironment); err != nil {
		readPipe.Close()
		return nil, err
	}
	var parentPipe *parentexit.Pipe
	var jobBound bool
	if detached {
		command.Env = append(command.Env, "TEAMUP_WEBUI_NO_BROWSER=1", "TEAMUP_WEBUI_BACKGROUND=1")
		jobBound, err = startDetachedClient(command)
	} else {
		configureOwnedProcess(command)
		parentPipe, err = parentexit.Attach(command)
		if err == nil {
			err = parentexit.StartOwned(command, parentPipe, false, (*exec.Cmd).Start)
		}
	}
	if err != nil {
		parentPipe.Close()
		readPipe.Close()
		return nil, fmt.Errorf("start client process: %w", err)
	}
	readPipe.Close()
	parentPipe.Started()
	process := &clientProcess{command: command, done: make(chan struct{}), jobBound: jobBound}
	go func() {
		process.waitErr = parentexit.WaitOwned(command)
		parentPipe.Close()
		close(process.done)
	}()

	written := make(chan error, 1)
	go func() {
		writeErr := writeAll(writePipe, payload)
		written <- errors.Join(writeErr, writePipe.Close())
	}()
	timer := time.NewTimer(defaultClientBootstrapWait)
	defer timer.Stop()
	select {
	case err = <-written:
	case <-process.done:
		if process.waitErr == nil {
			err = errors.New("client exited before bootstrap completed")
		} else {
			err = fmt.Errorf("client exited during bootstrap: %w", process.waitErr)
		}
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = errors.New("client bootstrap write timed out")
	}
	if err != nil {
		_ = writePipe.Close()
		if detached {
			return nil, clientStartFailure(err, (DetachedClient{process: process}).Abort())
		}
		return nil, clientStartFailure(err, stopClientProcess(process))
	}
	return process, nil
}

func clientStartFailure(startErr, stopErr error) error {
	if errors.Is(startErr, context.Canceled) || errors.Is(startErr, context.DeadlineExceeded) {
		return clientCancellationError(startErr, stopErr)
	}
	return errors.Join(startErr, stopErr)
}

func stopClientProcess(process *clientProcess) error {
	return stopClientProcessWithin(process, defaultClientStopGrace, defaultClientBootstrapWait)
}

func stopClientProcessWithin(process *clientProcess, stopGrace, killWait time.Duration) error {
	if process == nil {
		return nil
	}
	_ = signalOwnedProcess(process.command)
	timer := time.NewTimer(stopGrace)
	defer timer.Stop()
	select {
	case <-process.done:
		return expectedClientStopError(process.waitErr)
	case <-timer.C:
	}
	killErr := terminateOwnedProcess(process.command)
	timer.Reset(killWait)
	select {
	case <-process.done:
		return errors.Join(killErr, expectedClientStopError(process.waitErr))
	case <-timer.C:
		return errors.Join(killErr, errors.New("client process did not exit after termination"))
	}
}

func expectedClientStopError(err error) error {
	var exitErr *exec.ExitError
	if err == nil || errors.As(err, &exitErr) {
		return nil
	}
	return err
}

func clientBootstrapEnvironment(environment []string) []string {
	allowed := map[string]struct{}{
		"HOME": {}, "PATH": {}, "LANG": {}, "LC_ALL": {}, "LC_CTYPE": {}, "TZ": {}, "TMPDIR": {},
		"XDG_CONFIG_HOME": {}, "XDG_DATA_HOME": {}, "XDG_CACHE_HOME": {}, "XDG_STATE_HOME": {}, "XDG_RUNTIME_DIR": {},
		"DISPLAY": {}, "WAYLAND_DISPLAY": {}, "XAUTHORITY": {}, "DBUS_SESSION_BUS_ADDRESS": {}, "BROWSER": {},
		"TEAMUP_WEBUI_NO_BROWSER": {},
	}
	result := filterBootstrapEnvironment(environment, allowed)
	return append(result, ClientBootstrapFDEnvironment+"=3")
}
