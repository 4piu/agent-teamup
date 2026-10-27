// Package cli implements the dependency-free teamup command dispatcher.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	teamupamp "github.com/4piu/agent-teamup/internal/connectors/amp"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	"github.com/4piu/agent-teamup/internal/connectors/managedacp"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/opencodebootstrap"
)

// Stable process exit codes.
const (
	ExitOK               = 0
	ExitFailure          = 1
	ExitUsage            = 2
	ExitNotFoundConflict = 3
	ExitUnavailable      = 4
	ExitForbidden        = 5
	ExitOperationFailed  = 6
	ExitOutcomeUnknown   = 7
)

const testCommandsEnvironment = "TEAMUP_ENABLE_TEST_COMMANDS"

// Environment returns the value of an environment variable.
type Environment func(string) string

// Run dispatches one CLI invocation and returns a stable process exit code.
// Command output is written to stdout; diagnostics and usage errors go to stderr.
func Run(args []string, getenv Environment, stdout, stderr io.Writer) int {
	return RunWithIO(args, getenv, os.Stdin, stdout, stderr)
}

// RunWithIO is the testable command entry point, including standard input for
// commands such as `chat send --text-file -`.
func RunWithIO(args []string, getenv Environment, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		writeUsage(stderr)
		return ExitUsage
	}

	switch args[0] {
	case "help", "--help", "-h":
		return runHelp(args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "diagnostics":
		return runDiagnostics(args[1:], stdout, stderr)
	case "licenses":
		return runLicenses(args[1:], stdout, stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "destroy":
		return runDestroy(args[1:], stdin, stdout, stderr)
	case "server":
		return runServer(args[1:], stdout, stderr)
	case "settings":
		return runSettings(args[1:], stdout, stderr)
	case "chat":
		return runChat(args[1:], getenv, stdin, stdout, stderr)
	case "connector":
		return runConnector(args[1:], stdin, stdout, stderr)
	case "plugin":
		return runPlugin(args[1:], stdin, stdout, stderr)
	case "configure":
		return runPlugin(append([]string{"configure"}, args[1:]...), stdin, stdout, stderr)
	case "webui":
		clientArgs, err := webuiArguments(args[1:])
		if err != nil {
			return usageError(stderr, err.Error())
		}
		return runRegisteredClientCommand("teamup.webui", false, clientArgs, stdout, stderr)
	case "service":
		return runService(args[1:], stdin, stdout, stderr)
	case "worker":
		return runWorker(args[1:], stdin, stdout, stderr)
	case "__server-child":
		if len(args) != 1 {
			return usageError(stderr, "invalid internal server command")
		}
		if err := runtimecore.RunServerChild(); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: server child: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	case "__test":
		if getenv == nil || getenv(testCommandsEnvironment) != "1" {
			return usageError(stderr, "unknown command %q", args[0])
		}
		return runTestCommand(args[1:], stdout, stderr)
	default:
		return usageError(stderr, "unknown command %q", args[0])
	}
}

type settingsCLIJSON struct {
	Server string `json:"server"`
	*httpapi.ProjectSettingsDocument
	Error string `json:"error,omitempty"`
}

func runSettings(args []string, stdout, stderr io.Writer) int {
	jsonOutput := len(args) == 1 && args[0] == "--json"
	if len(args) > 1 || len(args) == 1 && !jsonOutput {
		return usageError(stderr, "usage: teamup settings [--json]")
	}
	ctx := context.Background()
	status, serverState, err := runtimecore.InspectPassive(ctx, "")
	if serverState == runtimecore.PassiveServerRunning {
		document, requestErr := fetchProjectSettings(ctx, status.SocketPath)
		if requestErr != nil {
			return settingsUnknown(stdout, stderr, jsonOutput, requestErr)
		}
		if jsonOutput {
			_ = json.NewEncoder(stdout).Encode(settingsCLIJSON{Server: "running", ProjectSettingsDocument: &document})
		} else {
			writeRunningSettings(stdout, document)
		}
		return ExitOK
	}
	if serverState != runtimecore.PassiveServerAbsent {
		return settingsUnknown(stdout, stderr, jsonOutput, err)
	}
	saved, readErr := runtimecore.SavedProjectSettings(ctx, "")
	if readErr != nil {
		return settingsUnknown(stdout, stderr, jsonOutput, readErr)
	}
	if jsonOutput {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"server": "not_running", "effective": nil, "saved": saved, "restart_needed": nil})
	} else if saved.RoomValues != nil {
		writeRoomValues(stdout, "Saved (no server running)", *saved.RoomValues, nil)
		writeLifecycleValues(stdout, saved)
	} else if saved.Error != nil {
		_, _ = fmt.Fprintf(stderr, "The saved settings file is invalid: %s.\n", *saved.Error)
	}
	if saved.State == "valid" || saved.State == "missing" {
		return ExitOK
	}
	return ExitFailure
}

