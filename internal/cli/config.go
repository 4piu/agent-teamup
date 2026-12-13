package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// ConfigMenuRevision carries the revision displayed by the terminal menu
// without changing the shell command's arguments.
const ConfigMenuRevision = "TEAMUP_CONFIG_MENU_REVISION"

const configUsage = "usage: teamup config show [--json] | set <key> <value> | reload | path"

// runConfig handles `teamup config`. With the room running it uses the
// room's routes; with it stopped it loads and writes the folder through the
// provider's own code, under the lifecycle lock.
func runConfig(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return usageError(stderr, configUsage)
	}
	switch args[0] {
	case "path":
		if len(args) != 1 {
			return usageError(stderr, "usage: teamup config path")
		}
		path, err := runtimecore.ConfigPath(ctx, "")
		if err != nil {
			return commandError(stderr, "find configuration folder", err)
		}
		_, _ = fmt.Fprintln(stdout, path)
		return ExitOK
	case "show":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return usageError(stderr, "usage: teamup config show [--json]")
		}
		return configShow(ctx, jsonOutput, stdout, stderr)
	case "set":
		if len(args) != 3 {
			return usageError(stderr, "usage: teamup config set <key> <value>")
		}
		return configSet(ctx, args[1], args[2], stdout, stderr)
	case "reload":
		if len(args) != 1 {
			return usageError(stderr, "usage: teamup config reload")
		}
		return configReload(ctx, stdout, stderr)
	default:
		return usageError(stderr, "unknown config command %q", args[0])
	}
}

// runningClient returns a client for the running room, or nil when it is
// stopped. Any other state is an error.
func runningClient(ctx context.Context) (*chatAPIClient, string, error) {
	status, state, err := runtimecore.InspectPassive(ctx, "")
	switch state {
	case runtimecore.PassiveServerRunning:
		if err := applyLauncherTurnOns(ctx, status.SocketPath); err != nil {
			return nil, "", err
		}
		client := newChatAPIClient(status.SocketPath, chatIntentPassive)
		session, err := client.bootstrap(ctx, false)
		if err != nil {
			client.close()
			return nil, "", err
		}
		return client, session.Handle, nil
	case runtimecore.PassiveServerAbsent:
		return nil, "", nil
	}
	if err == nil {
		err = errors.New("the room's state is unknown")
	}
	return nil, "", err
}

