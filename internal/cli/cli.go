// Package cli implements the dependency-free teamup command dispatcher.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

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
		if len(args) != 1 {
			return usageError(stderr, "help accepts no arguments")
		}
		writeUsage(stdout)
		return ExitOK
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "diagnostics":
		return runDiagnostics(args[1:], stdout, stderr)
	case "licenses":
		return runLicenses(args[1:], stdout, stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "server":
		return runServer(args[1:], stdout, stderr)
	case "chat":
		return runChat(args[1:], getenv, stdin, stdout, stderr)
	case "connector":
		return runConnector(args[1:], stdin, stdout, stderr)
	case "plugin":
		return runPlugin(args[1:], stdout, stderr)
	case "webui":
		if len(args) != 1 {
			return usageError(stderr, "usage: teamup webui")
		}
		return runRegisteredClientCommand("teamup.webui", false, stdout, stderr)
	case "service":
		return runService(args[1:], stdin, stdout, stderr)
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

func runConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		return connectorUsage(stderr)
	}
	switch args[0] {
	case "amp":
		return runAmpConnector(args[1:], stdin, stdout, stderr)
	case "claude":
		return runClaudeConnector(args[1:], stdin, stdout, stderr)
	case "codex":
		return runCodexConnector(args[1:], stdin, stdout, stderr)
	case "copilot":
		return runCopilotConnector(args[1:], stdin, stdout, stderr)
	case "cursor":
		return runManagedACPConnector("cursor", args[1:], stdin, stdout, stderr)
	case "grok", "kimi", "qwen", "pi":
		return runManagedACPConnector(args[0], args[1:], stdin, stdout, stderr)
	case "opencode":
		return runOpenCodeConnector(args[1:], stdin, stdout, stderr)
	default:
		return connectorUsage(stderr)
	}
}

func runManagedACPConnector(name string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	profile, ok := managedacp.Lookup(name)
	if !ok {
		return connectorUsage(stderr)
	}
	usage := "usage: teamup connector " + name + " install|uninstall [--dry-run] | hold --session-id SESSION_ID"
	if len(args) >= 1 && (args[0] == "install" || args[0] == "uninstall") {
		install := args[0] == "install"
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, usage)
		}
		cwd, err := os.Getwd()
		if err != nil {
			return commandError(stderr, "resolve current directory", err)
		}
		selected, err := project.Discover(context.Background(), cwd)
		if err != nil {
			return commandError(stderr, "discover project", err)
		}
		verb := "install"
		if !install {
			verb = "uninstall"
		}
		_, _ = fmt.Fprintf(stdout, "adapter authorization: %s %s/%s (%s)\n", verb, profile.AdapterID, profile.AdapterVersion, profile.SubjectNamespace)
		if dryRun {
			_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
			return ExitOK
		}
		authorization, err := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, httpapi.AgentAdapterPermission{
			AdapterID: profile.AdapterID, AdapterVersion: profile.AdapterVersion, SubjectNamespace: profile.SubjectNamespace,
		}, install)
		if err != nil {
			return commandError(stderr, verb+" "+profile.DisplayName+" adapter authorization", err)
		}
		_, _ = fmt.Fprintf(stdout, "%s managed connector %sed for project %s (0 harness project file changes).\n", profile.DisplayName, verb, authorization.ProjectID)
		if authorization.RestartRequired {
			_, _ = fmt.Fprintf(stdout, "The running Teamup server keeps its current adapter policy; restart it before spawning or acquiring %s workers.\n", profile.DisplayName)
		}
		return ExitOK
	}
	if len(args) != 3 || args[0] != "hold" || args[1] != "--session-id" {
		return usageError(stderr, usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := managedacp.RunManagedHold(ctx, stdin, stdout, name, args[2]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		return commandError(stderr, "hold managed "+profile.DisplayName+" connector", err)
	}
	return ExitOK
}

func runAmpConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	const usage = "usage: teamup connector amp install|uninstall [--dry-run] | hold --thread-id THREAD_ID"
	if len(args) >= 1 && (args[0] == "install" || args[0] == "uninstall") {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, usage)
		}
		return runAmpBootstrap(args[0] == "install", dryRun, stdout, stderr)
	}
	if len(args) != 3 || args[0] != "hold" || args[1] != "--thread-id" {
		return usageError(stderr, usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := teamupamp.RunHold(ctx, stdin, stdout, args[2]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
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
		return runClaudeAuthorization(install, dryRun, compatibility, stdout, stderr)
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
		return usageError(stderr, "usage: teamup connector claude install [--dry-run] [--compatibility-submit on|off] | uninstall [--dry-run] | mcp")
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
		return usageError(stderr, "usage: teamup connector codex install|uninstall [--dry-run] | mcp")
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
		managed := false
		bindingID, driverSocket := "", ""
		if len(args) == 7 && args[1] == "--codex-bin" && args[3] == "--binding-id" && args[5] == "--driver-socket" {
			codexBinary = args[2]
			bindingID, driverSocket, managed = args[4], args[6], true
		} else if len(args) == 3 && args[1] == "--codex-bin" {
			codexBinary = args[2]
		} else if len(args) != 1 {
			return usageError(stderr, "usage: teamup connector codex mcp [--codex-bin PATH]")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var err error
		if managed {
			err = codex.RunManagedMCP(ctx, stdin, stdout, codexBinary, bindingID, driverSocket)
		} else {
			err = codex.RunMCP(ctx, stdin, stdout, codexBinary)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run Codex connector", err)
		}
		return ExitOK
	}
	return usageError(stderr, "usage: teamup connector codex install|uninstall [--dry-run] | mcp")
}

func runCopilotConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return usageError(stderr, "usage: teamup connector copilot install|uninstall [--dry-run] | bridge")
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
	return usageError(stderr, "usage: teamup connector copilot install|uninstall [--dry-run] | bridge")
}

func runOpenCodeConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return usageError(stderr, "usage: teamup connector opencode install|uninstall [--dry-run] | bridge")
	}
	if args[0] == "install" || args[0] == "uninstall" {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, "usage: teamup connector opencode %s [--dry-run]", args[0])
		}
		return runOpenCodeBootstrap(args[0] == "install", dryRun, stdout, stderr)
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
	return usageError(stderr, "usage: teamup connector opencode install|uninstall [--dry-run] | bridge")
}

