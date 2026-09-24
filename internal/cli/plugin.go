package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
)

func runPlugin(args []string, stdout, stderr io.Writer) int {
	jsonRequested := pluginJSONRequested(args)
	if len(args) == 0 {
		return pluginUsageError(stderr, jsonRequested, "usage: teamup plugin install|select|remove|list|status|enable|disable|run|stop|restart")
	}
	ctx := context.Background()
	switch args[0] {
	case "install":
		if len(args) < 2 || args[1] != "--local" || len(args) < 3 || len(args) > 4 || (len(args) == 4 && args[3] != "--json") {
			return pluginUsageError(stderr, jsonRequested, "usage: teamup plugin install --local BUNDLE [--json]")
		}
		jsonOutput := len(args) == 4
		cwd, err := os.Getwd()
		if err != nil {
			return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the project is unavailable", "resolve project", err)
		}
		selected, err := project.Discover(ctx, cwd)
		if err != nil {
			return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the project is unavailable", "resolve project", err)
		}
		result, err := plugininstall.InstallLocal(ctx, selected.Root, args[2], plugins.NewProjectReferenceChecker(selected.Root, selected.Binding.ProjectID))
		if err != nil {
			return pluginRuntimeError(stderr, jsonOutput, "install_failed", "the local plugin bundle could not be installed", "install local plugin", err)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.install", map[string]any{"plugin_id": result.PluginID, "version": result.Version, "manifest_path": result.ManifestPath, "digest": result.Digest, "revision": result.Revision, "changed": result.Changed})
		}
		_, _ = fmt.Fprintf(stdout, "Plugin %s version %s installed at %s (revision %d).\n", result.PluginID, result.Version, result.ManifestPath, result.Revision)
		return ExitOK
	case "select":
		path, replace, jsonOutput, parseErr := parsePluginRegister(args[1:])
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		registry, openErr := currentProjectRegistry()
		if openErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "selection_unavailable", "the project plugin selection is unavailable", "open project plugin selection", openErr)
		}
		result, registerErr := registry.Register(ctx, path, replace)
		if registerErr != nil {
			code, message := pluginError(registerErr)
			return pluginRuntimeError(stderr, jsonOutput, code, message, "select plugin", registerErr)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.select", map[string]any{
				"changed": result.Changed, "plugin": result.Registration,
			})
		}
		state := "unchanged"
		if result.Changed {
			state = "selected"
		}
		_, _ = fmt.Fprintf(stdout, "Plugin %s %s at %q (version %s, revision %d).\n",
			result.Registration.PluginID, state, result.Registration.ManifestPath,
			result.Registration.ObservedVersion, result.Registration.Revision)
		return ExitOK
	case "remove":
		pluginID, jsonOutput, parseErr := parsePluginSingle(args[1:], "usage: teamup plugin remove <plugin-id> [--json]")
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		registry, openErr := currentProjectRegistry()
		if openErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "selection_unavailable", "the project plugin selection is unavailable", "open project plugin selection", openErr)
		}
		removed, unregisterErr := registry.Unregister(ctx, pluginID)
		if unregisterErr != nil {
			code, message := pluginError(unregisterErr)
			return pluginRuntimeError(stderr, jsonOutput, code, message, "remove plugin selection", unregisterErr)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.remove", map[string]any{"plugin": removed})
		}
		_, _ = fmt.Fprintf(stdout, "Plugin %s removed from this project; external files were not removed.\n", removed.PluginID)
		return ExitOK
	case "list":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return pluginUsageError(stderr, jsonRequested, "usage: teamup plugin list [--json]")
		}
		registry, openErr := currentProjectRegistry()
		if openErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "selection_unavailable", "the project plugin selection is unavailable", "open project plugin selection", openErr)
		}
		registrations, listErr := registry.List(ctx)
		if listErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "selection_unavailable", "the project plugin selection is unavailable", "list project plugins", listErr)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.list", map[string]any{"plugins": registrations})
		}
		if len(registrations) == 0 {
			_, _ = fmt.Fprintln(stdout, "No plugins selected for this project.")
			return ExitOK
		}
		for _, registration := range registrations {
			_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\t%q\n", registration.PluginID,
				registration.ComponentKind, registration.ObservedVersion, registration.ManifestPath)
		}
		return ExitOK
	case "status":
		pluginID, jsonOutput, parseErr := parsePluginOptional(args[1:], "usage: teamup plugin status [plugin-id] [--json]")
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		return runProjectPluginCommand(ctx, "status", pluginID, plugins.StartupManual, "", jsonOutput, stdout, stderr)
	case "enable":
		pluginID, startup, configPath, jsonOutput, parseErr := parsePluginEnable(args[1:])
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		return runProjectPluginCommand(ctx, "enable", pluginID, startup, configPath, jsonOutput, stdout, stderr)
	case "disable":
		pluginID, jsonOutput, parseErr := parsePluginSingle(args[1:], "usage: teamup plugin disable <plugin-id> [--json]")
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		return runProjectPluginCommand(ctx, "disable", pluginID, plugins.StartupManual, "", jsonOutput, stdout, stderr)
	case "run", "stop", "restart":
		usage := "usage: teamup plugin " + args[0] + " <plugin-id> [--json]"
		pluginID, jsonOutput, parseErr := parsePluginSingle(args[1:], usage)
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		kind, registered, lookupErr := registeredComponent(pluginID)
		if lookupErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "selection_unavailable", "the project plugin selection is unavailable", "resolve plugin", lookupErr)
		}
		if registered && kind == plugins.ComponentClient {
			if args[0] == "run" {
				return runRegisteredClientCommand(pluginID, jsonOutput, stdout, stderr)
			}
			return pluginRuntimeError(stderr, jsonOutput, "unsupported_operation", "foreground clients are stopped from their invoking command", args[0]+" client", errors.New("selected clients do not support project stop or restart"))
		}
		if args[0] == "run" {
			var stop context.CancelFunc
			ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
		}
		return runProjectPluginCommand(ctx, args[0], pluginID, plugins.StartupManual, "", jsonOutput, stdout, stderr)
	default:
		return pluginUsageError(stderr, jsonRequested, "unknown plugin command")
	}
}

