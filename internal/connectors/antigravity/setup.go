package antigravity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

// The person-run connector's setup files (spec AB-18 to AB-20, install.md §9).
const (
	setupServerName     = "teamup"
	setupMarkerKey      = "TEAMUP_ANTIGRAVITY_CONNECTOR"
	setupMarker         = "byoc-v1"
	setupRoomEnv        = "TEAMUP_EXPECTED_ROOM_ID"
	PermissionRule      = "mcp(teamup/*)"
	hookCommandArgs     = "connector antigravity hook"
	maximumSetupBytes   = 1 << 20
	setupHookTimeoutSec = "10"
)

// hookEvents are the five events Teamup hooks, in rendering order. PreToolUse
// is never hooked (AB-5).
var hookEvents = []string{"SessionStart", "PreInvocation", "PostInvocation", "PostToolUse", "Stop"}

type InstallState string

const (
	InstallInstalled    InstallState = "installed"
	InstallNotInstalled InstallState = "not_installed"
	InstallInvalid      InstallState = "invalid"
)

// SetupChange is one setup file's before and after.
type SetupChange struct {
	Path    string
	Before  []byte
	After   []byte
	Existed bool
	Mode    os.FileMode
	// DirMode is the mode for folders this change has to create.
	DirMode os.FileMode
	Delete  bool
}

// SetupPlan lists the files in output order and the lines to print after them.
type SetupPlan struct {
	Changes []SetupChange
	// Notes are printed on standard output after the file lines (AB-19's rule-kept line).
	Notes []string
}

// UserSettingsPath is the Antigravity CLI's user settings file (AB-18).
func UserSettingsPath(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

func workspaceMCPPath(root string) string   { return filepath.Join(root, ".agents", "mcp_config.json") }
func workspaceHooksPath(root string) string { return filepath.Join(root, ".agents", "hooks.json") }

// PlanInstall renders the three setup files for a project. executable is
// "teamup" or an absolute launcher path.
func PlanInstall(projectRoot, home, executable, roomID string) (SetupPlan, error) {
	if !filepath.IsAbs(projectRoot) || !filepath.IsAbs(home) || (executable != "teamup" && !filepath.IsAbs(executable)) {
		return SetupPlan{}, errors.New("project root and home must be absolute; Teamup command must be teamup or an absolute manager path")
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(executable), "teamup-core.exe") || executable == filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core") {
		return SetupPlan{}, errors.New("project-local teamup-core cannot be installed as the connector launcher")
	}
	if runtime.GOOS == "windows" && strings.Contains(executable, "%") {
		return SetupPlan{}, &InvalidHookProgramError{Path: executable}
	}
	if err := identity.Validate(roomID, "prj"); err != nil {
		return SetupPlan{}, fmt.Errorf("invalid expected Teamup room ID: %w", err)
	}
	return planSetup(projectRoot, home, executable, roomID, true)
}

// PlanUninstall removes the two workspace entries and keeps the permission rule.
func PlanUninstall(projectRoot, home string) (SetupPlan, error) {
	if !filepath.IsAbs(projectRoot) || !filepath.IsAbs(home) {
		return SetupPlan{}, errors.New("project root and home must be absolute paths")
	}
	return planSetup(projectRoot, home, "", "", false)
}

// PlanProjectUninstall removes only the two workspace entries, as `teamup
// destroy` does; the user's permission rule is untouched (AB-19).
func PlanProjectUninstall(projectRoot string) (SetupPlan, error) {
	if !filepath.IsAbs(projectRoot) {
		return SetupPlan{}, errors.New("project root must be an absolute path")
	}
	mcpPath, hooksPath := workspaceMCPPath(projectRoot), workspaceHooksPath(projectRoot)
	mcp, err := readSetupFile(projectRoot, mcpPath)
	if err != nil {
		return SetupPlan{}, err
	}
	hooks, err := readSetupFile(projectRoot, hooksPath)
	if err != nil {
		return SetupPlan{}, err
	}
	mcpAfter, err := renderMCPConfig(mcp.data, "", "", false)
	if err != nil {
		if errors.Is(err, errForeignServer) {
			return SetupPlan{}, fmt.Errorf("conflicting Teamup Antigravity server already exists in %s", mcpPath)
		}
		return SetupPlan{}, fmt.Errorf("prepare %s: %w", mcpPath, err)
	}
	hooksAfter, err := renderHooksFile(hooks.data, "", false)
	if err != nil {
		if errors.Is(err, errForeignHooks) {
			return SetupPlan{}, fmt.Errorf("conflicting Teamup Antigravity hooks already exist in %s", hooksPath)
		}
		return SetupPlan{}, fmt.Errorf("prepare %s: %w", hooksPath, err)
	}
	return SetupPlan{Changes: []SetupChange{
		finishChange(mcpPath, mcp, mcpAfter, 0o644, 0o755),
		finishChange(hooksPath, hooks, hooksAfter, 0o644, 0o755),
	}}, nil
}

