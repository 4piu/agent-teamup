package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func runPlugin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx := context.Background()
	jsonRequested := pluginJSONRequested(args)
	if len(args) == 0 {
		return pluginUsageError(stderr, jsonRequested, "usage: teamup plugin remove|list|status|enable|configure|disable|stop|restart")
	}
	switch args[0] {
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
		_, _ = fmt.Fprintf(stdout, "Plugin %s removed from this project; bundle files were not removed.\n", removed.PluginID)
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
			_, _ = fmt.Fprintln(stdout, "No plugins installed for this project.")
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
		return runProjectPluginCommand(ctx, "status", pluginID, jsonOutput, stdout, stderr)
	case "enable":
		pluginID, jsonOutput, parseErr := parsePluginSingle(args[1:], "usage: teamup plugin enable <plugin-id> [--json]")
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		return runProjectPluginCommand(ctx, "enable", pluginID, jsonOutput, stdout, stderr)
	case "configure":
		pluginID, jsonOutput, parseErr := parsePluginSingle(args[1:], "usage: teamup plugin configure <plugin-id> [--json]")
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		return runFirstPartyConfigure(pluginID, jsonOutput, stdin, stdout, stderr)
	case "disable":
		pluginID, jsonOutput, parseErr := parsePluginDisable(args[1:])
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		if pluginID == "teamup.session-manager" {
			if code := ConfirmAgentManagerDisable(args[2:], stdin, stdout, stderr, jsonOutput); code != ExitOK {
				return code
			}
		}
		return runProjectPluginCommand(ctx, "disable", pluginID, jsonOutput, stdout, stderr)
	case "stop", "restart":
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
			return pluginRuntimeError(stderr, jsonOutput, "unsupported_operation", "foreground clients are stopped from their invoking command", args[0]+" client", errors.New("client plugins do not support project stop or restart"))
		}
		return runProjectPluginCommand(ctx, args[0], pluginID, jsonOutput, stdout, stderr)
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

func parsePluginDisable(args []string) (string, bool, error) {
	usage := "usage: teamup plugin disable <plugin-id> [--yes] [--json]"
	if len(args) == 0 || strings.HasPrefix(args[0], "--") {
		return "", false, errors.New(usage)
	}
	pluginID := args[0]
	jsonOutput, yes := false, false
	for _, argument := range args[1:] {
		switch argument {
		case "--json":
			if jsonOutput {
				return "", false, errors.New("--json was specified more than once")
			}
			jsonOutput = true
		case "--yes":
			if yes {
				return "", false, errors.New("--yes was specified more than once")
			}
			yes = true
		default:
			return "", false, errors.New(usage)
		}
	}
	if yes && pluginID != "teamup.session-manager" {
		return "", false, errors.New("--yes is only used when disabling the agent manager")
	}
	return pluginID, jsonOutput, nil
}

// ConfirmAgentManagerDisable handles the shared launcher and core prompt.
func ConfirmAgentManagerDisable(flags []string, stdin io.Reader, stdout, stderr io.Writer, jsonOutput bool) int {
	if pluginDisableConfirmed(flags, stdin, stdout) {
		return ExitOK
	}
	return pluginUsageError(stderr, jsonOutput, "disabling the agent manager stops its managed agents. Conversations and history are kept. Confirm in a terminal or pass --yes")
}

func pluginDisableConfirmed(flags []string, stdin io.Reader, stdout io.Writer) bool {
	if slices.Contains(flags, "--yes") {
		return true
	}
	if !interactiveInput(stdin) {
		return false
	}
	_, _ = fmt.Fprint(stdout, "Disabling the agent manager stops its managed agents. Conversations and history are kept. Continue? [y/N] ")
	var response string
	_, _ = fmt.Fscanln(stdin, &response)
	return response == "y" || response == "yes"
}