func parsePluginOptional(args []string, usage string) (value string, jsonOutput bool, err error) {
	for _, argument := range args {
		switch {
		case argument == "--json":
			if jsonOutput {
				return "", false, errors.New("--json was specified more than once")
			}
			jsonOutput = true
		case strings.HasPrefix(argument, "--") || value != "":
			return "", false, errors.New(usage)
		default:
			value = argument
		}
	}
	return value, jsonOutput, nil
}

func parsePluginEnable(args []string) (pluginID string, startup plugins.StartupMode, configPath string, jsonOutput bool, err error) {
	startup = plugins.StartupManual
	if len(args) == 0 || strings.HasPrefix(args[0], "--") {
		return "", "", "", false, errors.New("usage: teamup plugin enable <plugin-id> [--startup manual|with-project] [--config PATH] [--json]")
	}
	pluginID = args[0]
	startupSeen, configSeen := false, false
	for index := 1; index < len(args); index++ {
		switch args[index] {
		case "--json":
			if jsonOutput {
				return "", "", "", false, errors.New("--json was specified more than once")
			}
			jsonOutput = true
		case "--startup":
			if startupSeen || index+1 == len(args) {
				return "", "", "", false, errors.New("--startup requires one value")
			}
			index++
			startupSeen = true
			switch args[index] {
			case "manual":
				startup = plugins.StartupManual
			case "with-project":
				startup = plugins.StartupWithProject
			default:
				return "", "", "", false, errors.New("--startup must be manual or with-project")
			}
		case "--config":
			if configSeen || index+1 == len(args) {
				return "", "", "", false, errors.New("--config requires one path")
			}
			index++
			configSeen = true
			configPath, err = canonicalCLIPluginConfig(args[index])
			if err != nil {
				return "", "", "", false, err
			}
		default:
			return "", "", "", false, errors.New("usage: teamup plugin enable <plugin-id> [--startup manual|with-project] [--config PATH] [--json]")
		}
	}
	return pluginID, startup, configPath, jsonOutput, nil
}

func canonicalCLIPluginConfig(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New("could not resolve --config path")
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", errors.New("could not resolve --config path")
	}
	return filepath.Clean(canonical), nil
}