func connectorUsage(stderr io.Writer) int {
	return usageError(stderr, "usage: teamup connector amp|claude|codex|copilot|cursor|grok|kimi|opencode|qwen|pi ...")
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
		executable, executableErr := os.Executable()
		if executableErr != nil {
			return commandError(stderr, "resolve Teamup executable", executableErr)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		executable, err = filepath.Abs(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		plan, err = claude.PlanBootstrapWithOptions(selected.Root, executable, claude.BootstrapOptions{CompatibilitySubmit: compatibility})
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
	_, _ = fmt.Fprintf(stdout, "adapter authorization: %s %s/%s (%s)\n", verb, claude.AdapterID, claude.AdapterVersion, claude.SubjectNamespace)
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	permission := httpapi.AgentAdapterPermission{
		AdapterID: claude.AdapterID, AdapterVersion: claude.AdapterVersion, SubjectNamespace: claude.SubjectNamespace,
	}
	authorization, err := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, install)
	if err != nil {
		return commandError(stderr, verb+" Claude adapter authorization", err)
	}
	if err := claude.ApplyBootstrap(plan); err != nil {
		if authorization.Changed {
			_, rollbackErr := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, !install)
			err = errors.Join(err, rollbackErr)
		}
		return commandError(stderr, verb+" Claude project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Claude connector %sed for project %s (%d project file changes).\n", verb, authorization.ProjectID, changedFiles)
	if authorization.RestartRequired {
		_, _ = fmt.Fprintln(stdout, "The running Teamup server keeps its current adapter policy; restart it before attaching, spawning, or acquiring Claude workers.")
	}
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
		executable, executableErr := os.Executable()
		if executableErr != nil {
			return commandError(stderr, "resolve Teamup executable", executableErr)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		codexExecutable, lookupErr := exec.LookPath("codex")
		if lookupErr != nil {
			return commandError(stderr, "locate Codex executable", lookupErr)
		}
		codexExecutable, err = filepath.Abs(codexExecutable)
		if err != nil {
			return commandError(stderr, "resolve Codex executable", err)
		}
		plan, err = codex.PlanBootstrap(selected.Root, executable, codexExecutable)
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
	_, _ = fmt.Fprintf(stdout, "adapter authorization: %s %s/%s (%s)\n", verb, codex.AdapterID, codex.AdapterVersion, codex.SubjectNamespace)
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	permission := httpapi.AgentAdapterPermission{
		AdapterID: codex.AdapterID, AdapterVersion: codex.AdapterVersion, SubjectNamespace: codex.SubjectNamespace,
	}
	authorization, err := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, install)
	if err != nil {
		return commandError(stderr, verb+" Codex adapter authorization", err)
	}
	if err := codex.ApplyBootstrap(plan); err != nil {
		if authorization.Changed {
			_, rollbackErr := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, !install)
			err = errors.Join(err, rollbackErr)
		}
		return commandError(stderr, verb+" Codex project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Codex connector %sed for project %s (%d project file changes).\n", verb, authorization.ProjectID, changedFiles)
	if authorization.RestartRequired {
		_, _ = fmt.Fprintln(stdout, "The running Teamup server keeps its current adapter policy; restart it before attaching Codex.")
	}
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
		executable, executableErr := os.Executable()
		if executableErr != nil {
			return commandError(stderr, "resolve Teamup executable", executableErr)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		executable, err = filepath.Abs(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		plan, err = copilot.PlanBootstrap(selected.Root, executable)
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
	_, _ = fmt.Fprintf(stdout, "adapter authorization: %s %s/%s (%s)\n", verb, copilot.AdapterID, copilot.AdapterVersion, copilot.SubjectNamespace)
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	permission := httpapi.AgentAdapterPermission{
		AdapterID: copilot.AdapterID, AdapterVersion: copilot.AdapterVersion, SubjectNamespace: copilot.SubjectNamespace,
	}
	authorization, err := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, install)
	if err != nil {
		return commandError(stderr, verb+" Copilot adapter authorization", err)
	}
	if err := copilot.ApplyBootstrap(selected.Root, plan); err != nil {
		if authorization.Changed {
			_, rollbackErr := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, !install)
			err = errors.Join(err, rollbackErr)
		}
		return commandError(stderr, verb+" Copilot project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Copilot connector %sed for project %s (%d project file changes).\n", verb, authorization.ProjectID, changedFiles)
	if authorization.RestartRequired {
		_, _ = fmt.Fprintln(stdout, "The running Teamup server keeps its current adapter policy; restart it before attaching Copilot.")
	}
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
		executable, executableErr := os.Executable()
		if executableErr != nil {
			return commandError(stderr, "resolve Teamup executable", executableErr)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err == nil {
			executable, err = filepath.Abs(executable)
		}
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		plan, err = teamupamp.PlanBootstrap(selected.Root, executable)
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
	_, _ = fmt.Fprintf(stdout, "adapter authorization: %s %s/%s (%s)\n", verb, teamupamp.AdapterID, teamupamp.AdapterVersion, teamupamp.SubjectNamespace)
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	permission := httpapi.AgentAdapterPermission{AdapterID: teamupamp.AdapterID, AdapterVersion: teamupamp.AdapterVersion, SubjectNamespace: teamupamp.SubjectNamespace}
	authorization, err := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, install)
	if err != nil {
		return commandError(stderr, verb+" Amp adapter authorization", err)
	}
	if err = teamupamp.ApplyBootstrap(selected.Root, plan); err != nil {
		if authorization.Changed {
			_, rollbackErr := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, !install)
			err = errors.Join(err, rollbackErr)
		}
		return commandError(stderr, verb+" Amp project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Amp connector %sed for project %s (%d project file changes).\n", verb, authorization.ProjectID, changedFiles)
	if authorization.RestartRequired {
		_, _ = fmt.Fprintln(stdout, "The running Teamup server keeps its current adapter policy; restart it before attaching Amp.")
	}
	if install {
		_, _ = fmt.Fprintln(stdout, "Amp auto-discovers the Teamup project plugin; restart or reload the project plugin and review its exact root-thread tools before use.")
	}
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
	var plan teamupopencode.BootstrapPlan
	if install {
		executable, executableErr := os.Executable()
		if executableErr != nil {
			return commandError(stderr, "resolve Teamup executable", executableErr)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		executable, err = filepath.Abs(executable)
		if err != nil {
			return commandError(stderr, "resolve Teamup executable", err)
		}
		plan, err = teamupopencode.PlanBootstrap(selected.Root, executable)
	} else {
		plan, err = teamupopencode.PlanUnbootstrap(selected.Root)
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
	_, _ = fmt.Fprintf(stdout, "adapter authorization: %s %s/%s (%s)\n", verb, teamupopencode.AdapterID, teamupopencode.AdapterVersion, teamupopencode.SubjectNamespace)
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	permission := httpapi.AgentAdapterPermission{
		AdapterID: teamupopencode.AdapterID, AdapterVersion: teamupopencode.AdapterVersion,
		SubjectNamespace: teamupopencode.SubjectNamespace,
	}
	authorization, err := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, install)
	if err != nil {
		return commandError(stderr, verb+" OpenCode adapter authorization", err)
	}
	if err := teamupopencode.ApplyBootstrap(selected.Root, plan); err != nil {
		if authorization.Changed {
			_, rollbackErr := runtimecore.ConfigureAgentAdapter(context.Background(), selected.Root, permission, !install)
			err = errors.Join(err, rollbackErr)
		}
		return commandError(stderr, verb+" OpenCode project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "OpenCode connector %sed for project %s (%d project file changes).\n", verb, authorization.ProjectID, changedFiles)
	if authorization.RestartRequired {
		_, _ = fmt.Fprintln(stdout, "The running Teamup server keeps its current adapter policy; restart it before attaching OpenCode.")
	}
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
		return usageError(stderr, "usage: teamup server status|ensure|up|down|on-demand")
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
		status, err := runtimecore.Ensure(ctx, "")
		if err != nil {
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
		return ExitOK
	case "on-demand":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return usageError(stderr, "usage: teamup server on-demand on|off")
		}
		status, err := runtimecore.SetOnDemand(ctx, "", args[1] == "on")
		if err != nil {
			return commandError(stderr, "set on-demand preference", err)
		}
		_, _ = fmt.Fprintf(stdout, "On-demand activation: %s (project %s)\n", args[1], status.ProjectID)
		return ExitOK
	default:
		return usageError(stderr, "unknown server command %q", args[0])
	}
}

func writeServerStatus(writer, stderr io.Writer, status runtimecore.Status, jsonOutput bool) bool {
	if jsonOutput {
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(status); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup: write server status: %v\n", err)
			return false
		}
		return true
	}
	_, _ = fmt.Fprintf(writer, "Project: %s\nState: %s\nOn-demand: %t\n", status.ProjectID, status.State, status.OnDemand)
	if status.PID != 0 {
		_, _ = fmt.Fprintf(writer, "PID: %d\nSocket: %s\nManual hold: %t\n", status.PID, status.SocketPath, status.ManualHold)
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
	if len(args) == 2 && args[0] == "presence" && (args[1] == "on" || args[1] == "off") {
		if err := runtimecore.SetFixturePresence(context.Background(), "", args[1] == "on"); err != nil {
			return commandError(stderr, "set fixture presence", err)
		}
		_, _ = fmt.Fprintf(stdout, "Fixture presence: %s\n", args[1])
		return ExitOK
	}
	return usageError(stderr, "invalid test command")
}

func usageError(stderr io.Writer, format string, args ...any) int {
	_, _ = fmt.Fprintf(stderr, "teamup: "+format+"\n", args...)
	return ExitUsage
}

func writeUsage(w io.Writer) {
	_, _ = io.WriteString(w, `Usage:
  teamup init [path]
  teamup server status [--json]
  teamup server ensure [--json]
  teamup server up [-d]
  teamup server down [--force]
  teamup server on-demand on|off
  teamup chat members|channels|snapshot|history|inbox|show|acknowledge|send|deliveries|delivery|redeliver|watch
  teamup connector codex install|uninstall [--dry-run]
  teamup connector codex mcp
  teamup connector claude install [--dry-run] [--compatibility-submit on|off]
  teamup connector claude uninstall [--dry-run]
  teamup connector copilot install|uninstall [--dry-run]
  teamup connector copilot bridge
  teamup connector amp|cursor|grok|kimi|qwen|pi install|uninstall [--dry-run]
  teamup plugin register <manifest-path> [--replace] [--json]
  teamup plugin unregister <plugin-id> [--json]
  teamup plugin list [--json]
  teamup plugin enable <plugin-id> [--startup manual|with-project] [--config PATH] [--json]
  teamup plugin disable <plugin-id> [--json]
  teamup plugin status [plugin-id] [--json]
  teamup plugin run|stop|restart <plugin-id> [--json]
  teamup webui
  teamup service operations <service> [--json]
  teamup service invoke <service> <operation-id> [--input JSON] [--idempotency-key KEY] [--correlation-id ID] [--yes] [--json]
  teamup version [--json]
  teamup diagnostics [--json]
  teamup licenses
  teamup help
`)
}
