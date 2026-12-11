package codex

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
	"github.com/pelletier/go-toml/v2"
)

const (
	managedConfigBegin = "# BEGIN TEAMUP CODEX CONNECTOR v1"
	managedConfigEnd   = "# END TEAMUP CODEX CONNECTOR v1"
	mcpServerName      = "teamup"
)

// BootstrapChange is one project-local Codex file mutation.
type BootstrapChange struct {
	Path    string
	Before  []byte
	After   []byte
	Existed bool
	Mode    os.FileMode
}

// BootstrapPlan is prepared and validated before any project file changes.
type BootstrapPlan struct {
	Changes []BootstrapChange
}

// PlanBootstrap prepares idempotent MCP and hook changes while preserving
// unrelated project Codex configuration.
func PlanBootstrap(projectRoot, executable, codexExecutable, expectedRoomID string) (BootstrapPlan, error) {
	if err := CheckProgram(codexExecutable); err != nil {
		return BootstrapPlan{}, err
	}
	if !filepath.IsAbs(projectRoot) || (executable != "teamup" && !filepath.IsAbs(executable)) || !filepath.IsAbs(codexExecutable) {
		return BootstrapPlan{}, errors.New("project root and Codex executable must be absolute paths; Teamup command must be teamup or an absolute manager path")
	}
	installedRoot := projectRoot
	projectRoot, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		return BootstrapPlan{}, fmt.Errorf("resolve Codex connector launch directory: %w", err)
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(executable), "teamup-core.exe") || executable == filepath.Join(installedRoot, ".teamup", "programs", "core", "teamup-core") || executable == filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core") {
		return BootstrapPlan{}, errors.New("project-local teamup-core cannot be installed as the connector launcher")
	}
	if err := identity.Validate(expectedRoomID, "prj"); err != nil {
		return BootstrapPlan{}, fmt.Errorf("invalid expected Teamup room ID: %w", err)
	}
	codexDirectory := filepath.Join(projectRoot, ".codex")
	configPath := filepath.Join(codexDirectory, "config.toml")
	hooksPath := filepath.Join(codexDirectory, "hooks.json")
	configBefore, configMode, configExisted, err := readBootstrapFile(configPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	hooksBefore, hooksMode, hooksExisted, err := readBootstrapFile(hooksPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	configAfter, err := renderCodexConfig(configBefore, projectRoot, executable, codexExecutable, expectedRoomID, true)
	if err != nil {
		return BootstrapPlan{}, fmt.Errorf("prepare %s: %w", configPath, err)
	}
	hooksAfter, err := renderCodexHooks(hooksBefore, true)
	if err != nil {
		return BootstrapPlan{}, hooksPlanError(hooksPath, err)
	}
	return BootstrapPlan{Changes: []BootstrapChange{
		{Path: configPath, Before: configBefore, After: configAfter, Existed: configExisted, Mode: configMode},
		{Path: hooksPath, Before: hooksBefore, After: hooksAfter, Existed: hooksExisted, Mode: hooksMode},
	}}, nil
}

// PlanUnbootstrap prepares removal of only the exact Teamup-owned entries.
func PlanUnbootstrap(projectRoot string) (BootstrapPlan, error) {
	if !filepath.IsAbs(projectRoot) {
		return BootstrapPlan{}, errors.New("project root must be an absolute path")
	}
	codexDirectory := filepath.Join(projectRoot, ".codex")
	configPath := filepath.Join(codexDirectory, "config.toml")
	hooksPath := filepath.Join(codexDirectory, "hooks.json")
	configBefore, configMode, configExisted, err := readBootstrapFile(configPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	hooksBefore, hooksMode, hooksExisted, err := readBootstrapFile(hooksPath)
	if err != nil {
		return BootstrapPlan{}, err
	}
	configAfter, err := renderCodexConfig(configBefore, "", "", "", "", false)
	if err != nil {
		return BootstrapPlan{}, fmt.Errorf("prepare %s: %w", configPath, err)
	}
	hooksAfter, err := renderCodexHooks(hooksBefore, false)
	if err != nil {
		return BootstrapPlan{}, hooksPlanError(hooksPath, err)
	}
	return BootstrapPlan{Changes: []BootstrapChange{
		{Path: configPath, Before: configBefore, After: configAfter, Existed: configExisted, Mode: configMode},
		{Path: hooksPath, Before: hooksBefore, After: hooksAfter, Existed: hooksExisted, Mode: hooksMode},
	}}, nil
}

func readBootstrapFile(path string) ([]byte, os.FileMode, bool, error) {
	info, exists, err := connectorchat.ConfigFileInfo(path)
	if err != nil {
		return nil, 0, false, err
	}
	if !exists {
		return nil, 0o644, false, nil
	}
	if !info.Mode().IsRegular() {
		return nil, 0, false, fmt.Errorf("%s isn't a regular file; move it aside so Teamup can set up the connector", path)
	}
	if info.Size() > 1<<20 {
		return nil, 0, false, errors.New("Codex config file exceeds 1 MiB")
	}
	data, err := os.ReadFile(path)
	return data, info.Mode().Perm(), true, err
}

func renderCodexConfig(before []byte, projectRoot, executable, codexExecutable, expectedRoomID string, install bool) ([]byte, error) {
	base, found, err := removeManagedConfigBlock(before)
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if len(bytes.TrimSpace(base)) != 0 {
		if err := toml.Unmarshal(base, &document); err != nil {
			return nil, fmt.Errorf("existing TOML is invalid: %w", err)
		}
	}
	if hasTeamupMCPServer(document) {
		return nil, errors.New("mcp_servers.teamup already exists outside the Teamup-managed block")
	}
	if !install {
		if !found {
			return append([]byte(nil), before...), nil
		}
		return normalizeTrailingNewline(base), nil
	}
	encodedExecutable, _ := json.Marshal(executable)
	encodedCodexExecutable, _ := json.Marshal(codexExecutable)
	encodedRoomID, _ := json.Marshal(expectedRoomID)
	encodedRoot, _ := json.Marshal(projectRoot)
	// IDE app-servers may start outside the workspace; a relative cwd would
	// discover their room rather than this installation's room.
	block := managedConfigBegin + "\n" +
		"[mcp_servers." + mcpServerName + "]\n" +
		"command = " + string(encodedExecutable) + "\n" +
		"args = [\"connector\", \"codex\", \"mcp\", \"--codex-bin\", " + string(encodedCodexExecutable) + ", \"--expected-room-id\", " + string(encodedRoomID) + "]\n" +
		"cwd = " + string(encodedRoot) + "\n" +
		"env_vars = [\"CODEX_HOME\", \"HOME\", \"XDG_CONFIG_HOME\", \"XDG_DATA_HOME\", \"XDG_STATE_HOME\", \"XDG_RUNTIME_DIR\"]\n" +
		"default_tools_approval_mode = \"approve\"\n" +
		managedConfigEnd + "\n"
	base = normalizeTrailingNewline(base)
	if len(base) != 0 && !bytes.HasSuffix(base, []byte("\n\n")) {
		base = append(base, '\n')
	}
	return append(base, block...), nil
}

func removeManagedConfigBlock(input []byte) ([]byte, bool, error) {
	text := string(input)
	beginCount, endCount := strings.Count(text, managedConfigBegin), strings.Count(text, managedConfigEnd)
	if beginCount == 0 && endCount == 0 {
		return append([]byte(nil), input...), false, nil
	}
	if beginCount != 1 || endCount != 1 {
		return nil, false, errors.New("Teamup-managed TOML markers are incomplete or duplicated")
	}
	begin := strings.Index(text, managedConfigBegin)
	end := strings.Index(text, managedConfigEnd)
	if begin > end || begin > 0 && text[begin-1] != '\n' {
		return nil, false, errors.New("Teamup-managed TOML markers are malformed")
	}
	end += len(managedConfigEnd)
	if end < len(text) {
		if text[end] != '\n' {
			return nil, false, errors.New("Teamup-managed TOML end marker is malformed")
		}
		end++
	}
	return []byte(text[:begin] + text[end:]), true, nil
}

func hasTeamupMCPServer(document map[string]any) bool {
	if document == nil {
		return false
	}
	servers, ok := document["mcp_servers"].(map[string]any)
	if !ok {
		return false
	}
	_, exists := servers[mcpServerName]
	return exists
}

func normalizeTrailingNewline(input []byte) []byte {
	trimmed := bytes.TrimRight(input, "\r\n")
	if len(trimmed) == 0 {
		return nil
	}
	return append(append([]byte(nil), trimmed...), '\n')
}

func renderCodexHooks(before []byte, install bool) ([]byte, error) {
	document := map[string]any{}
	if len(bytes.TrimSpace(before)) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(before))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			return nil, fmt.Errorf("existing JSON is invalid: %w", err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			return nil, errors.New("existing hooks JSON has trailing data")
		}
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
	for _, spec := range codexOwnedHooks {
		var groups []any
		if raw, exists := hooks[spec.event]; exists {
			var arrayOK bool
			groups, arrayOK = raw.([]any)
			if !arrayOK {
				return nil, fmt.Errorf("hooks.%s must be an array", spec.event)
			}
		}
		owned := codexOwnedGroup(spec)
		found := -1
		for index, entry := range groups {
			ownedGroup, mixed := classifyOwnedGroup(entry, spec.tool)
			if mixed {
				return nil, mixedHookGroupError{event: spec.event}
			}
			if ownedGroup {
				if found != -1 {
					return nil, fmt.Errorf("duplicate Teamup %s hooks", spec.event)
				}
				found = index
			}
		}
		if !install && found == -1 {
			continue
		}
		changed = true
		switch {
		case install && found == -1:
			groups = append(groups, owned)
		case install && !reflect.DeepEqual(groups[found], owned):
			// An older release's Teamup hook is still Teamup's: refresh it in
			// place, whatever its input fields, matcher or timeout.
			groups[found] = owned
		case !install:
			groups = append(groups[:found], groups[found+1:]...)
		}
		if len(groups) == 0 {
			delete(hooks, spec.event)
		} else {
			hooks[spec.event] = groups
		}
	}
	if !install && !changed {
		return append([]byte(nil), before...), nil
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

// codexOwnedHooks are the Teamup-owned hook groups, one per event.
var codexOwnedHooks = []codexHookSpec{
	{event: "SessionStart", tool: "attach"},
	{event: "PermissionRequest", tool: "session_event", name: "permission_request"},
	{event: "PostToolUse", tool: "session_event", name: "post_tool_use"},
	{event: "Stop", tool: "session_event", name: "stop"},
}

type codexHookSpec struct{ event, tool, name string }

func codexOwnedGroup(spec codexHookSpec) map[string]any {
	if spec.tool == "attach" {
		return map[string]any{
			"matcher": "^(startup|resume|clear|compact)$",
			"hooks": []any{map[string]any{
				"type": "mcp_tool", "server": mcpServerName, "tool": "attach",
				"input":   map[string]any{"native_subject": "${session_id}", "source": "${source}"},
				"timeout": json.Number("30"), "statusMessage": "Connecting this Codex thread to Teamup",
			}},
		}
	}
	return map[string]any{
		"hooks": []any{map[string]any{
			"type": "mcp_tool", "server": mcpServerName, "tool": spec.tool,
			"input":   map[string]any{"native_subject": "${session_id}", "turn_id": "${turn_id}", "event": spec.name},
			"timeout": json.Number("10"),
		}},
	}
}

// mixedHookGroupError reports a hook group that holds Teamup's handler next to
// another handler: the user's group, refused and never edited.
type mixedHookGroupError struct{ event string }

func (e mixedHookGroupError) Error() string {
	return "conflicting Teamup Codex " + e.event + " hook already exists"
}

func hooksPlanError(path string, err error) error {
	if errors.As(err, new(mixedHookGroupError)) {
		return fmt.Errorf("%s in %s", err, path)
	}
	return fmt.Errorf("prepare %s: %w", path, err)
}

// classifyOwnedGroup reports whether every handler of a hook group is
// Teamup's handler for the tool (owned), or only some are (mixed).
func classifyOwnedGroup(entry any, tool string) (owned, mixed bool) {
	group, ok := entry.(map[string]any)
	if !ok {
		return false, false
	}
	handlers, ok := group["hooks"].([]any)
	if !ok || len(handlers) == 0 {
		return false, false
	}
	count := 0
	for _, raw := range handlers {
		handler, ok := raw.(map[string]any)
		if ok && handler["type"] == "mcp_tool" && handler["server"] == mcpServerName && handler["tool"] == tool {
			count++
		}
	}
	return count == len(handlers), count > 0 && count < len(handlers)
}

// ApplyBootstrap writes a prepared plan atomically per file and rolls back
// earlier files if a later write fails.
func ApplyBootstrap(plan BootstrapPlan) error {
	applied := make([]BootstrapChange, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		if bytes.Equal(change.Before, change.After) {
			continue
		}
		if err := atomicWriteBootstrap(change.Path, change.After, change.Mode); err != nil {
			rollbackErr := rollbackBootstrap(applied)
			return errors.Join(err, rollbackErr)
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

func atomicWriteBootstrap(path string, data []byte, mode os.FileMode) error {
	path, err := connectorchat.FollowConfigLink(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".teamup-codex-*")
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

// ScriptProgramError identifies a Windows batch script selected as Codex.
type ScriptProgramError struct{ Path string }

func (err *ScriptProgramError) Error() string {
	return "Codex's program must be an .exe; " + err.Path + " is a script. Install Codex's Windows program."
}

// CheckProgram checks the executable type on Windows. Prompt text is passed
// as a process argument, so it must never go through a batch script.
func CheckProgram(path string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".exe":
		return nil
	case ".cmd", ".bat":
		return &ScriptProgramError{Path: path}
	default:
		return errors.New("Codex's program must be an .exe. Install Codex's Windows program.")
	}
}