func configShow(ctx context.Context, jsonOutput bool, stdout, stderr io.Writer) int {
	client, handle, err := runningClient(ctx)
	if err != nil {
		return commandError(stderr, "read configuration", err)
	}
	var document httpapi.ConfigDocument
	running := client != nil
	if running {
		defer client.close()
		data, _, err := client.request(ctx, http.MethodGet, "/v1/config", nil, handle, nil)
		if err != nil {
			return commandError(stderr, "read configuration", err)
		}
		if json.Unmarshal(data, &document) != nil {
			return commandError(stderr, "read configuration", errors.New("invalid configuration response"))
		}
	} else {
		state, problems, err := runtimecore.SavedConfig(ctx, "")
		if err != nil {
			return commandError(stderr, "read configuration", err)
		}
		if len(configprovider.Refusals(problems)) > 0 {
			for _, p := range problems {
				_, _ = fmt.Fprintln(stderr, p.String())
			}
			return ExitFailure
		}
		document = httpapi.ConfigDocument{Problems: []string{}, Revision: state.Revision, Plugins: map[string]json.RawMessage{}}
		for _, entry := range configprovider.EntriesOf(state.Room) {
			document.Entries = append(document.Entries, httpapi.ConfigEntry{Key: entry.Key, Saved: entry.Saved, Running: nil,
				Default: entry.Default, StartOnly: entry.StartOnly, Meaning: entry.Meaning,
				Label: entry.Label, Group: entry.Group, Unit: entry.Unit, Minimum: entry.Minimum, Maximum: entry.Maximum, NeverValue: entry.Never, ShownWith: httpapi.ShownWith(entry.ShownWith)})
		}
		if len(state.Templates) > 0 {
			document.Templates = state.Templates
		}
		for id, data := range state.Plugins {
			document.Plugins[id] = data
		}
		document.Members = state.Members
		for _, p := range state.Problems {
			document.Problems = append(document.Problems, p.String())
		}
	}
	var plugins map[string]configprovider.PluginSettingsSection
	if running {
		if document.PluginSettings == nil {
			return commandError(stderr, "read plugin settings", errors.New("the configuration response is missing plugin settings"))
		}
		plugins = *document.PluginSettings
	} else {
		paths, err := runtimecore.ProjectPaths(ctx, "")
		if err != nil {
			return commandError(stderr, "read plugin settings", err)
		}
		plugins, err = plugininstall.PluginSettingsDisplay(paths.ProjectRoot, document.Plugins)
		if err != nil {
			return commandError(stderr, "read plugin settings", err)
		}
	}
	if jsonOutput {
		if err := addUndeclaredPluginSettings(plugins, document.Plugins); err != nil {
			return commandError(stderr, "read plugin settings", err)
		}
	}
	document.PluginSettings = nil
	if jsonOutput {
		configuration := struct {
			httpapi.ConfigDocument
			Plugins map[string]configprovider.PluginSettingsSection `json:"plugins"`
		}{document, plugins}
		_ = json.NewEncoder(stdout).Encode(map[string]any{"running": running, "configuration": configuration})
		return ExitOK
	}
	if !running {
		_, _ = fmt.Fprintln(stdout, "The room isn't running. Showing saved values.")
	}
	_, _ = fmt.Fprintf(stdout, "Configuration %s.\n", document.Revision)
	for _, problem := range document.Problems {
		fmt.Fprintln(stdout, problem)
	}
	for _, entry := range document.Entries {
		_, _ = fmt.Fprintln(stdout, formatConfigEntry(entry, running))
	}
	pluginIDs := make([]string, 0, len(plugins))
	for id := range plugins {
		pluginIDs = append(pluginIDs, id)
	}
	sort.Slice(pluginIDs, func(i, j int) bool { return plugins[pluginIDs[i]].Short < plugins[pluginIDs[j]].Short })
	for _, id := range pluginIDs {
		plugin := plugins[id]
		for _, entry := range plugin.Entries {
			fmt.Fprintf(stdout, "%s.%s: %s. Default %s. %s\n", plugin.Short, entry.Key, compactConfigJSON(entry.Value), compactConfigJSON(entry.Default), entry.Description)
		}
	}
	folder, err := runtimecore.ConfigPath(ctx, "")
	if err != nil {
		return commandError(stderr, "find configuration folder", err)
	}
	if info, err := os.Lstat(filepath.Join(folder, "templates.json")); err == nil && info.Mode().IsRegular() {
		_, _ = fmt.Fprintf(stdout, "templates.json: %d bytes\n", info.Size())
	} else if errors.Is(err, os.ErrNotExist) {
		_, _ = fmt.Fprintln(stdout, "templates.json: none (built-in choices only)")
	}
	memberIDs := make([]string, 0, len(document.Members))
	for id := range document.Members {
		memberIDs = append(memberIDs, id)
	}
	sort.Strings(memberIDs)
	for _, id := range memberIDs {
		keys := make([]string, 0, len(document.Members[id]))
		for key := range document.Members[id] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			_, _ = fmt.Fprintf(stdout, "members/%s.json: %s: %d\n", id, key, document.Members[id][key])
		}
	}
	return ExitOK
}