func runProjectPluginCommand(ctx context.Context, operation, pluginID string, startup plugins.StartupMode, configPath string, jsonOutput bool, stdout, stderr io.Writer) int {
	client, err := ensureChatClient(ctx)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "server_unavailable", "the project server is unavailable", operation+" plugin", err)
	}
	defer client.close()
	operator, err := client.bootstrap(ctx, false)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "server_unavailable", "the project server is unavailable", operation+" plugin", err)
	}
	defer func() { _ = client.closeSession(context.Background(), operator) }()

	var output map[string]any
	pluginPath := "/v1/plugins"
	if pluginID != "" {
		pluginPath += "/" + url.PathEscape(pluginID)
	}
	switch operation {
	case "status":
		output, err = client.getObject(ctx, pluginPath, operator.Handle)
	case "enable":
		current, getErr := client.getObject(ctx, pluginPath, operator.Handle)
		if getErr != nil {
			err = getErr
			break
		}
		expected := int64(0)
		approvedPermissions := []plugins.Permission{}
		if document, ok := current["plugin"].(map[string]any); ok {
			if value, valid := numberInt64(document["enablement_revision"]); valid {
				expected = value
			}
			approvedPermissions, err = pluginPermissions(document["requested_permissions"])
			if err != nil {
				break
			}
		} else {
			err = errors.New("local API returned invalid plugin status")
			break
		}
		if !jsonOutput {
			values := make([]string, len(approvedPermissions))
			for index, permission := range approvedPermissions {
				values[index] = string(permission)
			}
			preview := "none"
			if len(values) > 0 {
				preview = strings.Join(values, ", ")
			}
			_, _ = fmt.Fprintf(stdout, "Approving Teamup permissions: %s\n", preview)
		}
		var configValue any
		if configPath != "" {
			configValue = configPath
		}
		body, _ := json.Marshal(map[string]any{
			"expected_revision": expected, "startup_mode": startup, "config_path": configValue,
			"approved_permissions": approvedPermissions,
		})
		data, _, requestErr := client.request(ctx, http.MethodPut, pluginPath+"/enablement", body, operator.Handle, nil)
		if requestErr != nil {
			err = requestErr
			break
		}
		err = decodeJSONObject(data, &output)
	case "disable":
		data, _, requestErr := client.request(ctx, http.MethodPost, pluginPath+":disable", nil, operator.Handle, nil)
		if requestErr != nil {
			err = requestErr
			break
		}
		err = decodeJSONObject(data, &output)
	case "run", "stop", "restart":
		data, _, requestErr := client.request(ctx, http.MethodPost, pluginPath+":"+operation, nil, operator.Handle, nil)
		if requestErr != nil {
			err = requestErr
			break
		}
		err = decodeJSONObject(data, &output)
	}
	if err != nil {
		if operation == "run" && errors.Is(err, context.Canceled) {
			return ExitOK
		}
		code, message := "command_failed", "the plugin operation failed"
		var apiErr *cliAPIError
		if errors.As(err, &apiErr) {
			code, message = apiErr.Code, apiErr.Message
		}
		return pluginRuntimeError(stderr, jsonOutput, code, message, operation+" plugin", err)
	}
	if jsonOutput {
		return writePluginJSON(stdout, stderr, "plugin."+operation, output)
	}
	return writeProjectPluginHuman(stdout, stderr, operation, output)
}

func pluginPermissions(value any) ([]plugins.Permission, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("local API returned invalid plugin permissions")
	}
	permissions := make([]plugins.Permission, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, errors.New("local API returned invalid plugin permissions")
		}
		permissions = append(permissions, plugins.Permission(text))
	}
	return permissions, nil
}

func writeProjectPluginHuman(stdout, stderr io.Writer, operation string, output map[string]any) int {
	if operation == "status" {
		if values, ok := output["plugins"].([]any); ok {
			if len(values) == 0 {
				_, _ = fmt.Fprintln(stdout, "No plugins selected or configured for this project.")
				return ExitOK
			}
			for _, value := range values {
				plugin, _ := value.(map[string]any)
				_, _ = fmt.Fprintf(stdout, "%v\t%v\tenabled=%v\n", plugin["plugin_id"], plugin["state"], plugin["enabled"])
			}
			return ExitOK
		}
	}
	plugin, _ := output["plugin"].(map[string]any)
	if plugin == nil {
		return commandError(stderr, "write plugin output", errors.New("local API returned invalid plugin output"))
	}
	_, _ = fmt.Fprintf(stdout, "Plugin %v %s (state %v, revision %v).\n", plugin["plugin_id"], map[string]string{
		"enable": "enabled", "disable": "disabled", "status": "status",
		"run": "run completed", "stop": "stopped", "restart": "restarted",
	}[operation], plugin["state"], plugin["enablement_revision"])
	if runtimeState, present := plugin["runtime_state"].(string); present {
		_, _ = fmt.Fprintf(stdout, "Runtime: %s\n", runtimeState)
	}
	if manifestPath, present := plugin["manifest_path"].(string); present && manifestPath != "" {
		_, _ = fmt.Fprintf(stdout, "Manifest: %s (version %v)\n", manifestPath, plugin["observed_version"])
	}
	if startupMode, present := plugin["startup_mode"].(string); present && startupMode != "" {
		_, _ = fmt.Fprintf(stdout, "Startup: %s\n", startupMode)
	}
	writePluginPermissionLine(stdout, "Requested Teamup permissions", plugin["requested_permissions"])
	writePluginPermissionLine(stdout, "Approved Teamup permissions", plugin["approved_permissions"])
	writePluginPermissionLine(stdout, "Effective Teamup permissions", plugin["effective_permissions"])
	if disclosures, present := plugin["resource_disclosures"]; present {
		encoded, err := json.Marshal(disclosures)
		if err != nil {
			return commandError(stderr, "write plugin output", err)
		}
		_, _ = fmt.Fprintf(stdout, "Resource disclosures (informational): %s\n", encoded)
	}
	return ExitOK
}

