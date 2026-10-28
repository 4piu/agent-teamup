package main

import (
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
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/manager"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, os.Getwd, runService))
}

type environment func(string) string
type workingDirectory func() (string, error)
type serviceRunner func(context.Context) error
type codexAttachLoader func(string, string) (codex.AttachDescriptor, error)
type processExec func(string, []string, []string) error
type changeDirectory func(string) error

type durableReports struct{ state *store.Store }

func (reports durableReports) ListPendingReports(ctx context.Context, limit int) ([]service.PendingReport, error) {
	tuples, err := reports.state.PendingReports(ctx, limit)
	if err != nil {
		return nil, err
	}
	result := make([]service.PendingReport, 0, len(tuples))
	for _, tuple := range tuples {
		result = append(result, pendingReport(tuple))
	}
	return result, nil
}

func (reports durableReports) OrdinaryReport(ctx context.Context, commandID string) (service.PendingReport, bool, error) {
	tuple, found, err := reports.state.OrdinaryReport(ctx, commandID)
	if err != nil || !found {
		return service.PendingReport{}, found, err
	}
	return pendingReport(tuple), true, nil
}

func (reports durableReports) MarkReportSettled(ctx context.Context, key, application string) error {
	return reports.state.AcknowledgeReport(ctx, key, application)
}

func (reports durableReports) RecordReport(ctx context.Context, item service.PendingReport) (service.PendingReport, error) {
	body := store.ReportBody{Terminal: item.Outcome.Terminal, Code: item.Outcome.Code, Summary: item.Outcome.Summary, Evidence: item.Evidence}
	if item.Outcome.Result != nil {
		encoded, err := json.Marshal(item.Outcome.Result)
		if err != nil {
			return service.PendingReport{}, err
		}
		body.Result = encoded
	}
	tuple, err := reports.state.RecordReport(ctx, item.CommandID, item.EffectEpoch, item.Kind, body)
	if err != nil {
		return service.PendingReport{}, err
	}
	return pendingReport(tuple), nil
}

// pendingReport maps a durable tuple's immutable body to the loop's report.
func pendingReport(tuple store.OperationReport) service.PendingReport {
	outcome := service.Outcome{Terminal: tuple.Body.Terminal, Code: tuple.Body.Code, Summary: tuple.Body.Summary}
	if tuple.Body.Result != nil {
		outcome.Result = tuple.Body.Result
	}
	return service.PendingReport{CommandID: tuple.CommandID, Key: tuple.Key, Kind: tuple.Kind, EffectEpoch: tuple.EffectEpoch,
		Outcome: outcome, Evidence: tuple.Body.Evidence}
}

