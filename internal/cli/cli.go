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
	"regexp"
	"slices"
	"syscall"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/cli/commandset"
	teamupantigravity "github.com/4piu/agent-teamup/internal/connectors/antigravity"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/opencodebootstrap"
	"github.com/google/uuid"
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
// commands such as `send --text-file -`.
func RunWithIO(args []string, getenv Environment, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWithContext(context.Background(), args, getenv, stdin, stdout, stderr)
}

// RunLauncherOperator runs an operator command with the launcher's journal
// handoff at its normal room connection point.
func RunLauncherOperator(root, core string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx := context.WithValue(runtimecore.WithLauncherCore(context.Background(), core), launcherProjectContext{}, root)
	return runWithContext(ctx, args, os.Getenv, stdin, stdout, stderr)
}

func runWithContext(ctx context.Context, args []string, getenv Environment, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		writeUsage(stderr)
		return ExitUsage
	}

	switch args[0] {
	case "help", "--help", "-h":
		return runHelp(args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "check":
		return runDiagnostics(args[1:], stdout, stderr)
	case "backup":
		return runBackup(ctx, args[1:], getenv, stdout, stderr)
	case "licenses":
		return runLicenses(args[1:], stdout, stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "delete":
		return runDestroy(args[1:], stdin, stdout, stderr)
	case "start", "stop", "status":
		return runServer(ctx, args, stdout, stderr)
	case "server":
		if len(args) > 1 && args[1] == "ensure" {
			return runServer(ctx, args[1:], stdout, stderr)
		}
		name := args[0]
		if len(args) > 1 {
			name += " " + args[1]
		}
		return unknownCommand(stderr, name)
	case "config":
		return runConfig(ctx, args[1:], stdout, stderr)
	case "inbox", "send", "history", "channels", "show", "seen", "members", "presence", "watch", "snapshot", "attachments", "remove-attachment", "delete-channel", "dismiss":
		return runChat(ctx, args, stdin, stdout, stderr)
	case "connector":
		return runConnector(args[1:], stdin, stdout, stderr)
	case "plugin":
		return runPlugin(ctx, args[1:], stdin, stdout, stderr)
	case "open":
		clientArgs, err := webuiArguments(args[1:])
		if err != nil {
			return usageError(stderr, err.Error())
		}
		return runRegisteredClientCommand(ctx, "teamup.webui", false, clientArgs, stdout, stderr)
	case "service":
		return runService(ctx, args[1:], stdin, stdout, stderr)
	case "agent":
		return runWorker(ctx, args[1:], stdin, stdout, stderr)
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
		return unknownCommand(stderr, args[0])
	}
}

func unknownCommand(stderr io.Writer, name string) int {
	_, _ = fmt.Fprintln(stderr, commandset.Unknown(name))
	return ExitUsage
}

func runConnector(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return connectorUsage(stderr)
	}
	root, managed, err := ManagedConnectorProject(append([]string{"connector"}, args...))
	if err == nil && managed {
		var selected project.Project
		selected, err = project.Discover(context.Background(), root)
		root = selected.Root
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUnavailable
	}
	if managed {
		args = []string{args[0], "mcp", "--managed"}
	}
	code := ExitUsage
	switch args[0] {
	case "claude":
		code = runClaudeConnector(args[1:], root, stdin, stdout, stderr)
	case "codex":
		code = runCodexConnector(args[1:], root, stdin, stdout, stderr)
	case "copilot":
		code = runCopilotConnector(args[1:], root, stdin, stdout, stderr)
	case "opencode":
		code = runOpenCodeConnector(args[1:], root, stdin, stdout, stderr)
	case "antigravity":
		code = runAntigravityConnector(args[1:], root, stdin, stdout, stderr)
	default:
		return connectorUsage(stderr)
	}
	if code == ExitOK && len(args) >= 2 && args[1] == "install" && !slices.Contains(args, "--dry-run") {
		if cwd, err := os.Getwd(); err == nil {
			if selected, err := project.Discover(context.Background(), cwd); err == nil {
				if path, err := connectorManagerExecutable(selected.Root); err == nil {
					if !filepath.IsAbs(path) {
						_, _ = fmt.Fprintln(stdout, "Setup files point to teamup on PATH.")
					} else {
						_, _ = fmt.Fprintf(stdout, "Setup files point to %s.\n", path)
					}
				}
			}
		}
	}
	return code
}

