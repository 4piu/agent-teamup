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

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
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
// foreground client invocation. ConfigPath is optional client-owned input; it
// is never interpreted by Teamup.
type ClientLaunchContext struct {
	ProjectID   string
	ProjectRoot string
	SocketPath  string
	ConfigPath  string
}

type clientBootstrapDocument struct {
	ProtocolVersion int     `json:"protocol_version"`
	ProjectID       string  `json:"project_id"`
	ProjectRoot     string  `json:"project_root"`
	SocketPath      string  `json:"socket_path"`
	PluginID        string  `json:"plugin_id"`
	ConfigPath      *string `json:"config_path"`
}

type clientProcess struct {
	command *exec.Cmd
	done    chan struct{}
	waitErr error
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
	if registry == nil {
		return errors.New("client launch requires a plugin registry")
	}
	if err := validateClientLaunchContext(launch); err != nil {
		return err
	}
	var process *clientProcess
	err := registry.WithRegistration(ctx, pluginID, func(registration Registration) error {
		manifest, err := resolveClientManifest(registration)
		if err != nil {
			return err
		}
		var configPath *string
		if launch.ConfigPath != "" {
			value := launch.ConfigPath
			configPath = &value
		}
		document := clientBootstrapDocument{
			ProtocolVersion: PluginProtocolVersion,
			ProjectID:       launch.ProjectID, ProjectRoot: launch.ProjectRoot,
			SocketPath: launch.SocketPath, PluginID: manifest.PluginID,
			ConfigPath: configPath,
		}
		payload, err := json.Marshal(document)
		if err != nil || len(payload) == 0 || len(payload) > MaxBootstrapBytes {
			return errors.New("client bootstrap document exceeds its bound")
		}
		process, err = startClientProcess(ctx, manifest, payload, stdout, stderr)
		return err
	})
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
	if !startupModePresent(manifest.StartupModes, StartupManual) {
		return Manifest{}, errors.New("registered client does not support manual startup")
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
	if err := localruntime.ValidateAbstractEndpoint(launch.ProjectID, os.Geteuid(), launch.SocketPath); err != nil {
		return fmt.Errorf("client launch socket address: %w", err)
	}
	if launch.ConfigPath != "" {
		if err := validateCanonicalPluginPath(launch.ConfigPath); err != nil {
			return fmt.Errorf("client launch config path: %w", err)
		}
	}
	return nil
}

func startClientProcess(
	ctx context.Context,
	manifest Manifest,
	payload []byte,
	stdout io.Writer,
	stderr io.Writer,
) (*clientProcess, error) {
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create client bootstrap pipe: %w", err)
	}
	defer writePipe.Close()
	command := exec.Command(manifest.Entrypoint.Executable, manifest.Entrypoint.Arguments...)
	command.Env = clientBootstrapEnvironment(os.Environ())
	command.ExtraFiles = []*os.File{readPipe}
	command.Stdout, command.Stderr = stdout, stderr
	configureOwnedProcess(command)
	if err := command.Start(); err != nil {
		readPipe.Close()
		return nil, fmt.Errorf("start client process: %w", err)
	}
	readPipe.Close()
	process := &clientProcess{command: command, done: make(chan struct{})}
	go func() {
		process.waitErr = command.Wait()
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
	}
	result := make([]string, 0, len(allowed)+1)
	for _, value := range environment {
		name, _, present := strings.Cut(value, "=")
		if _, accepted := allowed[name]; present && accepted {
			result = append(result, value)
		}
	}
	return append(result, ClientBootstrapFDEnvironment+"=3")
}
