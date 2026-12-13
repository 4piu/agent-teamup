package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func registeredComponent(pluginID string) (plugins.ComponentKind, bool, error) {
	registry, err := currentProjectRegistry()
	if err != nil {
		return "", false, err
	}
	registration, err := registry.Get(context.Background(), pluginID)
	if errors.Is(err, plugins.ErrRegistrationNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return registration.ComponentKind, true, nil
}

// webuiArguments accepts an optional --listen HOST:PORT and an optional
// --public-url URL, each at most once, and returns the arguments the Web UI
// client process receives. The Web UI validates the public URL fully.
func webuiArguments(args []string) ([]string, error) {
	return ParseWebUIArguments(args, "open")
}

// ParseWebUIArguments validates the listener options shared by open and web start.
func ParseWebUIArguments(args []string, command string) ([]string, error) {
	usage := errors.New("usage: teamup " + command + " [--listen HOST:PORT] [--public-url URL]")
	var forwarded []string
	seen := map[string]bool{}
	for index := 0; index < len(args); index++ {
		name, value, inline := strings.Cut(args[index], "=")
		if !inline {
			if index+1 >= len(args) {
				return nil, usage
			}
			index++
			value = args[index]
		}
		if value == "" || seen[name] {
			return nil, usage
		}
		seen[name] = true
		switch name {
		case "--listen":
			if _, _, err := net.SplitHostPort(value); err != nil {
				return nil, usage
			}
		case "--public-url":
			if parsed, err := url.Parse(value); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, usage
			}
		default:
			return nil, usage
		}
		forwarded = append(forwarded, name, value)
	}
	return forwarded, nil
}

func runRegisteredClientCommand(ctx context.Context, pluginID string, jsonOutput bool, clientArgs []string, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the current project is unavailable", "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the current project is unavailable", "discover project", err)
	}
	registry, err := plugins.NewProjectRegistry(selected.Root, plugins.NewProjectReferenceChecker(selected.Root, selected.Binding.ProjectID))
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "registry_unavailable", "the plugin registry is unavailable", "open plugin registry", err)
	}
	registration, err := registry.Get(context.Background(), pluginID)
	if err != nil {
		code, message := pluginError(err)
		return pluginRuntimeError(stderr, jsonOutput, code, message, "resolve client", err)
	}
	if registration.ComponentKind != plugins.ComponentClient {
		return pluginRuntimeError(stderr, jsonOutput, "incompatible", "the registered plugin is not a client", "resolve client", plugins.ErrRegisteredPluginNotClient)
	}

	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	status, err := runtimecore.Ensure(ctx, selected.Root)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "server_unavailable", "the project server is unavailable", "activate project server", err)
	}
	if status.ProjectID != selected.Binding.ProjectID || status.SocketPath == "" {
		return pluginRuntimeError(stderr, jsonOutput, "server_unavailable", "the project server identity is invalid", "activate project server", errors.New("runtime identity does not match the discovered project"))
	}

	if err := applyLauncherTurnOns(ctx, status.SocketPath); err != nil {
		return commandError(stderr, "apply pending plugin turn-ons", err)
	}

	if runtime.GOOS == "windows" && pluginID == "teamup.webui" {
		if _, err := localruntime.PrepareProjectLocks(selected.Root, status.ProjectID); err != nil {
			return pluginRuntimeError(stderr, jsonOutput, "client_launch_failed", "the client could not run", "prepare Web UI locks", err)
		}
	}

	clientStdout := stdout
	if jsonOutput {
		clientStdout = stderr
	}
	err = plugins.RunRegisteredClient(ctx, registry, pluginID, plugins.ClientLaunchContext{
		ProjectID: status.ProjectID, ProjectRoot: selected.Root, SocketPath: status.SocketPath,
		Arguments: clientArgs,
	}, clientStdout, stderr)
	if cleanClientCancellation(err) {
		return ExitOK
	}
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "client_launch_failed", "the client could not run", "run client", err)
	}
	if jsonOutput {
		return writePluginJSON(stdout, stderr, "plugin.run", map[string]any{
			"plugin_id": pluginID, "component_kind": plugins.ComponentClient, "state": "exited",
		})
	}
	_, _ = fmt.Fprintf(stdout, "Client %s exited.\n", pluginID)
	return ExitOK
}

func currentProjectRegistry() (*plugins.Registry, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return nil, err
	}
	return plugins.NewProjectRegistry(selected.Root, plugins.NewProjectReferenceChecker(selected.Root, selected.Binding.ProjectID))
}

func cleanClientCancellation(err error) bool {
	return errors.Is(err, context.Canceled) && !errors.Is(err, plugins.ErrClientStopFailed)
}