func planSetup(projectRoot, home, executable, roomID string, install bool) (SetupPlan, error) {
	mcpPath, hooksPath, settingsPath := workspaceMCPPath(projectRoot), workspaceHooksPath(projectRoot), UserSettingsPath(home)
	mcp, err := readSetupFile(projectRoot, mcpPath)
	if err != nil {
		return SetupPlan{}, err
	}
	hooks, err := readSetupFile(projectRoot, hooksPath)
	if err != nil {
		return SetupPlan{}, err
	}
	settings, err := readSetupFile(home, settingsPath)
	if err != nil {
		return SetupPlan{}, err
	}
	mcpAfter, err := renderMCPConfig(mcp.data, executable, roomID, install)
	if err != nil {
		if errors.Is(err, errForeignServer) {
			return SetupPlan{}, fmt.Errorf("conflicting Teamup Antigravity server already exists in %s", mcpPath)
		}
		return SetupPlan{}, fmt.Errorf("prepare %s: %w", mcpPath, err)
	}
	hooksAfter, err := renderHooksFile(hooks.data, executable, install)
	if err != nil {
		if errors.Is(err, errForeignHooks) {
			return SetupPlan{}, fmt.Errorf("conflicting Teamup Antigravity hooks already exist in %s", hooksPath)
		}
		return SetupPlan{}, fmt.Errorf("prepare %s: %w", hooksPath, err)
	}
	settingsAfter, rulePresent, err := renderUserSettings(settings.data, install)
	if err != nil {
		return SetupPlan{}, fmt.Errorf("prepare %s: %w", settingsPath, err)
	}
	plan := SetupPlan{Changes: []SetupChange{
		finishChange(mcpPath, mcp, mcpAfter, 0o644, 0o755),
		finishChange(hooksPath, hooks, hooksAfter, 0o644, 0o755),
		finishChange(settingsPath, settings, settingsAfter, 0o600, 0o700),
	}}
	if !install && rulePresent {
		plan.Notes = append(plan.Notes, fmt.Sprintf("Kept %s in %s; it covers every project's Teamup server.", PermissionRule, settingsPath))
	}
	return plan, nil
}

func finishChange(path string, read setupFile, after []byte, createMode, dirMode os.FileMode) SetupChange {
	change := SetupChange{Path: path, Before: read.data, After: after, Existed: read.existed, Mode: read.mode, DirMode: dirMode}
	if !read.existed {
		change.Mode = createMode
	}
	// A workspace file whose last Teamup entry was removed and that holds
	// nothing else goes away; an absent result for an existing file means so.
	if after == nil {
		change.After = read.data
		change.Delete = len(bytes.TrimSpace(read.data)) > 0
	}
	return change
}

type setupFile struct {
	data    []byte
	mode    os.FileMode
	existed bool
}

func readSetupFile(base, path string) (setupFile, error) {
	if err := validateSetupParents(base, path); err != nil {
		return setupFile{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return setupFile{mode: 0o644}, nil
	}
	if err != nil {
		return setupFile{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return setupFile{}, fmt.Errorf("refusing to modify a non-regular or symlinked Antigravity setup file: %s", path)
	}
	if info.Size() > maximumSetupBytes {
		return setupFile{}, fmt.Errorf("Antigravity setup file exceeds 1 MiB: %s", path)
	}
	data, err := os.ReadFile(path)
	return setupFile{data: data, mode: info.Mode().Perm(), existed: true}, err
}

func validateSetupParents(base, path string) error {
	root, err := os.Lstat(base)
	if err != nil {
		return err
	}
	if !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return errors.New("setup base folder must be a non-symlinked directory")
	}
	relative, err := filepath.Rel(base, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("Antigravity setup file must stay inside its base folder")
	}
	current := base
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
			return errors.New("refusing unsafe Antigravity setup folder")
		}
	}
	return nil
}