func addUndeclaredPluginSettings(display map[string]configprovider.PluginSettingsSection, values map[string]json.RawMessage) error {
	for id, data := range values {
		if _, declared := display[id]; declared {
			continue
		}
		var saved map[string]json.RawMessage
		if err := json.Unmarshal(data, &saved); err != nil {
			return fmt.Errorf("%s: %w", configprovider.PluginFile(id), err)
		}
		keys := make([]string, 0, len(saved))
		for key := range saved {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		entries := make([]configprovider.PluginSetting, 0, len(keys))
		for _, key := range keys {
			entries = append(entries, configprovider.PluginSetting{Key: key, Kind: "other", Value: saved[key]})
		}
		display[id] = configprovider.PluginSettingsSection{
			Short: configprovider.PluginShortName(id), File: configprovider.PluginFile(id), Entries: entries,
		}
	}
	return nil
}

func compactConfigJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "null"
	}
	data, _ := json.Marshal(raw)
	return string(data)
}

func formatConfigEntry(entry httpapi.ConfigEntry, running bool) string {
	value := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	var b strings.Builder
	switch {
	case !running:
		fmt.Fprintf(&b, "%s: saved %s, running —", entry.Key, value(entry.Saved))
	case entry.Pending:
		fmt.Fprintf(&b, "%s: saved %s, running %s (applies at next start)", entry.Key, value(entry.Saved), value(entry.Running))
	default:
		fmt.Fprintf(&b, "%s: %s", entry.Key, value(entry.Running))
	}
	fmt.Fprintf(&b, ". Default %s.", value(entry.Default))
	if entry.StartOnly {
		b.WriteString(" Start-only.")
	}
	if entry.Meaning != "" {
		b.WriteString(" " + entry.Meaning)
	}
	return b.String()
}

// parseConfigValue reads a command-line value as JSON when it is a JSON
// literal, otherwise as plain text.
func parseConfigValue(text string) json.RawMessage {
	var v any
	if json.Unmarshal([]byte(text), &v) == nil {
		return json.RawMessage(text)
	}
	quoted, _ := json.Marshal(text)
	return quoted
}

func configSet(ctx context.Context, key, text string, stdout, stderr io.Writer) int {
	revision, fromMenu := os.LookupEnv(ConfigMenuRevision)
	if fromMenu && revision == "" {
		_, _ = fmt.Fprintln(stderr, configprovider.ErrStale)
		return ExitFailure
	}
	value := parseConfigValue(text)
	client, handle, err := runningClient(ctx)
	if err != nil {
		return commandError(stderr, "set configuration", err)
	}
	if client == nil {
		return configSetStopped(ctx, revision, key, value, stdout, stderr)
	}
	return configSetRunning(ctx, client, handle, revision, key, value, stdout, stderr)
}

func configSetRunning(ctx context.Context, client *chatAPIClient, handle, revision, key string, value json.RawMessage, stdout, stderr io.Writer) int {
	defer client.close()
	section, name, err := configTarget(ctx, "", key)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailure
	}
	if revision == "" {
		data, _, err := client.request(ctx, http.MethodGet, "/v1/config", nil, handle, nil)
		if err != nil {
			return commandError(stderr, "set configuration", err)
		}
		var document httpapi.ConfigDocument
		if json.Unmarshal(data, &document) != nil {
			return commandError(stderr, "set configuration", errors.New("invalid configuration response"))
		}
		revision = document.Revision
	}
	values := map[string]json.RawMessage{name: value}
	body, _ := json.Marshal(map[string]any{"expected_revision": revision, "values": values})
	data, _, err := client.request(ctx, http.MethodPut, "/v1/config/"+section, body, handle, nil)
	if err != nil {
		var apiErr *cliAPIError
		if errors.As(err, &apiErr) && len(apiErr.Problems) > 0 {
			for _, problem := range apiErr.Problems {
				fmt.Fprintln(stderr, problem)
			}
		} else {
			fmt.Fprintln(stderr, err)
		}
		return ExitFailure
	}
	var result httpapi.ConfigWriteResult
	if json.Unmarshal(data, &result) != nil {
		return commandError(stderr, "set configuration", errors.New("invalid configuration response"))
	}
	writeApplied(stdout, "Saved configuration", result.Revision, result.Lines)
	return ExitOK
}

