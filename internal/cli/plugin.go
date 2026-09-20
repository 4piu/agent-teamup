package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func runPlugin(args []string, stdout, stderr io.Writer) int {
	jsonRequested := pluginJSONRequested(args)
	if len(args) == 0 {
		return pluginUsageError(stderr, jsonRequested, "usage: teamup plugin register|unregister|list")
	}
	ctx := context.Background()
	switch args[0] {
	case "register":
		path, replace, jsonOutput, parseErr := parsePluginRegister(args[1:])
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		registry, openErr := plugins.OpenUserRegistry()
		if openErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "registry_unavailable", "the plugin registry is unavailable", "open plugin registry", openErr)
		}
		result, registerErr := registry.Register(ctx, path, replace)
		if registerErr != nil {
			code, message := pluginError(registerErr)
			return pluginRuntimeError(stderr, jsonOutput, code, message, "register plugin", registerErr)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.register", map[string]any{
				"changed": result.Changed, "plugin": result.Registration,
			})
		}
		state := "unchanged"
		if result.Changed {
			state = "registered"
		}
		_, _ = fmt.Fprintf(stdout, "Plugin %s %s at %q (version %s, revision %d).\n",
			result.Registration.PluginID, state, result.Registration.ManifestPath,
			result.Registration.ObservedVersion, result.Registration.Revision)
		return ExitOK
	case "unregister":
		pluginID, jsonOutput, parseErr := parsePluginSingle(args[1:], "usage: teamup plugin unregister <plugin-id> [--json]")
		if parseErr != nil {
			return pluginUsageError(stderr, jsonRequested, parseErr.Error())
		}
		registry, openErr := plugins.OpenUserRegistry()
		if openErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "registry_unavailable", "the plugin registry is unavailable", "open plugin registry", openErr)
		}
		removed, unregisterErr := registry.Unregister(ctx, pluginID)
		if unregisterErr != nil {
			code, message := pluginError(unregisterErr)
			return pluginRuntimeError(stderr, jsonOutput, code, message, "unregister plugin", unregisterErr)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.unregister", map[string]any{"plugin": removed})
		}
		_, _ = fmt.Fprintf(stdout, "Plugin %s unregistered; external files were not removed.\n", removed.PluginID)
		return ExitOK
	case "list":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return pluginUsageError(stderr, jsonRequested, "usage: teamup plugin list [--json]")
		}
		registry, openErr := plugins.OpenUserRegistry()
		if openErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "registry_unavailable", "the plugin registry is unavailable", "open plugin registry", openErr)
		}
		registrations, listErr := registry.List(ctx)
		if listErr != nil {
			return pluginRuntimeError(stderr, jsonOutput, "registry_unavailable", "the plugin registry is unavailable", "list plugins", listErr)
		}
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.list", map[string]any{"plugins": registrations})
		}
		if len(registrations) == 0 {
			_, _ = fmt.Fprintln(stdout, "No plugins registered.")
			return ExitOK
		}
		for _, registration := range registrations {
			_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\t%q\n", registration.PluginID,
				registration.ComponentKind, registration.ObservedVersion, registration.ManifestPath)
		}
		return ExitOK
	default:
		return pluginUsageError(stderr, jsonRequested, "unknown plugin command")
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
	case errors.Is(err, plugins.ErrRegistrationConflict):
		return "registration_conflict", "the plugin identity is already registered at another path; use --replace to approve replacement"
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
		return "", false, false, fmt.Errorf("usage: teamup plugin register <manifest-path> [--replace] [--json]")
	}
	path = args[0]
	if path == "--replace" || path == "--json" {
		return "", false, false, fmt.Errorf("usage: teamup plugin register <manifest-path> [--replace] [--json]")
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
			return "", false, false, fmt.Errorf("usage: teamup plugin register <manifest-path> [--replace] [--json]")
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