var (
	errForeignServer = errors.New("a teamup server exists outside Teamup ownership")
	errForeignHooks  = errors.New("a teamup hook set exists outside Teamup ownership")
)

// subObject returns document[key] as an object, creating it when absent.
func subObject(document *object, key, label string) (*object, bool, error) {
	raw, exists := document.get(key)
	if !exists {
		return newObject(), false, nil
	}
	sub, ok := raw.(*object)
	if !ok {
		return nil, true, fmt.Errorf("%s must be a JSON object", label)
	}
	return sub, true, nil
}

func renderMCPConfig(before []byte, executable, roomID string, install bool) ([]byte, error) {
	document, err := decodeObject(before)
	if err != nil {
		return nil, err
	}
	servers, _, err := subObject(document, "mcpServers", "mcpServers")
	if err != nil {
		return nil, err
	}
	current, exists := servers.get(setupServerName)
	if exists && !ownedMCPEntry(current) {
		return nil, errForeignServer
	}
	original, err := encodeObject(document)
	if err != nil {
		return nil, err
	}
	if install {
		entry := managedMCPEntry(executable, roomID)
		if exists {
			// The person's own `disabled` value stays.
			if disabled, ok := current.(*object).get("disabled"); ok {
				entry.set("disabled", disabled)
			}
		}
		servers.set(setupServerName, entry)
		document.set("mcpServers", servers)
	} else {
		servers.remove(setupServerName)
		if len(servers.keys) == 0 {
			document.remove("mcpServers")
		} else {
			document.set("mcpServers", servers)
		}
	}
	return finishRender(before, original, document, install)
}

func finishRender(before, original []byte, document *object, install bool) ([]byte, error) {
	after, err := encodeObject(document)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(after, original) {
		return append([]byte(nil), before...), nil
	}
	if !install && len(document.keys) == 0 {
		return nil, nil
	}
	return after, nil
}

func managedMCPEntry(executable, roomID string) *object {
	return obj(
		"command", executable,
		"args", []any{"connector", "antigravity", "mcp"},
		"env", obj(setupMarkerKey, setupMarker, setupRoomEnv, roomID),
	)
}

func ownedMCPEntry(value any) bool {
	entry, ok := value.(*object)
	if !ok {
		return false
	}
	for _, key := range entry.keys {
		switch key {
		case "command", "args", "env", "disabled":
		default:
			return false
		}
	}
	command, ok := entry.values["command"].(string)
	if !ok || (command != "teamup" && !filepath.IsAbs(command)) {
		return false
	}
	environment, ok := entry.values["env"].(*object)
	if !ok || environment.values[setupMarkerKey] != setupMarker || len(environment.keys) > 2 {
		return false
	}
	for _, key := range environment.keys {
		switch key {
		case setupMarkerKey:
		case setupRoomEnv:
			if room, ok := environment.values[key].(string); !ok || identity.Validate(room, "prj") != nil {
				return false
			}
		default:
			return false
		}
	}
	args, ok := entry.values["args"].([]any)
	return ok && reflect.DeepEqual(args, []any{"connector", "antigravity", "mcp"})
}

// InvalidHookProgramError identifies a path that cmd.exe would expand.
type InvalidHookProgramError struct{ Path string }

func (err *InvalidHookProgramError) Error() string {
	return "Teamup's program path can't contain %: " + err.Path
}

// HookCommand quotes Teamup's executable for the app's hook shell.
func HookCommand(executable string) string {
	if executable == "teamup" {
		return "teamup " + hookCommandArgs
	}
	if runtime.GOOS == "windows" {
		return "\"" + executable + "\" " + hookCommandArgs
	}
	return "'" + strings.ReplaceAll(executable, "'", `'\''`) + "' " + hookCommandArgs
}