func runClaudeConnector(args []string, projectRoot string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) >= 1 && (args[0] == "install" || args[0] == "uninstall") {
		install := args[0] == "install"
		dryRun := false
		for index := 1; index < len(args); index++ {
			switch args[index] {
			case "--dry-run":
				if dryRun {
					return claudeConnectorUsage(stderr, install)
				}
				dryRun = true
			default:
				return claudeConnectorUsage(stderr, install)
			}
		}
		return runClaudeAuthorization(install, dryRun, stdout, stderr)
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
	if len(args) != 2 || args[0] != "mcp" || args[1] != "--managed" {
		return usageError(stderr, "usage: teamup connector claude install|uninstall [--dry-run]")
	}
	launch, err := managedlink.FromEnvironment(os.Getenv, "claude-code-session-v1", func(s string) bool { id, e := uuid.Parse(s); return e == nil && id.String() == s })
	if err == nil && launch == nil {
		err = errors.New("Managed start is missing TEAMUP_MANAGED_LINK.")
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := claude.RunManagedMCP(ctx, stdin, stdout, *launch, projectRoot); err != nil && !errors.Is(err, context.Canceled) {
		return commandError(stderr, "run managed Claude connector", err)
	}
	return ExitOK
}

func claudeConnectorUsage(stderr io.Writer, install bool) int {
	if install {
		return usageError(stderr, "usage: teamup connector claude install [--dry-run]")
	}
	return usageError(stderr, "usage: teamup connector claude uninstall [--dry-run]")
}

func runCodexConnector(args []string, projectRoot string, stdin io.Reader, stdout, stderr io.Writer) int {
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
		if len(args) == 2 && args[1] == "--managed" {
			managed = true
		} else if len(args) == 5 && args[1] == "--codex-bin" && args[3] == "--expected-room-id" {
			codexBinary = args[2]
			expectedRoomID = args[4]
			if err := codex.CheckProgram(codexBinary); err != nil {
				fmt.Fprintf(stderr, "connector codex mcp: %s\n", err)
				return ExitUsage
			}
		} else {
			return usageError(stderr, "usage: teamup connector codex mcp --codex-bin PATH --expected-room-id ID")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var err error
		if managed {
			var launch *managedlink.Launch
			launch, err = managedlink.FromEnvironment(os.Getenv, "codex", func(s string) bool { id, e := uuid.Parse(s); return e == nil && id.String() == s })
			if err == nil && launch == nil {
				err = errors.New("Managed Codex needs the agent manager's launch environment.")
			}
			if err == nil {
				err = codex.RunManagedMCP(ctx, stdin, stdout, *launch, projectRoot)
			}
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

func runCopilotConnector(args []string, projectRoot string, stdin io.Reader, stdout, stderr io.Writer) int {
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
	if len(args) == 2 && args[0] == "mcp" && args[1] == "--managed" {
		launch, err := managedlink.FromEnvironment(os.Getenv, "copilot", func(s string) bool {
			return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(s)
		})
		token := os.Getenv("TEAMUP_MANAGED_HTTP_TOKEN")
		if err != nil || launch == nil || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(token) {
			return usageError(stderr, "Managed Copilot needs the agent manager's launch environment.")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := copilot.RunManagedMCP(ctx, stdout, *launch, token, projectRoot); err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run Copilot connector", err)
		}
		return ExitOK
	}

	return connectorHarnessUsage(stderr, "copilot")
}

// runAntigravityConnector serves the managed route  and the
// person-run one : install|uninstall, mcp and hook.
func runAntigravityConnector(args []string, projectRoot string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) >= 1 && (args[0] == "install" || args[0] == "uninstall") {
		dryRun := len(args) == 2 && args[1] == "--dry-run"
		if len(args) > 2 || len(args) == 2 && !dryRun {
			return usageError(stderr, "usage: teamup connector antigravity %s [--dry-run]", args[0])
		}
		return runAntigravitySetup(args[0] == "install", dryRun, stdout, stderr)
	}
	if len(args) == 1 && args[0] == "mcp" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := teamupantigravity.RunBYOCMCP(ctx, stdin, stdout); err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run Antigravity connector", err)
		}
		return ExitOK
	}
	if len(args) == 1 && args[0] == "hook" {
		// A hook never fails the app: it prints one answer and exits 0.
		teamupantigravity.RunHook(stdin, stdout, teamupantigravity.DefaultHookDeps(func(cwd string) (string, error) {
			selected, err := project.Discover(context.Background(), cwd)
			if err != nil {
				return "", err
			}
			return selected.Binding.ProjectID, nil
		}))
		return ExitOK
	}
	if len(args) != 2 || args[0] != "mcp" || args[1] != "--managed" {
		return connectorUsage(stderr)
	}
	launch, err := managedlink.FromEnvironment(os.Getenv, teamupantigravity.SubjectNamespace, teamupantigravity.ValidSession)
	if err != nil || launch == nil {
		return usageError(stderr, teamupantigravity.EnvironmentText)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := teamupantigravity.RunManagedMCP(ctx, stdin, stdout, *launch, projectRoot); err != nil && !errors.Is(err, context.Canceled) {
		return commandError(stderr, "run managed Antigravity connector", err)
	}
	return ExitOK
}

// runAntigravitySetup writes or removes the project's Antigravity entries and
// the user's permission rule.
func runAntigravitySetup(install, dryRun bool, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return commandError(stderr, "resolve home directory", err)
	}
	var plan teamupantigravity.SetupPlan
	if install {
		var executable string
		executable, err = connectorManagerExecutable(selected.Root)
		if err != nil {
			return commandError(stderr, "resolve Teamup manager executable", err)
		}
		plan, err = teamupantigravity.PlanInstall(selected.Root, home, executable, selected.Binding.ProjectID)
	} else {
		plan, err = teamupantigravity.PlanUninstall(selected.Root, home)
	}
	verb, past := "install", "installed"
	if !install {
		verb, past = "uninstall", "removed"
	}
	var invalidProgram *teamupantigravity.InvalidHookProgramError
	if errors.As(err, &invalidProgram) {
		fmt.Fprintf(stderr, "connector antigravity install: %s\n", invalidProgram)
		return ExitUsage
	}
	if err != nil {
		return commandError(stderr, "prepare Antigravity connector", err)
	}
	changedFiles := 0
	for _, change := range plan.Changes {
		changed := !bytes.Equal(change.Before, change.After) || change.Delete
		if changed {
			changedFiles++
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", map[bool]string{true: "change", false: "unchanged"}[changed], change.Path)
	}
	for _, note := range plan.Notes {
		_, _ = fmt.Fprintln(stdout, note)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no files were changed.")
		return ExitOK
	}
	if err := teamupantigravity.ApplySetup(plan); err != nil {
		return commandError(stderr, verb+" Antigravity project integration", err)
	}
	_, _ = fmt.Fprintf(stdout, "Antigravity connection %s for project %s (%d project file changes).\n", past, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Antigravity loads Teamup's server and hooks from this project's .agents folder; restart any Antigravity session already running here.")
		_, _ = fmt.Fprintln(stdout, "At its next start here Antigravity asks \"Do you trust the contents of this project?\"; choose \"Yes, I trust this folder\", or Teamup's server and hooks don't load.")
	}
	return ExitOK
}

func runOpenCodeConnector(args []string, projectRoot string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "mcp" && args[1] == "--managed" {
		launch, err := managedlink.FromEnvironment(os.Getenv, "opencode", func(s string) bool { return regexp.MustCompile(`^ses_[A-Za-z0-9]{16,128}$`).MatchString(s) })
		if err == nil && launch == nil {
			err = errors.New("Managed OpenCode needs the agent manager's launch environment.")
		}
		if err == nil {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err = teamupopencode.RunManagedMCP(ctx, stdin, stdout, *launch, projectRoot)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return commandError(stderr, "run managed OpenCode connector", err)
		}
		return ExitOK
	}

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
	return usageError(stderr, "usage: teamup connector claude|codex|copilot|opencode|antigravity ...")
}

func connectorHarnessUsage(stderr io.Writer, name string) int {
	return usageError(stderr, "usage: teamup connector %s install|uninstall [--dry-run]", name)
}

// projectExecutable is the only executable path written into project harness
// bootstrap files. A user-level invoker is not a substitute for a selected
// project installation.
func projectExecutable(root string) (string, error) {
	path := filepath.Join(root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("project Teamup executable is unavailable at %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("project Teamup executable at %s is not a regular executable", path)
	}
	return path, nil
}

func runClaudeAuthorization(install, dryRun bool, stdout, stderr io.Writer) int {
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
		plan, err = claude.PlanBootstrap(selected.Root, executable, selected.Binding.ProjectID)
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
	past := "installed"
	if verb == "uninstall" {
		past = "removed"
	}
	_, _ = fmt.Fprintf(stdout, "Claude connection %s for project %s (%d project file changes).\n", past, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Claude must trust this project, the Teamup server, and its identity-check hook; review them with /mcp and /hooks in Claude.")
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
		if err := codex.CheckProgram(codexExecutable); err != nil {
			fmt.Fprintf(stderr, "connector codex install: %s\n", err)
			return ExitUsage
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
	past := "installed"
	if verb == "uninstall" {
		past = "removed"
	}
	_, _ = fmt.Fprintf(stdout, "Codex connection %s for project %s (%d project file changes).\n", past, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Codex must trust this project and Teamup's hooks (SessionStart, PermissionRequest, PostToolUse, Stop); review them with /hooks in Codex.")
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
	past := "installed"
	if verb == "uninstall" {
		past = "removed"
	}
	_, _ = fmt.Fprintf(stdout, "Copilot connection %s for project %s (%d project file changes).\n", past, selected.Binding.ProjectID, changedFiles)
	if install {
		_, _ = fmt.Fprintln(stdout, "Copilot CLI project extensions must be enabled and trusted by the harness; launch with --experimental or use Copilot's /experimental on setting, then review the project extension before loading it.")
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
	past := "installed"
	if verb == "uninstall" {
		past = "removed"
	}
	_, _ = fmt.Fprintf(stdout, "OpenCode connection %s for project %s (%d project file changes).\n", past, selected.Binding.ProjectID, changedFiles)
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

func runServer(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	switch args[0] {
	case "status":
		jsonOutput := len(args) == 2 && args[1] == "--json"
		if len(args) > 2 || len(args) == 2 && !jsonOutput {
			return usageError(stderr, "usage: teamup status [--json]")
		}
		status, err := runtimecore.GetStatus(ctx, "")
		if err != nil {
			return commandError(stderr, "room status", err)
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
		if err := applyLauncherTurnOns(ctx, status.SocketPath); err != nil {
			return commandError(stderr, "apply pending plugin turn-ons", err)
		}
		status.RunningVersion = ""
		if !writeServerStatus(stdout, stderr, status, jsonOutput) {
			return ExitFailure
		}
		return ExitOK
	case "start":
		foreground := len(args) == 2 && args[1] == "--foreground"
		if len(args) > 2 || (len(args) == 2 && !foreground) {
			return usageError(stderr, "usage: teamup start [--foreground]")
		}
		if foreground {
			_, _ = io.WriteString(stdout, "Starting project server in the foreground...\n")
		}
		status, err := runtimecore.UpWithReady(ctx, "", foreground, func(root string, ready runtimecore.Status) error {
			if err := applyLauncherTurnOns(ctx, ready.SocketPath); err != nil {
				return err
			}
			if ready.JobBound {
				_, _ = fmt.Fprintln(stdout, RoomJobNotice)
			}
			_, _ = fmt.Fprintln(stdout, RoomRunningLine(ctx, root))
			return nil
		})
		if err != nil {
			return commandError(stderr, "start server", err)
		}
		if foreground && status.State != "running" {
			writeServerStatus(stdout, stderr, status, false)
		} else if status.LifecycleWarning != "" {
			_, _ = fmt.Fprintf(stderr, "teamup: warning: %s\n", status.LifecycleWarning)
		}
		return ExitOK
	case "stop":
		force := len(args) == 2 && args[1] == "--force"
		if len(args) > 2 || (len(args) == 2 && !force) {
			return usageError(stderr, "usage: teamup stop [--force]")
		}
		status, err := runtimecore.Down(ctx, "", force)
		if err != nil {
			return commandError(stderr, "stop server", err)
		}
		writeServerStatus(stdout, stderr, status, false)
		writeDownFooter(stdout, status)
		return ExitOK
	default:
		return unknownCommand(stderr, args[0])
	}
}

func writeDownFooter(writer io.Writer, status runtimecore.Status) {
	if status.OnDemandUnknown {
		return
	}
	if status.OnDemand {
		_, _ = io.WriteString(writer, "On-demand is on: the next Teamup use starts it again; `teamup config set on_demand false` keeps it stopped.\n")
	} else {
		_, _ = io.WriteString(writer, "On-demand is off: only `teamup start` starts it.\n")
	}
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
			_, _ = fmt.Fprintf(stderr, "teamup: write room status: %v\n", err)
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

	}
	if status.LifecycleWarning != "" {
		_, _ = fmt.Fprintf(stderr, "teamup: warning: %s\n", status.LifecycleWarning)
	}
	return true
}

func commandError(stderr io.Writer, operation string, err error) int {
	if writePendingTurnOnFileError(stderr, err) {
		return ExitFailure
	}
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