func (reports durableReports) ListPendingReservationReports(ctx context.Context, limit int) ([]service.PendingReport, error) {
	reservations, err := reports.state.ListPendingReservationReports(ctx, limit)
	if err != nil {
		return nil, err
	}
	result := make([]service.PendingReport, 0, len(reservations))
	for _, r := range reservations {
		terminal := "failed"
		if r.State == "launch_unresolved" {
			terminal = "outcome_unknown"
		}
		pending := service.PendingReport{CommandID: r.CommandID, EffectEpoch: r.CoreAuthorityEpoch, Outcome: service.Outcome{
			Terminal: terminal, Code: r.TerminalCode, Summary: r.TerminalSummary,
		}}
		if terminal == "outcome_unknown" {
			// The original command's evidence: the reservation facts that made
			// its launch uncertain.
			pending.Evidence, _ = json.Marshal(map[string]any{"source": "reservation", "state": r.State, "binding_id": r.BindingID,
				"process_recorded": r.ProcessEvidence != nil})
		}
		result = append(result, pending)
	}
	return result, nil
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv environment, getwd workingDirectory, runService serviceRunner) int {
	if len(args) == 0 {
		if runService == nil {
			_, _ = io.WriteString(stderr, "teamup-session-manager: service stopped\n")
			return 1
		}
		if err := runService(ctx); err != nil {
			_, _ = fmt.Fprintf(stderr, "teamup-session-manager: service stopped: %v\n", err)
			return 1
		}
		return 0
	}
	if args[0] == "codex" {
		return runCodexAttach(args[1:], stderr, loadCodexAttachDescriptor, os.Chdir, syscall.Exec)
	}
	if args[0] == "proxy-claude" {
		return runClaudeProxy(ctx, args[1:], stdin, stdout, stderr, getenv, getwd)
	}
	if args[0] != "proxy" {
		_, _ = io.WriteString(stderr, "teamup-session-manager: unsupported mode\n")
		return 2
	}
	if len(args) != 7 || args[1] != "--teamup-bin" || args[3] != "--codex-bin" || args[5] != "--driver-socket" {
		_, _ = io.WriteString(stderr, "teamup-session-manager: invalid proxy launch\n")
		return 2
	}
	if getenv == nil || getwd == nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: proxy environment is unavailable\n")
		return 1
	}
	directory, err := getwd()
	if err != nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: proxy working directory is unavailable\n")
		return 1
	}
	for _, value := range []string{args[2], args[4], args[6], directory} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value {
			_, _ = io.WriteString(stderr, "teamup-session-manager: proxy paths are invalid\n")
			return 1
		}
	}
	bindingID := getenv(codexproxy.BindingEnvironment)
	options := codexproxy.Options{
		ConnectorExecutable: args[2],
		ConnectorArgs: []string{
			"connector", "codex", "mcp", "--codex-bin", args[4],
			"--binding-id", bindingID, "--driver-socket", args[6],
		},
		Directory:      directory,
		Environment:    os.Environ(),
		BindingID:      bindingID,
		EvidenceSocket: getenv(codexproxy.LifecycleEnvironment),
	}
	if err = codexproxy.Run(ctx, stdin, stdout, options); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			_, _ = fmt.Fprintln(stderr, "teamup-session-manager: connector proxy stopped")
		}
		return 1
	}
	return 0
}

func loadCodexAttachDescriptor(configPath, bindingID string) (codex.AttachDescriptor, error) {
	active, err := config.ActiveDirectory(configPath)
	if err != nil {
		return codex.AttachDescriptor{}, err
	}
	registry, err := codex.NewAttachRegistry(config.StateFile(active))
	if err != nil {
		return codex.AttachDescriptor{}, err
	}
	return registry.Load(bindingID)
}

func runCodexAttach(args []string, stderr io.Writer, load codexAttachLoader, chdir changeDirectory, execute processExec) int {
	if len(args) != 5 || args[0] != "attach" || args[1] != "--config" || args[3] != "--binding" ||
		args[2] == "" || args[4] == "" {
		_, _ = io.WriteString(stderr, "teamup-session-manager: usage: codex attach --config PATH --binding BINDING_ID\n")
		return 2
	}
	if load == nil || chdir == nil || execute == nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: Codex attach support is unavailable\n")
		return 1
	}
	descriptor, err := load(args[2], args[4])
	if err != nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: the requested Codex binding is not attachable\n")
		return 1
	}
	if err = chdir(descriptor.Workspace); err != nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: the Codex binding workspace is unavailable\n")
		return 1
	}
	if err = execute(descriptor.CodexBinary, []string{
		descriptor.CodexBinary, "--remote", "unix://" + descriptor.SocketPath,
	}, os.Environ()); err != nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: Codex could not attach to the managed binding\n")
		return 1
	}
	return 0
}

func runClaudeProxy(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv environment, getwd workingDirectory) int {
	if len(args) != 6 || args[0] != "--teamup-bin" || args[2] != "--session-id" || args[4] != "--driver-socket" {
		_, _ = io.WriteString(stderr, "teamup-session-manager: invalid Claude proxy launch\n")
		return 2
	}
	if getenv == nil || getwd == nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: Claude proxy environment is unavailable\n")
		return 1
	}
	directory, err := getwd()
	if err != nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: Claude proxy working directory is unavailable\n")
		return 1
	}
	for _, value := range []string{args[1], args[5], directory} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value {
			_, _ = io.WriteString(stderr, "teamup-session-manager: Claude proxy paths are invalid\n")
			return 1
		}
	}
	bindingID := getenv(codexproxy.BindingEnvironment)
	options := codexproxy.Options{
		ConnectorExecutable: args[1],
		ConnectorArgs: []string{
			"connector", "claude", "mcp", "--session-id", args[3],
			"--binding-id", bindingID, "--driver-socket", args[5],
		},
		Directory: directory, Environment: os.Environ(), BindingID: bindingID,
		EvidenceSocket: getenv(codexproxy.LifecycleEnvironment),
	}
	if err = codexproxy.Run(ctx, stdin, stdout, options); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			_, _ = fmt.Fprintln(stderr, "teamup-session-manager: Claude connector proxy stopped")
		}
		return 1
	}
	return 0
}