func fetchProjectSettings(ctx context.Context, socketPath string) (httpapi.ProjectSettingsDocument, error) {
	client := newChatAPIClient(socketPath, chatIntentPassive)
	defer client.close()
	session, err := client.bootstrap(ctx, false)
	if err != nil {
		return httpapi.ProjectSettingsDocument{}, err
	}
	data, _, err := client.request(ctx, http.MethodGet, "/v1/project/settings", nil, session.Handle, nil)
	if err != nil {
		return httpapi.ProjectSettingsDocument{}, err
	}
	var document httpapi.ProjectSettingsDocument
	if json.Unmarshal(data, &document) != nil {
		return httpapi.ProjectSettingsDocument{}, errors.New("invalid settings response")
	}
	return document, nil
}

func settingsUnknown(stdout, stderr io.Writer, jsonOutput bool, err error) int {
	const message = "Can't reach the running server to read the settings in effect. Try again, or check `teamup server status`."
	if jsonOutput {
		_ = json.NewEncoder(stdout).Encode(settingsCLIJSON{Server: "unknown", Error: err.Error()})
	} else {
		_, _ = fmt.Fprintln(stderr, message)
	}
	return ExitFailure
}

func writeRunningSettings(writer io.Writer, document httpapi.ProjectSettingsDocument) {
	writeRoomValues(writer, "In effect", document.Effective.Values, document.Saved.RoomValues)
	writeLifecycleValues(writer, document.Saved)
	if document.Saved.Error != nil {
		_, _ = fmt.Fprintf(writer, "The saved settings file is invalid: %s. The server keeps running with the settings in effect. Fix the file before the next restart.\n", *document.Saved.Error)
	}
}

func writeRoomValues(writer io.Writer, label string, effective settings.RoomValues, saved *settings.RoomValues) {
	current := roomValuesMap(effective)
	var pending map[string]int64
	if saved != nil {
		pending = roomValuesMap(*saved)
	}
	keys := make([]string, 0, len(current))
	for key := range current {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		_, _ = fmt.Fprintf(writer, "%s: %s: %d", key, label, current[key])
		if pending != nil && pending[key] != current[key] {
			_, _ = fmt.Fprintf(writer, ". Saved: %d. Takes effect when the server restarts.", pending[key])
		}
		_, _ = fmt.Fprintln(writer)
	}
}

func roomValuesMap(values settings.RoomValues) map[string]int64 {
	data, _ := json.Marshal(values)
	result := map[string]int64{}
	_ = json.Unmarshal(data, &result)
	return result
}

func writeLifecycleValues(writer io.Writer, saved httpapi.SavedProjectSettings) {
	for _, item := range []struct{ key, moment string }{
		{"dormant_probe_interval_ms", "Applies to the next wait for a stopped server."},
		{"on_demand", "Applies the next time Teamup needs a server that isn't running."},
		{"agents_after_server_restart", "Applies the next time the server stops."},
	} {
		if value := saved.Lifecycle[item.key]; value != nil {
			_, _ = fmt.Fprintf(writer, "%s: Saved: %v. %s\n", item.key, value, item.moment)
		}
	}
}

func runConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return connectorUsage(stderr)
	}
	code := ExitUsage
	switch args[0] {
	case "amp":
		code = runAmpConnector(args[1:], stdin, stdout, stderr)
	case "claude":
		code = runClaudeConnector(args[1:], stdin, stdout, stderr)
	case "codex":
		code = runCodexConnector(args[1:], stdin, stdout, stderr)
	case "copilot":
		code = runCopilotConnector(args[1:], stdin, stdout, stderr)
	case "cursor":
		return runManagedACPConnector("cursor", args[1:], stdin, stdout, stderr)
	case "grok", "kimi", "qwen", "pi":
		return runManagedACPConnector(args[0], args[1:], stdin, stdout, stderr)
	case "opencode":
		code = runOpenCodeConnector(args[1:], stdin, stdout, stderr)
	default:
		return connectorUsage(stderr)
	}
	if code == ExitOK && len(args) >= 2 && args[1] == "install" && !slices.Contains(args, "--dry-run") {
		if cwd, err := os.Getwd(); err == nil {
			if selected, err := project.Discover(context.Background(), cwd); err == nil {
				if path, err := connectorManagerExecutable(selected.Root); err == nil {
					if absolute, err := filepath.Abs(path); err == nil {
						_, _ = fmt.Fprintf(stdout, "Setup files point to %s.\n", absolute)
					}
				}
			}
		}
	}
	return code
}