func runProjectPluginCommand(ctx context.Context, operation, pluginID string, jsonOutput bool, stdout, stderr io.Writer) int {
	// A status report only reads: it never starts the server or counts as use.
	acquire := ensureChatClient
	if operation == "status" {
		acquire = probeChatClient
	}
	client, err := acquire(ctx)
	if err != nil {
		if operation == "status" {
			return pluginRuntimeError(stderr, jsonOutput, "server_unavailable", "plugin status is unavailable because the project server cannot be reached", operation+" plugin", fmt.Errorf("server unavailable; plugin pin and process state were not verified: %w", err))
		}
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
		output, err = client.enablePlugin(ctx, operator, pluginPath)
	case "disable":
		data, _, requestErr := client.request(ctx, http.MethodPost, pluginPath+":disable", nil, operator.Handle, nil)
		if requestErr != nil {
			err = requestErr
			break
		}
		err = decodeJSONObject(data, &output)
	case "stop", "restart":
		data, _, requestErr := client.request(ctx, http.MethodPost, pluginPath+":"+operation, nil, operator.Handle, nil)
		if requestErr != nil {
			err = requestErr
			break
		}
		err = decodeJSONObject(data, &output)
	}
	if err != nil {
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

func (client *chatAPIClient) pluginEnablementRevision(ctx context.Context, operator chatSession, pluginPath string) (int64, error) {
	current, err := client.getObject(ctx, pluginPath, operator.Handle)
	if err != nil {
		return 0, err
	}
	document, ok := current["plugin"].(map[string]any)
	if !ok {
		return 0, errors.New("local API returned invalid plugin status")
	}
	expected, _ := numberInt64(document["enablement_revision"])
	return expected, nil
}

func (client *chatAPIClient) enablePlugin(ctx context.Context, operator chatSession, pluginPath string) (map[string]any, error) {
	expected, err := client.pluginEnablementRevision(ctx, operator, pluginPath)
	if err != nil {
		return nil, err
	}
	return client.enablePluginAtRevision(ctx, operator, pluginPath, expected)
}

func (client *chatAPIClient) enablePluginAtRevision(ctx context.Context, operator chatSession, pluginPath string, expected int64) (map[string]any, error) {
	body, _ := json.Marshal(map[string]any{"expected_revision": expected})
	data, _, err := client.request(ctx, http.MethodPut, pluginPath+"/enablement", body, operator.Handle, nil)
	if err != nil {
		return nil, err
	}
	var output map[string]any
	err = decodeJSONObject(data, &output)
	return output, err
}

func localPluginWebAddress() string {
	paths, err := runtimecore.ProjectPaths(context.Background(), "")
	if err != nil {
		return ""
	}
	_, status, err := webserver.Inspect(paths.ProjectRoot, paths.ProjectID)
	if err != nil || status == nil {
		return ""
	}
	return status.Address
}

func pluginStatusFromOutput(plugin map[string]any) plugins.PluginStatus {
	text := func(field string) string {
		value, _ := plugin[field].(string)
		return value
	}
	enabled, _ := plugin["enabled"].(bool)
	return plugins.PluginStatus{
		PluginID: text("plugin_id"), ComponentKind: plugins.ComponentKind(text("component_kind")),
		Enabled: enabled, RuntimeState: plugins.RuntimeState(text("runtime_state")),
		ServiceAvailability: plugins.ServiceAvailability(text("service_availability")),
		RuntimeReason:       text("runtime_reason"), LastFailure: text("last_failure"),
	}
}

func pluginStatusWords(status plugins.PluginStatus) string {
	address := ""
	if status.PluginID == "teamup.webui" && status.ComponentKind == plugins.ComponentClient {
		address = localPluginWebAddress()
	}
	return plugins.PluginStateWords(status, address)
}

func writeProjectPluginHuman(stdout, stderr io.Writer, operation string, output map[string]any) int {
	if operation == "status" {
		if values, ok := output["plugins"].([]any); ok {
			if len(values) == 0 {
				_, _ = fmt.Fprintln(stdout, "No plugins installed or configured for this project.")
				return ExitOK
			}
			for _, value := range values {
				plugin, _ := value.(map[string]any)
				if plugin == nil {
					return commandError(stderr, "write plugin output", errors.New("local API returned invalid plugin status"))
				}
				status := pluginStatusFromOutput(plugin)
				_, _ = fmt.Fprintf(stdout, "%v\t%s\t%s", plugin["plugin_id"], pluginStatusWords(status), pluginVersion(plugin, "observed_version"))
				if plugin["restart_needed"] == true {
					_, _ = fmt.Fprint(stdout, "\trestart needed")
				}
				if plugins.PluginStoppedAfterProblem(status) {
					_, _ = fmt.Fprint(stdout, "\tstopped after a problem")
				}
				_, _ = fmt.Fprintln(stdout)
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
		"stop": "stopped", "restart": "restarted",
	}[operation], plugin["state"], plugin["enablement_revision"])
	if runtimeState, present := plugin["runtime_state"].(string); present {
		if reason, ok := plugin["runtime_reason"].(string); ok && reason != "" {
			_, _ = fmt.Fprintf(stdout, "Runtime: %s (%s)\n", runtimeState, reason)
		} else {
			_, _ = fmt.Fprintf(stdout, "Runtime: %s\n", runtimeState)
		}
		if plugin["runtime_reason"] == "stop_unconfirmed" {
			_, _ = fmt.Fprintln(stdout, "The previous process was not proven stopped, so nothing was started in its place.")
		}
	}
	_, _ = fmt.Fprintf(stdout, "Selected bundle: %s\n", pluginVersion(plugin, "observed_version"))
	if manifestPath, present := plugin["manifest_path"].(string); present && manifestPath != "" {
		_, _ = fmt.Fprintf(stdout, "Selected manifest: %s\n", manifestPath)
	}
	_, _ = fmt.Fprintf(stdout, "Launched bundle: %s\n", pluginVersion(plugin, "pinned_version"))
	if manifestPath, present := plugin["pinned_manifest_path"].(string); present && manifestPath != "" {
		_, _ = fmt.Fprintf(stdout, "Launched manifest: %s\n", manifestPath)
	}
	_, _ = fmt.Fprintf(stdout, "Running bundle: %s\n", pluginVersion(plugin, "running_version"))
	if restartNeeded, ok := plugin["restart_needed"].(bool); ok && restartNeeded {
		_, _ = fmt.Fprintf(stdout, "Update installed: `teamup plugin restart %v` applies the selected bundle.\n", plugin["plugin_id"])
	}
	if operation == "status" {
		_, _ = fmt.Fprintln(stdout, "State: "+pluginStatusWords(pluginStatusFromOutput(plugin)))
	} else if enabled, ok := plugin["enabled"].(bool); ok {
		_, _ = fmt.Fprintf(stdout, "Enabled: %t\n", enabled)
	}
	if availability, ok := plugin["service_availability"].(string); ok && availability != "" {
		_, _ = fmt.Fprintf(stdout, "Service availability: %s\n", availability)
	}
	if failure, ok := plugin["last_failure"].(string); ok && failure != "" {
		_, _ = fmt.Fprintf(stdout, "Last service failure: %s\n", failure)
	}
	writePluginAdapterLine(stdout, "Managed apps", plugin["managed_adapters"])
	if disclosures, present := plugin["resource_disclosures"]; present {
		encoded, err := json.Marshal(disclosures)
		if err != nil {
			return commandError(stderr, "write plugin output", err)
		}
		_, _ = fmt.Fprintf(stdout, "Resource disclosures (informational): %s\n", encoded)
	}
	return ExitOK
}

func pluginVersion(plugin map[string]any, field string) string {
	if value, ok := plugin[field].(string); ok && value != "" {
		return value
	}
	return "none"
}

func writePluginAdapterLine(output io.Writer, label string, value any) {
	items, _ := value.([]any)
	if len(items) == 0 {
		_, _ = fmt.Fprintf(output, "%s: none\n", label)
		return
	}
	for _, item := range items {
		adapter, ok := item.(map[string]any)
		if !ok {
			continue
		}
		_, _ = fmt.Fprintf(output, "%s: %v/%v/%v\n", label, adapter["adapter_id"], adapter["adapter_version"], adapter["subject_namespace"])
	}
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
	case errors.Is(err, plugins.ErrRegistrationNotFound):
		return "not_found", "the plugin was not found in this project"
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