func configTarget(ctx context.Context, root, key string) (section, name string, err error) {
	if !strings.Contains(key, ".") {
		return "settings", key, nil
	}
	if root == "" {
		paths, err := runtimecore.ProjectPaths(ctx, "")
		if err != nil {
			return "", "", err
		}
		root = paths.ProjectRoot
	}
	doc, err := toolchain.Read(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	var selected, prefix string
	for id := range doc.Plugins {
		candidate := configprovider.PluginShortName(id) + "."
		if len(candidate) > len(prefix) && strings.HasPrefix(key, candidate) {
			selected, prefix = id, candidate
		}
	}
	if selected == "" {
		return "", "", fmt.Errorf("teamup: config set: no setting named %s.", key)
	}
	return "plugins/" + selected, strings.TrimPrefix(key, prefix), nil
}

func configSetStopped(ctx context.Context, revision, key string, value json.RawMessage, stdout, stderr io.Writer) int {
	paths, lock, err := stoppedConfigLock(ctx)
	if err != nil {
		return commandError(stderr, "set configuration", err)
	}
	// A room can start between the first inspection and taking the lock.
	client, handle, err := runningClient(ctx)
	if err != nil {
		lock.Release()
		return commandError(stderr, "set configuration", err)
	}
	if client != nil {
		lock.Release()
		return configSetRunning(ctx, client, handle, revision, key, value, stdout, stderr)
	}
	defer lock.Release()
	section, name, err := configTarget(ctx, paths.ProjectRoot, key)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitFailure
	}
	change, err := runtimecore.WriteStoppedConfig(paths.ConfigDir, section, revision, map[string]json.RawMessage{name: value})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return ExitFailure
	}
	writeApplied(stdout, "Saved configuration", change.Revision, change.Lines)
	return ExitOK
}

func stoppedConfigLock(ctx context.Context) (localruntime.Paths, *localruntime.LifecycleLock, error) {
	paths, err := runtimecore.ProjectPaths(ctx, "")
	if err != nil {
		return localruntime.Paths{}, nil, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	if err != nil {
		return localruntime.Paths{}, nil, err
	}
	if err := localruntime.PreparePathsAfterLock(paths); err != nil {
		lock.Release()
		return localruntime.Paths{}, nil, err
	}
	return paths, lock, nil
}

func writeApplied(stdout io.Writer, head, revision string, lines []string) {
	_, _ = fmt.Fprintf(stdout, "%s %s.\n", head, revision)
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
	}
}

func configReload(ctx context.Context, stdout, stderr io.Writer) int {
	client, handle, err := runningClient(ctx)
	if err != nil {
		return commandError(stderr, "reload configuration", err)
	}
	if client == nil {
		_, _ = fmt.Fprintln(stdout, "The room isn't running. Changes apply when it starts.")
		return ExitOK
	}
	defer client.close()
	data, _, err := client.request(ctx, http.MethodPost, "/v1/config:reload", nil, handle, nil)
	if err != nil {
		return commandError(stderr, "reload configuration", err)
	}
	var result httpapi.ConfigReloadResult
	if json.Unmarshal(data, &result) != nil {
		return commandError(stderr, "reload configuration", errors.New("invalid configuration response"))
	}
	return writeReloadResult(stdout, result)
}

// writeReloadResult prints a reload's outcome in the contract's words and
// returns the exit code.
func writeReloadResult(stdout io.Writer, result httpapi.ConfigReloadResult) int {
	switch result.Outcome {
	case "applied":
		writeApplied(stdout, "Applied configuration", result.Revision, result.Lines)
	case "unchanged":
		_, _ = fmt.Fprintf(stdout, "No changes. Configuration %s.\n", result.Revision)
		for _, line := range result.Lines {
			_, _ = fmt.Fprintln(stdout, line)
		}
	default:
		_, _ = fmt.Fprintln(stdout, "Nothing applied.")
		for _, problem := range result.Problems {
			_, _ = fmt.Fprintln(stdout, problem)
		}
		return ExitFailure
	}
	return ExitOK
}