func ownedHookCommand(command string) bool {
	if command == "teamup "+hookCommandArgs {
		return true
	}
	quoted, found := strings.CutSuffix(command, " "+hookCommandArgs)
	if runtime.GOOS == "windows" {
		if !found || len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
			return false
		}
		path := quoted[1 : len(quoted)-1]
		return filepath.IsAbs(path) && !strings.ContainsAny(path, "\"%\r\n")
	}
	if !found || len(quoted) < 2 || quoted[0] != '\'' {
		return false
	}
	path, ok := unquoteSingle(quoted)
	return ok && filepath.IsAbs(path) && HookCommand(path) == command
}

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

func hookHandler(command string) *object {
	return obj("type", "command", "command", command, "timeout", json.Number(setupHookTimeoutSec))
}

func renderHookSet(command string) *object {
	set := newObject()
	for _, event := range hookEvents {
		if event == "PostToolUse" {
			set.set(event, []any{obj("matcher", "*", "hooks", []any{hookHandler(command)})})
			continue
		}
		set.set(event, []any{hookHandler(command)})
	}
	return set
}

// teamupHandlers walks a hook set for handlers: it reports every handler
// (grouped or bare) and false when any entry is not a command handler.
func teamupHandlers(set *object) (commands []string, owned bool) {
	for _, event := range set.keys {
		entries, ok := set.values[event].([]any)
		if !ok {
			return nil, false
		}
		for _, entry := range entries {
			item, ok := entry.(*object)
			if !ok {
				return nil, false
			}
			handlers := []any{item}
			if nested, grouped := item.values["hooks"]; grouped {
				if handlers, ok = nested.([]any); !ok {
					return nil, false
				}
			}
			for _, raw := range handlers {
				handler, ok := raw.(*object)
				if !ok || handler.values["type"] != "command" {
					return nil, false
				}
				command, ok := handler.values["command"].(string)
				if !ok || !ownedHookCommand(command) {
					return nil, false
				}
				commands = append(commands, command)
			}
		}
	}
	return commands, true
}

func ownedHookSet(value any) bool {
	set, ok := value.(*object)
	if !ok {
		return false
	}
	_, owned := teamupHandlers(set)
	return owned
}

func renderHooksFile(before []byte, executable string, install bool) ([]byte, error) {
	document, err := decodeObject(before)
	if err != nil {
		return nil, err
	}
	current, exists := document.get(setupServerName)
	if exists && !ownedHookSet(current) {
		return nil, errForeignHooks
	}
	original, err := encodeObject(document)
	if err != nil {
		return nil, err
	}
	if install {
		command := HookCommand(executable)
		if executable == "" {
			command = HookCommand("teamup")
		}
		document.set(setupServerName, renderHookSet(command))
	} else {
		document.remove(setupServerName)
	}
	return finishRender(before, original, document, install)
}

// renderUserSettings adds or checks the permission rule. Uninstall keeps it
// (AB-19); the second result reports whether the rule is present afterwards.
func renderUserSettings(before []byte, install bool) ([]byte, bool, error) {
	document, err := decodeObject(before)
	if err != nil {
		return nil, false, err
	}
	permissions, _, err := subObject(document, "permissions", "permissions")
	if err != nil {
		return nil, false, err
	}
	var allow []any
	if raw, exists := permissions.get("allow"); exists {
		if allow, _ = raw.([]any); allow == nil {
			return nil, false, errors.New("permissions.allow must be a JSON array")
		}
	}
	present := false
	for _, item := range allow {
		present = present || item == PermissionRule
	}
	if !install || present {
		return append([]byte(nil), before...), present, nil
	}
	permissions.set("allow", append(allow, PermissionRule))
	document.set("permissions", permissions)
	after, err := encodeObject(document)
	return after, true, err
}

// ApplySetup writes the plan, undoing the files already written on a failure.
func ApplySetup(plan SetupPlan) error {
	applied := make([]SetupChange, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		if change.Delete {
			if err := os.Remove(change.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.Join(err, rollbackSetup(applied))
			}
			applied = append(applied, change)
			continue
		}
		if bytes.Equal(change.Before, change.After) {
			continue
		}
		if err := atomicWriteSetup(change.Path, change.After, change.Mode, change.DirMode); err != nil {
			return errors.Join(err, rollbackSetup(applied))
		}
		applied = append(applied, change)
	}
	return nil
}