func runManagedACPConnector(name string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	profile, ok := managedacp.Lookup(name)
	if !ok {
		return connectorUsage(stderr)
	}
	if len(args) != 3 || args[0] != "hold" || args[1] != "--session-id" {
		return connectorUsage(stderr)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := managedacp.RunManagedHold(ctx, stdin, stdout, name, args[2]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		return commandError(stderr, "hold managed "+profile.DisplayName+" connector", err)
	}
	return ExitOK
}

func runAmpConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	const usage = "usage: teamup connector amp install|uninstall [--dry-run]"
	if len(args) >= 1 && (args[0] == "install" || args[0] == "uninstall") {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, usage)
		}
		return runAmpBootstrap(args[0] == "install", dryRun, stdout, stderr)
	}
	if len(args) != 5 || args[0] != "hold" || args[1] != "--thread-id" || args[3] != "--expected-room-id" {
		return usageError(stderr, usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := teamupamp.RunHold(ctx, stdin, stdout, args[2], args[4]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		return commandError(stderr, "hold Amp connector", err)
	}
	return ExitOK
}

func runClaudeConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) >= 1 && (args[0] == "install" || args[0] == "uninstall") {
		install := args[0] == "install"
		dryRun := false
		var compatibility *bool
		for index := 1; index < len(args); index++ {
			switch args[index] {
			case "--dry-run":
				if dryRun {
					return claudeConnectorUsage(stderr, install)
				}
				dryRun = true
			case "--compatibility-submit":
				if !install || compatibility != nil || index+1 >= len(args) {
					return claudeConnectorUsage(stderr, install)
				}
				index++
				value := args[index] == "on"
				if !value && args[index] != "off" {
					return claudeConnectorUsage(stderr, install)
				}
				compatibility = &value
			default:
				return claudeConnectorUsage(stderr, install)
			}
		}
		if install && compatibility == nil && interactiveInput(stdin) {
			var promptErr error
			compatibility, promptErr = promptClaudeCompatibility(stdin, stdout)
			if promptErr != nil {
				return commandError(stderr, "read Claude install choice", promptErr)
			}
		}
		return runClaudeAuthorization(install, dryRun, compatibility, stdout, stderr)
	}
	if len(args) >= 1 && args[0] == "status-line" && (len(args) == 1 || len(args) == 3 && args[1] == "--then") {
		inner := ""
		if len(args) == 3 {
			inner = args[2]
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		return claude.RunStatusLine(ctx, inner, stdin, stdout, stderr)
	}
	if len(args) == 1 && args[0] == "session-context" {
		_ = claude.RunSessionContext(stdin, stdout, stderr)
		return ExitOK
	}
	if len(args) == 1 && args[0] == "mcp" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := claude.RunBYOCMCP(ctx, stdin, stdout); err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run Claude BYOC connector", err)
		}
		return ExitOK
	}
	if len(args) != 7 || args[0] != "mcp" || args[1] != "--session-id" || args[3] != "--binding-id" || args[5] != "--driver-socket" {
		return usageError(stderr, "usage: teamup connector claude install|uninstall [--dry-run]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := claude.RunManagedMCP(ctx, stdin, stdout, args[2], args[4], args[6]); err != nil && !errors.Is(err, context.Canceled) {
		return commandError(stderr, "run managed Claude connector", err)
	}
	return ExitOK
}

func claudeConnectorUsage(stderr io.Writer, install bool) int {
	if install {
		return usageError(stderr, "usage: teamup connector claude install [--dry-run] [--compatibility-submit on|off]")
	}
	return usageError(stderr, "usage: teamup connector claude uninstall [--dry-run]")
}

func runCodexConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return connectorHarnessUsage(stderr, "codex")
	}
	if args[0] == "install" || args[0] == "uninstall" {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, "usage: teamup connector codex %s [--dry-run]", args[0])
		}
		return runCodexBootstrap(args[0] == "install", dryRun, stdout, stderr)
	}
	if args[0] == "mcp" {
		codexBinary := "codex"
		expectedRoomID := ""
		managed := false
		bindingID, driverSocket := "", ""
		if len(args) == 7 && args[1] == "--codex-bin" && args[3] == "--binding-id" && args[5] == "--driver-socket" {
			codexBinary = args[2]
			bindingID, driverSocket, managed = args[4], args[6], true
		} else if len(args) == 5 && args[1] == "--codex-bin" && args[3] == "--expected-room-id" {
			codexBinary = args[2]
			expectedRoomID = args[4]
		} else {
			return usageError(stderr, "usage: teamup connector codex mcp --codex-bin PATH --expected-room-id ID")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var err error
		if managed {
			err = codex.RunManagedMCP(ctx, stdin, stdout, codexBinary, bindingID, driverSocket)
		} else {
			err = codex.RunMCP(ctx, stdin, stdout, codexBinary, expectedRoomID)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run Codex connector", err)
		}
		return ExitOK
	}
	return connectorHarnessUsage(stderr, "codex")
}

func runCopilotConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return connectorHarnessUsage(stderr, "copilot")
	}
	if args[0] == "install" || args[0] == "uninstall" {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, "usage: teamup connector copilot %s [--dry-run]", args[0])
		}
		return runCopilotBootstrap(args[0] == "install", dryRun, stdout, stderr)
	}
	if args[0] == "bridge" {
		if len(args) != 1 {
			return usageError(stderr, "usage: teamup connector copilot bridge")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := copilot.RunBridge(ctx, stdin, stdout); err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run Copilot connector", err)
		}
		return ExitOK
	}
	if len(args) == 3 && args[0] == "hold" && args[1] == "--session-id" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := copilot.RunManagedHold(ctx, stdin, stdout, args[2]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
			return commandError(stderr, "hold managed Copilot connector", err)
		}
		return ExitOK
	}
	return connectorHarnessUsage(stderr, "copilot")
}

func runOpenCodeConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return connectorHarnessUsage(stderr, "opencode")
	}
	if args[0] == "install" || args[0] == "uninstall" {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, "usage: teamup connector opencode %s [--dry-run]", args[0])
		}
		return runOpenCodeBootstrap(args[0] == "install", dryRun, stdout, stderr)
	}
	if args[0] == "refresh" && len(args) == 1 {
		return runOpenCodeRefresh(stdout, stderr)
	}
	if len(args) == 5 && args[0] == "tool" && args[1] == "--session-id" && args[3] == "--method" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := teamupopencode.RunTool(ctx, stdin, stdout, args[2], args[4]); err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run OpenCode connector tool", err)
		}
		return ExitOK
	}
	if len(args) == 1 && args[0] == "bridge" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := teamupopencode.RunBridge(ctx, stdin, stdout); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
			return commandError(stderr, "run OpenCode connector bridge", err)
		}
		return ExitOK
	}
	return connectorHarnessUsage(stderr, "opencode")
}

func connectorUsage(stderr io.Writer) int {
	return usageError(stderr, "usage: teamup connector amp|claude|codex|copilot|opencode ...")
}

func connectorHarnessUsage(stderr io.Writer, name string) int {
	return usageError(stderr, "usage: teamup connector %s install|uninstall [--dry-run]", name)
}

// projectExecutable is the only executable path written into project harness
// bootstrap files. A user-level invoker is not a substitute for a selected
// project installation.
func projectExecutable(root string) (string, error) {
	path := filepath.Join(root, ".teamup", "bin", "teamup-core")
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("project Teamup executable is unavailable at %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("project Teamup executable at %s is not a regular executable", path)
	}
	return path, nil
}

func verifiedProjectExecutable(root string) (string, error) {
	path, err := projectExecutable(root)
	if err != nil {
		return "", err
	}
	if err := toolchain.VerifyCore(root, path); err != nil {
		return "", fmt.Errorf("verify project Teamup executable: %w", err)
	}
	return path, nil
}