func runService(ctx context.Context) error {
	bootstrap, err := teamup.ReadBootstrap()
	if err != nil {
		return err
	}
	document, err := serviceDocument(bootstrap)
	if err != nil {
		return err
	}
	active, err := config.ActiveDirectory(bootstrap.DataPath)
	if err != nil {
		return err
	}
	stateFile := config.StateFile(active)
	if err = ensureStateDirectory(stateFile); err != nil {
		return err
	}
	state, err := store.Open(ctx, stateFile, bootstrap.ProjectID)
	if err != nil {
		return err
	}
	defer state.Close()
	retention, err := document.TurnLogRetention()
	if err != nil {
		return err
	}
	state.SetTurnLogRetention(retention)
	executable, err := os.Executable()
	if err != nil {
		return errors.New("resolve session manager executable")
	}
	runtime, err := manager.NewLocalCodexRuntime(executable, nil, stateFile)
	if err != nil {
		return err
	}
	claudeRuntime, err := manager.NewLocalClaudeManagerRuntime(executable, nil)
	if err != nil {
		return err
	}
	runtime.SetTurnRecorder(state)
	claudeRuntime.SetTurnRecorder(state)
	copilotRuntime := manager.NewLocalCopilotRuntime(nil)
	openCodeRuntime := manager.NewLocalOpenCodeRuntime(nil)
	native, err := manager.NewAllHarnessManager(state, document, runtime, claudeRuntime, copilotRuntime, openCodeRuntime)
	if err != nil {
		return err
	}
	claudeRuntime.SetTurnSettler(native.SettleClaudeSession)
	client, err := teamup.NewClient(bootstrap)
	if err != nil {
		return err
	}
	defer client.Close()
	native.SetPauseFenceClient(client)
	native.SetControlOwnerClient(client)
	native.SetServiceContextClient(client)
	native.SetControlCoreClient(client)
	native.SetMessageLimit(bootstrap.MaxMessageBytes)
	native.SetMemberDirectory(client)
	// Archive/delete routes run only where an owner-approved probe verified
	// their proof on the installed harness version (P3b B4). The versions are
	// read once here, bounded, so admission never runs a subprocess.
	installed := installedHarnessVersions(ctx)
	state.SetDispositionSupport(func(adapterID, conversation string) bool {
		return manager.VerifiedDisposition(adapterID, conversation, func(adapter string) string { return installed[adapter] })
	})
	native.SetReportSender(client)
	// The harnesses' own histories: read for the conversation operations, and
	// used by the restart to settle open turn records by their native key.
	historyReaders := native.HistoryReaders(manager.HistoryLocations{ClaudeConfigDir: claudeConfigDir, CopilotHome: copilotHome})
	native.UseHistoryReaders(historyReaders)
	if err = native.ReconcileRestart(ctx); err != nil {
		return err
	}
	if err = native.InitializeServiceContext(ctx); err != nil {
		return err
	}
	// The room addresses a config.changed to this service when its templates or
	// plugin settings change; the watcher applies it, and a Create waits for it.
	go func() {
		if watchErr := native.WatchConfig(ctx, client); watchErr != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "teamup-session-manager: configuration watching stopped: %v\n", watchErr)
		}
	}()
	baselines, err := processfacts.ModelFreeBaselines()
	if err != nil {
		return fmt.Errorf("load process baselines: %w", err)
	}
	processInterval, argvPreview, cwdPreview := document.ProcessObservationSettings()
	processes := manager.NewProcessService(state, document.Workspace, baselines, processInterval, argvPreview, cwdPreview)
	processes.SetHelperExecutables(manager.HelperExecutables(document))
	pauseCtx, stopPause := context.WithCancel(ctx)
	pauseDone := make(chan struct{})
	go func() {
		defer close(pauseDone)
		native.RunPauseReconciler(pauseCtx)
	}()
	recoveryCtx, stopRecovery := context.WithCancel(ctx)
	recoveryDone := make(chan struct{})
	go func() {
		defer close(recoveryDone)
		native.RunRecoveryReconciler(recoveryCtx)
	}()
	removalCtx, stopRemoval := context.WithCancel(ctx)
	removalDone := make(chan struct{})
	go func() {
		defer close(removalDone)
		native.RunRemovalReconciler(removalCtx)
	}()
	reconcileCtx, stopReconcile := context.WithCancel(ctx)
	reconcileDone := make(chan struct{})
	go func() {
		defer close(reconcileDone)
		native.RunReconciler(reconcileCtx)
	}()
	directCtx, stopDirect := context.WithCancel(ctx)
	directDone := make(chan struct{})
	go func() {
		defer close(directDone)
		native.RunDirectDispatcher(directCtx)
	}()
	processCtx, stopProcesses := context.WithCancel(ctx)
	processDone := make(chan struct{})
	go func() { defer close(processDone); processes.Run(processCtx, processInterval) }()
	handler := manager.Handler{Queries: state, Mutator: native, Conversations: native.NewConversationService(historyReaders), Messages: native, Processes: processes}
	runErr := service.Run(ctx, client, handler, durableReports{state: state}, service.Options{
		HeartbeatInterval: time.Duration(bootstrap.HeartbeatIntervalMS) * time.Millisecond,
		OnStopping: func() {
			stopPause()
			stopRecovery()
			stopRemoval()
			stopReconcile()
			stopDirect()
			stopProcesses()
		},
	})
	stopPause()
	stopRecovery()
	stopRemoval()
	stopReconcile()
	stopDirect()
	stopProcesses()
	<-directDone
	<-pauseDone
	<-recoveryDone
	<-removalDone
	<-reconcileDone
	<-processDone
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	closeErr := native.CloseOwned(shutdownCtx)
	cancel()
	return errors.Join(runErr, closeErr)
}