func rollbackSetup(changes []SetupChange) error {
	var result error
	for index := len(changes) - 1; index >= 0; index-- {
		change := changes[index]
		if !change.Existed {
			if err := os.Remove(change.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, err)
			}
			continue
		}
		result = errors.Join(result, atomicWriteSetup(change.Path, change.Before, change.Mode, change.DirMode))
	}
	return result
}

func atomicWriteSetup(path string, data []byte, mode, dirMode os.FileMode) error {
	if dirMode == 0 {
		dirMode = 0o755
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".teamup-antigravity-*")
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

// SetupInspection is what `teamup check` shows about the setup (AB-20).
type SetupInspection struct {
	State       InstallState
	RuleFile    string
	RulePresent bool
}

// InspectSetup compares the entries with the install rendering for this
// launcher and room (AB-20): a stale launcher path or another project's room
// ID reads invalid.
func InspectSetup(projectRoot, home, executable, roomID string) SetupInspection {
	inspection := SetupInspection{State: InstallInvalid, RuleFile: UserSettingsPath(home)}
	if !filepath.IsAbs(projectRoot) || !filepath.IsAbs(home) {
		return inspection
	}
	if settings, err := readSetupFile(home, inspection.RuleFile); err == nil && settings.existed {
		if _, present, renderErr := renderUserSettings(settings.data, false); renderErr == nil {
			inspection.RulePresent = present
		}
	}
	mcp, hooks := inspectMCP(projectRoot, executable, roomID), inspectHooks(projectRoot, executable)
	switch {
	case mcp == InstallInstalled && hooks == InstallInstalled && inspection.RulePresent:
		inspection.State = InstallInstalled
	case mcp == InstallNotInstalled && hooks == InstallNotInstalled:
		inspection.State = InstallNotInstalled
	}
	return inspection
}

func inspectMCP(projectRoot, executable, roomID string) InstallState {
	file, err := readSetupFile(projectRoot, workspaceMCPPath(projectRoot))
	if err != nil {
		return InstallInvalid
	}
	if !file.existed {
		return InstallNotInstalled
	}
	document, err := decodeObject(file.data)
	if err != nil {
		return InstallInvalid
	}
	servers, exists, err := subObject(document, "mcpServers", "mcpServers")
	if err != nil {
		return InstallInvalid
	}
	if !exists {
		return InstallNotInstalled
	}
	entry, exists := servers.get(setupServerName)
	if !exists {
		return InstallNotInstalled
	}
	if !ownedMCPEntry(entry) {
		return InstallInvalid
	}
	want := managedMCPEntry(executable, roomID)
	got := newObject()
	for _, key := range entry.(*object).keys {
		if key != "disabled" { // the person's own value stays
			got.set(key, entry.(*object).values[key])
		}
	}
	wantJSON, _ := marshalPlain(want)
	gotJSON, _ := marshalPlain(got)
	if !bytes.Equal(wantJSON, gotJSON) {
		return InstallInvalid
	}
	return InstallInstalled
}

func inspectHooks(projectRoot, executable string) InstallState {
	file, err := readSetupFile(projectRoot, workspaceHooksPath(projectRoot))
	if err != nil {
		return InstallInvalid
	}
	if !file.existed {
		return InstallNotInstalled
	}
	document, err := decodeObject(file.data)
	if err != nil {
		return InstallInvalid
	}
	current, exists := document.get(setupServerName)
	if !exists {
		return InstallNotInstalled
	}
	set, ok := current.(*object)
	if !ok {
		return InstallInvalid
	}
	if _, owned := teamupHandlers(set); !owned {
		return InstallInvalid
	}
	want, _ := marshalPlain(renderHookSet(HookCommand(executable)))
	got, _ := marshalPlain(set)
	if !bytes.Equal(want, got) {
		return InstallInvalid
	}
	return InstallInstalled
}

// RuleLocationLine is the diagnostics line naming the permission rule's file.
func (i SetupInspection) RuleLocationLine() string {
	if i.RulePresent {
		return fmt.Sprintf("  Permission rule: %s in %s", PermissionRule, i.RuleFile)
	}
	return fmt.Sprintf("  Permission rule: missing from %s", i.RuleFile)
}
