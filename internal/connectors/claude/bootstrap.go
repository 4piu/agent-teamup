package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	mcpServerName           = "teamup"
	bootstrapMarkerKey      = "TEAMUP_CLAUDE_CONNECTOR"
	bootstrapMarker         = "byoc-v1"
	expectedRoomEnvironment = "TEAMUP_EXPECTED_ROOM_ID"
	maximumConfigBytes      = 1 << 20
)

type InstallState string

const (
	InstallInstalled    InstallState = "installed"
	InstallNotInstalled InstallState = "not_installed"
	InstallInvalid      InstallState = "invalid"
)

type BootstrapChange struct {
	Path    string
	Before  []byte
	After   []byte
	Existed bool
	Mode    os.FileMode
	// Delete removes the file instead of writing After.
	Delete bool
}

type BootstrapPlan struct {
	Changes []BootstrapChange
	// Warnings name project settings that limit the installed integration.
	Warnings []string
}

func PlanBootstrap(projectRoot, executable, expectedRoomID string) (BootstrapPlan, error) {
	if !filepath.IsAbs(projectRoot) || (executable != "teamup" && !filepath.IsAbs(executable)) {
		return BootstrapPlan{}, errors.New("project root must be absolute; Teamup command must be teamup or an absolute manager path")
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(executable), "teamup-core.exe") || executable == filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core") {
		return BootstrapPlan{}, errors.New("project-local teamup-core cannot be installed as the connector launcher")
	}
	if err := identity.Validate(expectedRoomID, "prj"); err != nil {
		return BootstrapPlan{}, fmt.Errorf("invalid expected Teamup room ID: %w", err)
	}
	return planBootstrap(projectRoot, executable, expectedRoomID, true)
}

func PlanUnbootstrap(projectRoot string) (BootstrapPlan, error) {
	if !filepath.IsAbs(projectRoot) {
		return BootstrapPlan{}, errors.New("project root must be an absolute path")
	}
	return planBootstrap(projectRoot, "", "", false)
}