func ensureStateDirectory(statePath string) error {
	parent := filepath.Dir(statePath)
	if _, err := os.Lstat(parent); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Mkdir(parent, 0o700); err != nil {
		return errors.New("create private session manager state directory")
	}
	return nil
}

// installedHarnessVersions reads `<binary> --version` of each route's
// harness on PATH, each bounded by manager.HarnessVersion; an unreadable or
// slow harness is simply unverified.
func installedHarnessVersions(ctx context.Context) map[string]string {
	versions := map[string]string{}
	for adapterID, binary := range map[string]string{config.CodexAdapterID: "codex", config.OpenCodeAdapterID: "opencode"} {
		path, err := exec.LookPath(binary)
		if err != nil {
			continue
		}
		if version, err := manager.HarnessVersion(ctx, path); err == nil {
			versions[adapterID] = version
		}
	}
	return versions
}

// claudeConfigDir is the directory the manager launches Claude with: its
// CLAUDE_CONFIG_DIR, else ~/.claude.
func claudeConfigDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// copilotHome is the directory Copilot keeps its sessions in under the
// manager's environment: its COPILOT_HOME, else ~/.copilot.
func copilotHome() string {
	if dir := os.Getenv("COPILOT_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".copilot")
}

// serviceDocument is the service's configuration: the active directory's
// workspace and state location, plus the sections the room handed over in the
// bootstrap. The old session-manager.json is not read.
func serviceDocument(bootstrap teamup.Bootstrap) (config.Document, error) {
	base, err := config.Base(bootstrap.DataPath)
	if err != nil {
		return config.Document{}, err
	}
	if bootstrap.Config == nil {
		return base, nil
	}
	return base.WithSections(bootstrap.Config.Sections["templates"], bootstrap.Config.Sections["plugin"])
}