func writePluginPermissionLine(output io.Writer, label string, value any) {
	items, _ := value.([]any)
	permissions := make([]string, 0, len(items))
	for _, item := range items {
		if permission, ok := item.(string); ok {
			permissions = append(permissions, permission)
		}
	}
	text := "none"
	if len(permissions) > 0 {
		text = strings.Join(permissions, ", ")
	}
	_, _ = fmt.Fprintf(output, "%s: %s\n", label, text)
}

func pluginJSONRequested(args []string) bool {
	for _, argument := range args {
		if argument == "--json" {
			return true
		}
	}
	return false
}

func pluginError(err error) (code, message string) {
	switch {
	case errors.Is(err, plugins.ErrInvalidManifest):
		return "invalid_manifest", "the plugin manifest could not be validated"
	case errors.Is(err, plugins.ErrRegistrationConflict):
		return "selection_conflict", "the plugin identity is already selected at another path; use --replace to approve replacement"
	case errors.Is(err, plugins.ErrRegistrationNotFound):
		return "not_found", "the plugin registration was not found"
	case errors.Is(err, plugins.ErrPluginStillEnabled):
		return "plugin_enabled", "the plugin is still enabled by a project"
	default:
		return "command_failed", "the plugin operation failed"
	}
}

func pluginUsageError(stderr io.Writer, jsonOutput bool, message string) int {
	writePluginDiagnostic(stderr, jsonOutput, "usage_error", message)
	return ExitUsage
}

func pluginRuntimeError(stderr io.Writer, jsonOutput bool, code, message, operation string, err error) int {
	if jsonOutput {
		writePluginDiagnostic(stderr, true, code, message)
	} else {
		_, _ = fmt.Fprintf(stderr, "teamup: %s: %v\n", operation, err)
	}
	return ExitFailure
}

func writePluginDiagnostic(stderr io.Writer, jsonOutput bool, code, message string) {
	if jsonOutput {
		_ = json.NewEncoder(stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
		return
	}
	_, _ = fmt.Fprintf(stderr, "teamup: %s\n", message)
}

func parsePluginRegister(args []string) (path string, replace, jsonOutput bool, err error) {
	if len(args) == 0 {
		return "", false, false, fmt.Errorf("usage: teamup plugin select <manifest-path> [--replace] [--json]")
	}
	path = args[0]
	if path == "--replace" || path == "--json" {
		return "", false, false, fmt.Errorf("usage: teamup plugin select <manifest-path> [--replace] [--json]")
	}
	for _, argument := range args[1:] {
		switch argument {
		case "--replace":
			if replace {
				return "", false, false, fmt.Errorf("--replace was specified more than once")
			}
			replace = true
		case "--json":
			if jsonOutput {
				return "", false, false, fmt.Errorf("--json was specified more than once")
			}
			jsonOutput = true
		default:
			return "", false, false, fmt.Errorf("usage: teamup plugin select <manifest-path> [--replace] [--json]")
		}
	}
	return path, replace, jsonOutput, nil
}

func parsePluginSingle(args []string, usage string) (value string, jsonOutput bool, err error) {
	if len(args) < 1 || len(args) > 2 || args[0] == "--json" || len(args) == 2 && args[1] != "--json" {
		return "", false, fmt.Errorf("%s", usage)
	}
	return args[0], len(args) == 2, nil
}

func writePluginJSON(stdout, stderr io.Writer, operation string, fields map[string]any) int {
	document := map[string]any{
		"schema_version": 1,
		"operation":      operation,
		"outcome":        "succeeded",
	}
	for key, value := range fields {
		document[key] = value
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		return commandError(stderr, "write plugin output", err)
	}
	return ExitOK
}