func runClaudeAuthorization(install, dryRun bool, compatibility *bool, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	var plan claude.BootstrapPlan
	if install {
		var executable string
		executable, err = connectorManagerExecutable(selected.Root)
		if err != nil {
			return commandError(stderr, "resolve Teamup manager executable", err)
		}
		plan, err = claude.PlanBootstrapWithOptions(selected.Root, executable, selected.Binding.ProjectID, claude.BootstrapOptions{CompatibilitySubmit: compatibility})
	} else {
		plan, err = claude.PlanUnbootstrap(selected.Root)
	}
	if err != nil {
		return commandError(stderr, "prepare Claude connector", err)
	}
	verb := "install"
	if !install {
		verb = "uninstall"
	}
	changedFiles := 0
	for _, change := range plan.Changes {
		changed := !bytes.Equal(change.Before, change.After)
		if changed {
			changedFiles++
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", map[bool]string{true: "change", false: "unchanged"}[changed], change.Path)
	}
	for _, warning := range plan.Warnings {
		_, _ = fmt.Fprintf(stderr, "teamup: warning: %s\n", warning)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	if err := claude.ApplyBootstrap(plan); err != nil {
		return commandError(stderr, verb+" Claude project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Claude connector %sed for project %s (%d project file changes).\n", verb, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Claude must trust this project, the Teamup server, and its identity-check hook; review them with /mcp and /hooks in Claude.")
		if compatibility != nil && *compatibility {
			_, _ = fmt.Fprintln(stdout, "Compatibility submission is enabled only for Claude sessions launched inside tmux; success requires the exact UserPromptSubmit hook receipt.")
		}
	}
	return ExitOK
}

func runCodexBootstrap(install, dryRun bool, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	var plan codex.BootstrapPlan
	if install {
		var executable string
		executable, err = connectorManagerExecutable(selected.Root)
		if err != nil {
			return commandError(stderr, "resolve Teamup manager executable", err)
		}
		codexExecutable, lookupErr := exec.LookPath("codex")
		if lookupErr != nil {
			return commandError(stderr, "locate Codex executable", lookupErr)
		}
		codexExecutable, err = filepath.Abs(codexExecutable)
		if err != nil {
			return commandError(stderr, "resolve Codex executable", err)
		}
		plan, err = codex.PlanBootstrap(selected.Root, executable, codexExecutable, selected.Binding.ProjectID)
	} else {
		plan, err = codex.PlanUnbootstrap(selected.Root)
	}
	if err != nil {
		return commandError(stderr, "prepare Codex connector", err)
	}
	verb := "install"
	if !install {
		verb = "uninstall"
	}
	changedFiles := 0
	for _, change := range plan.Changes {
		changed := !bytes.Equal(change.Before, change.After)
		if changed {
			changedFiles++
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", map[bool]string{true: "change", false: "unchanged"}[changed], change.Path)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	if err := codex.ApplyBootstrap(plan); err != nil {
		return commandError(stderr, verb+" Codex project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Codex connector %sed for project %s (%d project file changes).\n", verb, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Codex must trust this project and the new SessionStart hook; review it with /hooks in Codex.")
	}
	return ExitOK
}

func runCopilotBootstrap(install, dryRun bool, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	var plan copilot.BootstrapPlan
	if install {
		var executable string
		executable, err = connectorManagerExecutable(selected.Root)
		if err != nil {
			return commandError(stderr, "resolve Teamup manager executable", err)
		}
		plan, err = copilot.PlanBootstrap(selected.Root, executable, selected.Binding.ProjectID)
	} else {
		plan, err = copilot.PlanUnbootstrap(selected.Root)
	}
	if err != nil {
		return commandError(stderr, "prepare Copilot connector", err)
	}
	verb := "install"
	if !install {
		verb = "uninstall"
	}
	changedFiles := 0
	for _, change := range plan.Changes {
		changed := change.Remove || !bytes.Equal(change.Before, change.After)
		if changed {
			changedFiles++
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", map[bool]string{true: "change", false: "unchanged"}[changed], change.Path)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	if err := copilot.ApplyBootstrap(selected.Root, plan); err != nil {
		return commandError(stderr, verb+" Copilot project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Copilot connector %sed for project %s (%d project file changes).\n", verb, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Copilot CLI project extensions must be enabled and trusted by the harness; launch with --experimental or use Copilot's /experimental on setting, then review the project extension before loading it.")
	}
	return ExitOK
}

func runAmpBootstrap(install, dryRun bool, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	var plan teamupamp.BootstrapPlan
	if install {
		var executable string
		executable, err = connectorManagerExecutable(selected.Root)
		if err != nil {
			return commandError(stderr, "resolve Teamup manager executable", err)
		}
		plan, err = teamupamp.PlanBootstrap(selected.Root, executable, selected.Binding.ProjectID)
	} else {
		plan, err = teamupamp.PlanUnbootstrap(selected.Root)
	}
	if err != nil {
		return commandError(stderr, "prepare Amp connector", err)
	}
	verb := "install"
	if !install {
		verb = "uninstall"
	}
	changedFiles := 0
	for _, change := range plan.Changes {
		changed := change.Remove || !bytes.Equal(change.Before, change.After)
		if changed {
			changedFiles++
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", map[bool]string{true: "change", false: "unchanged"}[changed], change.Path)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	if err = teamupamp.ApplyBootstrap(selected.Root, plan); err != nil {
		return commandError(stderr, verb+" Amp project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Amp connector %sed for project %s (%d project file changes).\n", verb, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Amp auto-discovers the Teamup project plugin; restart or reload the project plugin and review its exact root-thread tools before use.")
	}
	return ExitOK
}

// runOpenCodeRefresh re-renders an existing Teamup-owned OpenCode plugin of the current project from this build's bundle,
// keeping the file's own executable and room pin. It never writes a project that has no owned plugin. The install runs it
// from the freshly installed core so an upgrade leaves no stale plugin.
func runOpenCodeRefresh(stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	plan, ok, err := opencodebootstrap.PlanRefresh(selected.Root)
	if err != nil {
		return commandError(stderr, "prepare OpenCode plugin refresh", err)
	}
	if !ok {
		_, _ = fmt.Fprintln(stdout, "OpenCode plugin: not installed in this project; nothing to refresh.")
		return ExitOK
	}
	if bytes.Equal(plan.Changes[0].Before, plan.Changes[0].After) {
		_, _ = fmt.Fprintln(stdout, "OpenCode plugin: already current.")
		return ExitOK
	}
	if err := opencodebootstrap.ApplyBootstrap(selected.Root, plan); err != nil {
		return commandError(stderr, "refresh OpenCode plugin", err)
	}
	_, _ = fmt.Fprintln(stdout, "OpenCode plugin: refreshed to this build. Restart or reload a running project location in OpenCode.")
	return ExitOK
}

func runOpenCodeBootstrap(install, dryRun bool, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	var plan opencodebootstrap.BootstrapPlan
	if install {
		var executable string
		executable, err = connectorManagerExecutable(selected.Root)
		if err != nil {
			return commandError(stderr, "resolve Teamup manager executable", err)
		}
		plan, err = opencodebootstrap.PlanBootstrap(selected.Root, executable, selected.Binding.ProjectID)
	} else {
		plan, err = opencodebootstrap.PlanUnbootstrap(selected.Root)
	}
	if err != nil {
		return commandError(stderr, "prepare OpenCode connector", err)
	}
	verb := "install"
	if !install {
		verb = "uninstall"
	}
	changedFiles := 0
	for _, change := range plan.Changes {
		changed := change.Remove || !bytes.Equal(change.Before, change.After)
		if changed {
			changedFiles++
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", map[bool]string{true: "change", false: "unchanged"}[changed], change.Path)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	if err := opencodebootstrap.ApplyBootstrap(selected.Root, plan); err != nil {
		return commandError(stderr, verb+" OpenCode project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "OpenCode connector %sed for project %s (%d project file changes).\n", verb, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "OpenCode auto-discovers the Teamup project plugin; restart or reload an already-running project location, then review the namespaced teamup tools.")
	}
	return ExitOK
}

func runInit(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		return usageError(stderr, "usage: teamup init [path]")
	}
	path := ""
	if len(args) == 1 {
		path = args[0]
	}
	initialized, err := runtimecore.Init(context.Background(), path)
	if err != nil {
		return commandError(stderr, "initialize project", err)
	}
	_, _ = fmt.Fprintf(stdout, "Initialized project %s at %s\n", initialized.Binding.ProjectID, initialized.Root)
	return ExitOK
}

func runServer(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return usageError(stderr, "usage: teamup server status|ensure|up|down|on-demand|idle-timeout|probe-interval|agents-after-restart")
	}
	ctx := context.Background()
	switch args[0] {
	case "status":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return usageError(stderr, "usage: teamup server status [--json]")
		}
		status, err := runtimecore.GetStatus(ctx, "")
		if err != nil {
			return commandError(stderr, "server status", err)
		}
		if !writeServerStatus(stdout, stderr, status, jsonOutput) {
			return ExitFailure
		}
		return ExitOK
	case "ensure":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return usageError(stderr, "usage: teamup server ensure [--json]")
		}
		// One explicit use, so the server leaves its startup grace.
		status, err := runtimecore.EnsureUse(ctx, "")
		if errors.Is(err, runtimecore.ErrUseStatusUnavailable) {
			// The use was recorded; only the status after it is unknown.
			_, _ = fmt.Fprintf(stderr, "teamup: ensure server: %v\n", err)
		} else if err != nil {
			return commandError(stderr, "ensure server", err)
		}
		if !writeServerStatus(stdout, stderr, status, jsonOutput) {
			return ExitFailure
		}
		return ExitOK
	case "up":
		detached := len(args) == 2 && args[1] == "-d"
		if len(args) > 2 || (len(args) == 2 && !detached) {
			return usageError(stderr, "usage: teamup server up [-d]")
		}
		if !detached {
			_, _ = io.WriteString(stdout, "Starting project server in the foreground...\n")
		}
		status, err := runtimecore.Up(ctx, "", !detached)
		if err != nil {
			return commandError(stderr, "start server", err)
		}
		writeServerStatus(stdout, stderr, status, false)
		return ExitOK
	case "down":
		force := len(args) == 2 && args[1] == "--force"
		if len(args) > 2 || (len(args) == 2 && !force) {
			return usageError(stderr, "usage: teamup server down [--force]")
		}
		status, err := runtimecore.Down(ctx, "", force)
		if err != nil {
			return commandError(stderr, "stop server", err)
		}
		writeServerStatus(stdout, stderr, status, false)
		writeDownFooter(stdout, status)
		return ExitOK
	case "on-demand":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return usageError(stderr, "usage: teamup server on-demand on|off")
		}
		status, err := runtimecore.SetOnDemand(ctx, "", args[1] == "on")
		if err != nil {
			return settingSaveError(stderr, err)
		}
		_ = status
		_, _ = fmt.Fprintln(stdout, "Saved. Applies the next time Teamup needs a server that isn't running.")
		return ExitOK
	case "idle-timeout", "probe-interval":
		return runServerDurationSetting(ctx, args, stdout, stderr)
	case "agents-after-restart":
		if len(args) > 2 {
			return usageError(stderr, "usage: teamup server agents-after-restart [off|last_state|on]")
		}
		if len(args) == 1 {
			choice, err := runtimecore.AgentsAfterServerRestart(ctx, "")
			if err != nil {
				return commandError(stderr, "read server settings", err)
			}
			_, _ = fmt.Fprintf(stdout, "agents-after-restart: Saved: %s. Applies the next time the server stops.\n", choice)
			return ExitOK
		}
		choice, err := runtimecore.SetAgentsAfterServerRestart(ctx, "", args[1])
		if err != nil {
			return settingSaveError(stderr, err)
		}
		_ = choice
		_, _ = fmt.Fprintln(stdout, "Saved. Applies the next time the server stops.")
		return ExitOK
	default:
		return usageError(stderr, "unknown server command %q", args[0])
	}
}

func writeDownFooter(writer io.Writer, status runtimecore.Status) {
	if status.OnDemandUnknown {
		return
	}
	if status.OnDemand {
		_, _ = io.WriteString(writer, "On-demand is on: the next Teamup use starts it again; `teamup server on-demand off` keeps it stopped.\n")
	} else {
		_, _ = io.WriteString(writer, "On-demand is off: only `teamup server up` starts it.\n")
	}
}

// runServerDurationSetting shows or sets idle-timeout or probe-interval.
func runServerDurationSetting(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 2 {
		return usageError(stderr, "usage: teamup server %s [<duration>]", args[0])
	}
	idle := args[0] == "idle-timeout"
	if len(args) == 1 {
		if !idle {
			saved, err := runtimecore.SavedProjectSettings(ctx, "")
			if err != nil || saved.State != "valid" && saved.State != "missing" {
				if err == nil && saved.Error != nil {
					err = errors.New(*saved.Error)
				}
				if err == nil {
					err = errors.New("saved project settings are invalid")
				}
				return commandError(stderr, "read server settings", err)
			}
			value := time.Duration(saved.Lifecycle["dormant_probe_interval_ms"].(int64)) * time.Millisecond
			_, _ = fmt.Fprintf(stdout, "probe-interval: Saved: %s. Applies to the next wait for a stopped server.\n", value)
			return ExitOK
		}
		status, serverState, inspectErr := runtimecore.InspectPassive(ctx, "")
		if serverState == runtimecore.PassiveServerRunning {
			document, readErr := fetchProjectSettings(ctx, status.SocketPath)
			if readErr != nil {
				return settingsUnknown(stdout, stderr, false, readErr)
			}
			effective := time.Duration(document.Effective.Values.IdleTimeoutMS) * time.Millisecond
			_, _ = fmt.Fprintf(stdout, "idle-timeout: In effect: %s", effective)
			if document.Saved.RoomValues != nil && document.Saved.RoomValues.IdleTimeoutMS != document.Effective.Values.IdleTimeoutMS {
				_, _ = fmt.Fprintf(stdout, ". Saved: %s. Takes effect when the server restarts.", time.Duration(document.Saved.RoomValues.IdleTimeoutMS)*time.Millisecond)
			}
			_, _ = fmt.Fprintln(stdout)
			return ExitOK
		}
		if serverState != runtimecore.PassiveServerAbsent {
			return settingsUnknown(stdout, stderr, false, inspectErr)
		}
		selected, readErr := runtimecore.ProjectSettings(ctx, "")
		if readErr != nil {
			return commandError(stderr, "read server settings", readErr)
		}
		_, _ = fmt.Fprintf(stdout, "idle-timeout: Saved: %s (no server running)\n", time.Duration(selected.IdleTimeoutMS)*time.Millisecond)
		return ExitOK
	}
	value, err := time.ParseDuration(args[1])
	if err != nil {
		return usageError(stderr, "invalid duration %q", args[1])
	}
	if idle {
		_, err = runtimecore.SetIdleTimeout(ctx, "", value)
	} else {
		_, err = runtimecore.SetDormantProbeInterval(ctx, "", value)
	}
	if err != nil {
		return settingSaveError(stderr, err)
	}
	if idle {
		if _, probeErr := runtimecore.Probe(ctx, ""); probeErr == nil {
			_, _ = fmt.Fprintln(stdout, "Saved. Takes effect when the server restarts.")
		} else {
			_, _ = fmt.Fprintln(stdout, "Saved. Takes effect when the server starts.")
		}
	} else {
		_, _ = fmt.Fprintln(stdout, "Saved. Applies to the next wait for a stopped server.")
	}
	return ExitOK
}

func settingSaveError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "Couldn't save the setting: %v. Nothing was changed.\n", err)
	return ExitFailure
}

func writeServerStatus(writer, stderr io.Writer, status runtimecore.Status, jsonOutput bool) bool {
	if jsonOutput {
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		var value any = status
		if status.OnDemandUnknown {
			data, _ := json.Marshal(status)
			var document map[string]any
			_ = json.Unmarshal(data, &document)
			delete(document, "on_demand")
			value = document
		}
		if err := encoder.Encode(value); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: write server status: %v\n", err)
			return false
		}
		return true
	}
	_, _ = fmt.Fprintf(writer, "Room: %s\nState: %s\nReachable: %t\nProtocol: %s\n", status.ProjectID, status.State, status.Reachable, status.Compatibility)
	if !status.OnDemandUnknown {
		_, _ = fmt.Fprintf(writer, "On-demand: %t\n", status.OnDemand)
	}
	if status.PID != 0 {
		_, _ = fmt.Fprintf(writer, "PID: %d\nProcess start ticks: %d\nSocket: %s\n", status.PID, status.ProcessStartTicks, status.SocketPath)
		if status.ProtocolVersion != 0 {
			_, _ = fmt.Fprintf(writer, "Protocol version: %d\n", status.ProtocolVersion)
		}
		if status.LiveDataAvailable {
			_, _ = fmt.Fprintf(writer, "Manual hold: %t\n", status.ManualHold)
		} else {
			_, _ = io.WriteString(writer, "Manual hold: unknown\n")
		}
		if status.Phase != nil {
			_, _ = fmt.Fprintf(writer, "Phase: %s\n", *status.Phase)
		}
		if status.LastUseAt != nil {
			_, _ = fmt.Fprintf(writer, "Last use: %s\n", *status.LastUseAt)
		}
		if status.IdleDeadlineAt != nil {
			_, _ = fmt.Fprintf(writer, "Idle deadline: %s\n", *status.IdleDeadlineAt)
		}
		if holds := status.WorkHolds; holds != nil {
			_, _ = fmt.Fprintf(writer, "Work holds (observed %s): commands %d, controls %d, manager %d\n",
				holds.ObservedAt, holds.CommandDispatch, holds.ControlOutbox, holds.ManagerWork)
		}
	}
	if status.LifecycleWarning != "" {
		_, _ = fmt.Fprintf(stderr, "teamup: warning: %s\n", status.LifecycleWarning)
	}
	return true
}

func commandError(stderr io.Writer, operation string, err error) int {
	if errors.Is(err, runtimecore.ErrOnDemandDisabled) {
		_, _ = fmt.Fprintf(stderr, "teamup: %s: %v\n", operation, err)
		return ExitFailure
	}
	_, _ = fmt.Fprintf(stderr, "teamup: %s: %v\n", operation, err)
	return ExitFailure
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	info := buildinfo.Current()

	switch {
	case len(args) == 0:
		_, _ = fmt.Fprintf(stdout, "%s %s\n", info.Name, info.Version)
		return ExitOK
	case len(args) == 1 && args[0] == "--json":
		encoder := json.NewEncoder(stdout)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(info); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: write version output: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	default:
		return usageError(stderr, "usage: teamup version [--json]")
	}
}

func runTestCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "echo" {
		_, _ = fmt.Fprintln(stdout, args[1])
		return ExitOK
	}
	if len(args) == 2 && args[0] == "hold" && (args[1] == "on" || args[1] == "off") {
		if err := runtimecore.SetFixtureHold(context.Background(), "", args[1] == "on"); err != nil {
			return commandError(stderr, "set fixture hold", err)
		}
		_, _ = fmt.Fprintf(stdout, "Fixture hold: %s\n", args[1])
		return ExitOK
	}
	return usageError(stderr, "invalid test command")
}

func usageError(stderr io.Writer, format string, args ...any) int {
	_, _ = fmt.Fprintf(stderr, "teamup: "+format+"\n", args...)
	return ExitUsage
}