func planBootstrap(projectRoot, executable, expectedRoomID string, install bool) (BootstrapPlan, error) {
	mcpPath := filepath.Join(projectRoot, ".mcp.json")
	mcpBefore, mcpMode, mcpExisted, err := readBootstrapFile(projectRoot, mcpPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	mcpAfter, err := renderMCPConfig(mcpBefore, executable, expectedRoomID, install)
	if err != nil {
		return BootstrapPlan{}, fmt.Errorf("prepare %s: %w", mcpPath, err)
	}
	settingsPath := filepath.Join(projectRoot, ".claude", "settings.json")
	settingsBefore, settingsMode, settingsExisted, err := readBootstrapFile(projectRoot, settingsPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	settingsAfter, err := renderClaudeSettings(settingsBefore, install, executable)
	if err != nil {
		var mixed mixedHookGroupError
		if errors.As(err, &mixed) {
			return BootstrapPlan{}, fmt.Errorf("conflicting Teamup Claude %s hook already exists in %s", mixed.event, settingsPath)
		}
		return BootstrapPlan{}, fmt.Errorf("prepare %s: %w", settingsPath, err)
	}
	commandPath := filepath.Join(projectRoot, ".claude", "commands", joinCommandFile)
	commandBefore, commandMode, commandExisted, err := readBootstrapFile(projectRoot, commandPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	command := BootstrapChange{Path: commandPath, Before: commandBefore, After: commandBefore, Existed: commandExisted, Mode: commandMode}
	switch {
	case install && !commandExisted:
		command.After, command.Mode = []byte(joinCommandContent), 0o644
	case !install && commandExisted && string(commandBefore) == joinCommandContent:
		command.Delete = true
	}
	// A user-edited /teamup-join file is left untouched in both directions.
	plan := BootstrapPlan{Changes: []BootstrapChange{
		{Path: mcpPath, Before: mcpBefore, After: mcpAfter, Existed: mcpExisted, Mode: mcpMode},
		{Path: settingsPath, Before: settingsBefore, After: settingsAfter, Existed: settingsExisted, Mode: settingsMode},
		command,
	}}
	if install {
		if warning := localStatusLineWarning(projectRoot); warning != "" {
			plan.Warnings = append(plan.Warnings, warning)
		}
	}
	return plan, nil
}

const joinCommandFile = "teamup-join.md"

// joinCommandContent is the project /teamup-join command (owner decision D3).
// It only asks the agent to call the trusted join tool; identity is checked
// by the connector.
const joinCommandContent = `---
description: Join this Claude conversation to the Teamup room
---
Join this conversation to the Teamup room: call the Teamup ` + "`join`" + ` tool with
` + "`session_id`" + ` set to the value from the "Teamup session_id" line in your context
(or the output of ` + "`echo $CLAUDE_CODE_SESSION_ID`" + `) and ` + "`idempotency_key`" + ` set to a new
unique key such as ` + "`join-`" + ` followed by the current time. Report the outcome.
`

const sessionContextArgs = "connector claude session-context"

// commandHookEvents are the Claude events whose Teamup command hook records
// the session's last lifecycle observation; SessionStart also prints the
// session ID context.
var commandHookEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "PermissionRequest",
	"SubagentStart", "SubagentStop", "PreCompact", "PostCompact"}

func sessionContextCommand(executable string) string {
	if executable == "teamup" {
		return "teamup " + sessionContextArgs
	}
	return "'" + strings.ReplaceAll(executable, "'", `'\''`) + "' " + sessionContextArgs
}

// isSessionContextGroup recognizes Teamup's SessionStart command hook group by
// its exact shape and command suffix, whatever executable path it names.
func isSessionContextGroup(entry any) bool {
	group, ok := entry.(map[string]any)
	if !ok || len(group) != 1 {
		return false
	}
	handlers, ok := group["hooks"].([]any)
	if !ok || len(handlers) != 1 {
		return false
	}
	handler, ok := handlers[0].(map[string]any)
	if !ok || len(handler) != 3 || handler["type"] != "command" || handler["timeout"] != json.Number("10") {
		return false
	}
	command, ok := handler["command"].(string)
	return ok && ownedSessionContextCommand(command)
}

// ownedSessionContextCommand accepts only the exact forms this installer
// writes: "teamup <args>" or a single-quoted absolute executable path followed
// by the args. Any other shell text, including a lookalike suffix, is foreign.
func ownedSessionContextCommand(command string) bool {
	if command == "teamup "+sessionContextArgs {
		return true
	}
	quoted, found := strings.CutSuffix(command, " "+sessionContextArgs)
	if !found || len(quoted) < 2 || quoted[0] != '\'' {
		return false
	}
	path, ok := unquoteSingle(quoted)
	return ok && filepath.IsAbs(path) && sessionContextCommand(path) == command
}

// unquoteSingle reverses sessionContextCommand's quoting: '…' segments joined
// by \' escapes, and nothing else.
func unquoteSingle(value string) (string, bool) {
	var out strings.Builder
	for len(value) > 0 {
		switch {
		case strings.HasPrefix(value, `\'`):
			out.WriteByte('\'')
			value = value[2:]
		case value[0] == '\'':
			end := strings.IndexByte(value[1:], '\'')
			if end < 0 {
				return "", false
			}
			out.WriteString(value[1 : 1+end])
			value = value[2+end:]
		default:
			return "", false
		}
	}
	return out.String(), true
}

func sessionContextGroup(command string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": json.Number("10")}}}
}

func readBootstrapFile(projectRoot, path string) ([]byte, os.FileMode, bool, error) {
	if err := validateBootstrapParents(projectRoot, path); err != nil {
		return nil, 0, false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0o644, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, 0, false, errors.New("refusing to modify a non-regular or symlinked Claude project config")
	}
	if info.Size() > maximumConfigBytes {
		return nil, 0, false, errors.New("Claude project config exceeds 1 MiB")
	}
	data, err := os.ReadFile(path)
	return data, info.Mode().Perm(), true, err
}

func validateBootstrapParents(projectRoot, path string) error {
	root, err := os.Lstat(projectRoot)
	if err != nil {
		return err
	}
	if !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return errors.New("project root must be a non-symlinked directory")
	}
	relative, err := filepath.Rel(projectRoot, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("Claude project config must stay inside the project root")
	}
	current := projectRoot
	for _, name := range strings.Split(filepath.Dir(relative), string(filepath.Separator)) {
		if name == "." || name == "" {
			continue
		}
		current = filepath.Join(current, name)
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		if statErr != nil {
			return statErr
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("refusing unsafe Claude project configuration directory")
		}
	}
	return nil
}

func renderMCPConfig(before []byte, executable, expectedRoomID string, install bool) ([]byte, error) {
	document := map[string]any{}
	if len(bytes.TrimSpace(before)) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(before))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			return nil, fmt.Errorf("existing JSON is invalid: %w", err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			return nil, errors.New("existing JSON has trailing data")
		}
	}
	servers, ok := document["mcpServers"].(map[string]any)
	if !ok {
		if _, exists := document["mcpServers"]; exists {
			return nil, errors.New("mcpServers must be a JSON object")
		}
		servers = map[string]any{}
		document["mcpServers"] = servers
	}
	if current, exists := servers[mcpServerName]; exists && !ownedMCPEntry(current) {
		return nil, errors.New("mcpServers.teamup already exists outside Teamup ownership")
	}
	if install {
		servers[mcpServerName] = managedMCPEntry(executable, expectedRoomID)
	} else {
		delete(servers, mcpServerName)
		if len(servers) == 0 {
			delete(document, "mcpServers")
		}
	}
	if !install && len(document) == 0 && len(bytes.TrimSpace(before)) == 0 {
		return nil, nil
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func managedMCPEntry(executable, expectedRoomID string) map[string]any {
	environment := map[string]any{bootstrapMarkerKey: bootstrapMarker, expectedRoomEnvironment: expectedRoomID}
	return map[string]any{
		"type": "stdio", "command": executable,
		"args": []any{"connector", "claude", "mcp"},
		"env":  environment,
	}
}

func ownedMCPEntry(value any) bool {
	entry, ok := value.(map[string]any)
	if !ok || len(entry) != 4 || entry["type"] != "stdio" {
		return false
	}
	command, ok := entry["command"].(string)
	if !ok || (command != "teamup" && !filepath.IsAbs(command)) {
		return false
	}
	environment, ok := entry["env"].(map[string]any)
	if !ok || environment[bootstrapMarkerKey] != bootstrapMarker || len(environment) < 1 || len(environment) > 2 {
		return false
	}
	for key, value := range environment {
		switch key {
		case bootstrapMarkerKey:
		case expectedRoomEnvironment:
			if roomID, ok := value.(string); !ok || identity.Validate(roomID, "prj") != nil {
				return false
			}
		default:
			return false
		}
	}
	return reflect.DeepEqual(entry["args"], []any{"connector", "claude", "mcp"})
}

// mixedHookGroupError reports a hook group that holds a Teamup handler next to
// another handler. Such a group is the user's, so it is refused, never edited.
type mixedHookGroupError struct{ event string }

func (e mixedHookGroupError) Error() string {
	return "conflicting Teamup Claude " + e.event + " hook already exists"
}

// classifyTeamupHandlers counts a hook group's handlers that are Teamup's: the
// event's mcp_tool handler for tool, and the session-context command hook. other
// reports a handler that is neither. A group with only Teamup handlers is
// Teamup-owned whatever its input, timeout, matcher or executable path (R-23a);
// one that also holds another handler is the user's.
func classifyTeamupHandlers(entry any, tool string, hasTool bool) (tools, contexts int, other bool) {
	group, ok := entry.(map[string]any)
	if !ok {
		return 0, 0, false
	}
	handlers, ok := group["hooks"].([]any)
	if !ok {
		return 0, 0, false
	}
	for _, raw := range handlers {
		handler, _ := raw.(map[string]any)
		switch {
		case hasTool && handler["type"] == "mcp_tool" && handler["server"] == mcpServerName && handler["tool"] == tool:
			tools++
		case handler != nil && teamupSessionContextHandler(handler):
			contexts++
		default:
			other = true
		}
	}
	return tools, contexts, other
}

func nonNilGroups(groups []any) []any {
	if groups == nil {
		return []any{}
	}
	return groups
}

func teamupSessionContextHandler(handler map[string]any) bool {
	command, ok := handler["command"].(string)
	return ok && handler["type"] == "command" && ownedSessionContextCommand(command)
}

func renderClaudeSettings(before []byte, install bool, executable string) ([]byte, error) {
	document, err := decodeJSONObject(before)
	if err != nil {
		return nil, err
	}
	hooks, ok := document["hooks"].(map[string]any)
	if !ok {
		if _, exists := document["hooks"]; exists {
			return nil, errors.New("hooks must be a JSON object")
		}
		hooks = map[string]any{}
		document["hooks"] = hooks
	}
	changed := false
	specifications := map[string]claudeHookSpecification{}
	events := []string{}
	for _, specification := range claudeHookSpecifications() {
		specifications[specification.event] = specification
		events = append(events, specification.event)
	}
	for _, event := range commandHookEvents {
		if _, listed := specifications[event]; !listed {
			events = append(events, event)
		}
	}
	for _, event := range events {
		specification, hasSpecification := specifications[event]
		wantsContext := false
		for _, name := range commandHookEvents {
			wantsContext = wantsContext || name == event
		}
		var groups []any
		if raw, exists := hooks[event]; exists {
			var ok bool
			if groups, ok = raw.([]any); !ok {
				return nil, fmt.Errorf("hooks.%s must be an array", event)
			}
		}
		// Teamup's command hook: on SessionStart it tells the agent its
		// session ID (P6); on each listed event it records the session's last
		// lifecycle observation. An empty executable (inspection) keeps an
		// existing owned command hook as is.
		contextCommand := "teamup " + sessionContextArgs
		if executable != "" {
			contextCommand = sessionContextCommand(executable)
		}
		out := make([]any, 0, len(groups)+2)
		seenTool, seenContext := false, false
		for _, group := range groups {
			tool, context, other := classifyTeamupHandlers(group, specification.tool, hasSpecification)
			switch {
			case other && (tool > 0 || context > 0):
				return nil, mixedHookGroupError{event}
			case tool == 0 && context == 0:
				out = append(out, group)
				continue
			}
			if tool > 0 && seenTool {
				return nil, fmt.Errorf("duplicate Teamup Claude %s hooks", event)
			}
			if context > 0 && seenContext {
				return nil, fmt.Errorf("duplicate Teamup Claude %s command hooks", event)
			}
			seenTool, seenContext = seenTool || tool > 0, seenContext || context > 0
			if !install {
				changed = true
				continue
			}
			// Every Teamup-owned group is replaced in place by the release's
			// exact entries; a group holding both kinds becomes the pair.
			if tool > 0 {
				out = append(out, specification.group)
			}
			if context > 0 {
				if tool == 0 && executable == "" {
					out = append(out, group)
				} else {
					out = append(out, sessionContextGroup(contextCommand))
				}
			}
		}
		if install && hasSpecification && !seenTool {
			out = append(out, specification.group)
		}
		if install && wantsContext && !seenContext {
			out = append(out, sessionContextGroup(contextCommand))
		}
		if !reflect.DeepEqual(out, nonNilGroups(groups)) {
			changed = true
		}
		if len(out) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = out
		}
	}
	// Teamup's status-line wrapper records runtime observations and runs the
	// user's own status line.
	statusLineChanged, err := renderStatusLine(document, install, executable)
	if err != nil {
		return nil, err
	}
	changed = changed || statusLineChanged
	if !changed {
		return append([]byte(nil), before...), nil
	}
	if len(hooks) == 0 {
		delete(document, "hooks")
	}
	if !install && len(document) == 0 && len(bytes.TrimSpace(before)) == 0 {
		return nil, nil
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func decodeJSONObject(data []byte) (map[string]any, error) {
	document := map[string]any{}
	if len(bytes.TrimSpace(data)) == 0 {
		return document, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("existing JSON is invalid: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("existing JSON has trailing data")
	}
	return document, nil
}

func claudeSessionCheckHook() map[string]any {
	return map[string]any{
		"matcher": "^(resume|clear|compact|fork)$",
		"hooks": []any{map[string]any{
			"type": "mcp_tool", "server": mcpServerName, "tool": "session_check",
			"input":   map[string]any{"native_subject": "${session_id}", "source": "${source}"},
			"timeout": json.Number("30"), "statusMessage": "Verifying Claude conversation identity for Teamup",
		}},
	}
}

type claudeHookSpecification struct {
	event string
	tool  string
	group map[string]any
}

func claudeHookSpecifications() []claudeHookSpecification {
	specifications := []claudeHookSpecification{{event: "SessionStart", tool: "session_check", group: claudeSessionCheckHook()}}
	for _, event := range []struct {
		name  string
		value string
	}{
		{name: "UserPromptSubmit", value: "user_prompt_submit"},
		{name: "PermissionRequest", value: "permission_request"},
		{name: "PreToolUse", value: "pre_tool_use"},
		{name: "PostToolUse", value: "post_tool_use"},
		{name: "PostToolUseFailure", value: "post_tool_use_failure"},
		{name: "PermissionDenied", value: "permission_denied"},
		{name: "Stop", value: "stop"},
	} {
		specification := claudeHookSpecification{
			event: event.name, tool: "session_event", group: claudeSessionEventHook(event.value, false, event.value == "user_prompt_submit"),
		}
		specifications = append(specifications, specification)
	}
	specifications = append(specifications, claudeHookSpecification{
		event: "StopFailure", tool: "session_event", group: claudeSessionEventHook("stop_failure", true, false),
	})
	return specifications
}

func claudeSessionEventHook(event string, includeError, includePrompt bool) map[string]any {
	input := map[string]any{
		"native_subject": "${session_id}", "event": event, "agent_id": "${agent_id}",
	}
	if includePrompt || event == "stop" {
		input["prompt_id"] = "${prompt_id}"
	}
	if includeError {
		input["error"] = "${error}"
	}
	if includePrompt {
		input["prompt"] = "${prompt}"
	}
	return map[string]any{"hooks": []any{map[string]any{
		"type": "mcp_tool", "server": mcpServerName, "tool": "session_event",
		"input": input, "timeout": json.Number("10"),
	}}}
}

func ApplyBootstrap(plan BootstrapPlan) error {
	applied := make([]BootstrapChange, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		if change.Delete {
			if err := os.Remove(change.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.Join(err, rollbackBootstrap(applied))
			}
			applied = append(applied, change)
			continue
		}
		if bytes.Equal(change.Before, change.After) {
			continue
		}
		if err := atomicWriteBootstrap(change.Path, change.After, change.Mode); err != nil {
			return errors.Join(err, rollbackBootstrap(applied))
		}
		applied = append(applied, change)
	}
	return nil
}

func rollbackBootstrap(changes []BootstrapChange) error {
	var result error
	for index := len(changes) - 1; index >= 0; index-- {
		change := changes[index]
		if !change.Existed {
			if err := os.Remove(change.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, err)
			}
			continue
		}
		result = errors.Join(result, atomicWriteBootstrap(change.Path, change.Before, change.Mode))
	}
	return result
}

func InspectBootstrap(projectRoot string) InstallState {
	if !filepath.IsAbs(projectRoot) {
		return InstallInvalid
	}
	mcpState := inspectMCPBootstrap(projectRoot)
	hookState := inspectHookBootstrap(projectRoot)
	if mcpState == InstallInstalled && hookState == InstallInstalled {
		return InstallInstalled
	}
	if mcpState == InstallNotInstalled && hookState == InstallNotInstalled {
		return InstallNotInstalled
	}
	return InstallInvalid
}

func inspectMCPBootstrap(projectRoot string) InstallState {
	data, _, existed, err := readBootstrapFile(projectRoot, filepath.Join(projectRoot, ".mcp.json"))
	if err != nil || !existed {
		if !existed && err == nil {
			return InstallNotInstalled
		}
		return InstallInvalid
	}
	document, err := decodeJSONObject(data)
	if err != nil {
		return InstallInvalid
	}
	servers, ok := document["mcpServers"].(map[string]any)
	if !ok {
		if _, exists := document["mcpServers"]; exists {
			return InstallInvalid
		}
		return InstallNotInstalled
	}
	entry, exists := servers[mcpServerName]
	if !exists {
		return InstallNotInstalled
	}
	if !ownedMCPEntry(entry) {
		return InstallInvalid
	}
	environment := entry.(map[string]any)["env"].(map[string]any)
	if _, pinned := environment[expectedRoomEnvironment]; !pinned {
		return InstallInvalid
	}
	return InstallInstalled
}

func inspectHookBootstrap(projectRoot string) InstallState {
	data, _, existed, err := readBootstrapFile(projectRoot, filepath.Join(projectRoot, ".claude", "settings.json"))
	if err != nil || !existed {
		if !existed && err == nil {
			return InstallNotInstalled
		}
		return InstallInvalid
	}
	withHooks, err := renderClaudeSettings(data, true, "")
	if err != nil {
		return InstallInvalid
	}
	withoutHooks, err := renderClaudeSettings(data, false, "")
	if err != nil {
		return InstallInvalid
	}
	if bytes.Equal(data, withHooks) {
		return InstallInstalled
	}
	if bytes.Equal(data, withoutHooks) {
		return InstallNotInstalled
	}
	return InstallInvalid
}

func atomicWriteBootstrap(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".teamup-claude-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode.Perm()); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return connectorchat.PublishConfigFile(temporaryPath, path)
}
