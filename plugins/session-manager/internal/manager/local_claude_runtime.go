package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudedriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// LocalClaudeRuntime owns only local executable resolution and construction of
// the pinned stream-JSON process. Adapter routing and the private Teamup
// delivery driver are added in later slices; this type is not yet advertised.
type LocalClaudeRuntime struct {
	managerExecutable string
	environment       []string
	closeGrace        time.Duration
	recorder          turnlog.Recorder
	settle            func(bindingID, nativeSessionID string)
}

// SetTurnSettler asks for a worker's other open turn records to be settled against its transcript each time a native turn's
// end is recorded.
func (runtime *LocalClaudeRuntime) SetTurnSettler(settle func(bindingID, nativeSessionID string)) {
	runtime.settle = settle
}

// recorderFor is the turn recorder one worker's driver writes to.
func (runtime *LocalClaudeRuntime) recorderFor(bindingID, nativeSessionID string) turnlog.Recorder {
	if runtime.recorder == nil || runtime.settle == nil {
		return runtime.recorder
	}
	return settlingRecorder{Recorder: runtime.recorder, settle: runtime.settle, bindingID: bindingID, nativeSessionID: nativeSessionID}
}

// SetTurnRecorder makes every control plane this runtime opens write one turn
// record per native submission.
func (runtime *LocalClaudeRuntime) SetTurnRecorder(recorder turnlog.Recorder) {
	runtime.recorder = recorder
}

func NewLocalClaudeRuntime(environment []string) *LocalClaudeRuntime {
	if environment == nil {
		environment = os.Environ()
	}
	return &LocalClaudeRuntime{environment: append([]string(nil), environment...), closeGrace: 2 * time.Second}
}

func NewLocalClaudeManagerRuntime(managerExecutable string, environment []string) (*LocalClaudeRuntime, error) {
	resolved, err := resolveExecutable(managerExecutable, "")
	if err != nil {
		return nil, errors.New("resolve session manager executable")
	}
	runtime := NewLocalClaudeRuntime(environment)
	runtime.managerExecutable = resolved
	return runtime, nil
}

func (runtime *LocalClaudeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	if profile.Adapter != config.ClaudeAdapterID {
		return config.Profile{}, errors.New("Claude profile is required")
	}
	var err error
	profile.ClaudeBinary, err = resolveExecutable(profile.ClaudeBinary, "claude")
	if err != nil {
		return config.Profile{}, errors.New("resolve Claude executable")
	}
	profile.TeamupBinary, err = resolveTeamupExecutable(profile.TeamupBinary, profile.Workspace)
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	return profile, nil
}

func (runtime *LocalClaudeRuntime) LaunchNew(ctx context.Context, authority RegisteredBinding, profile config.Profile, sessionID, mcpConfig string) (ClaudeController, error) {
	if err := authority.validate(runtime); err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	controller, err := runtime.launchManaged(ctx, profile, sessionID, false, mcpConfig, authority.bindingID)
	if controller == nil {
		return nil, err
	}
	return controller, err
}

func (runtime *LocalClaudeRuntime) LaunchResume(ctx context.Context, authority RegisteredBinding, profile config.Profile, sessionID, mcpConfig string) (ClaudeController, error) {
	if err := authority.validate(runtime); err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	controller, err := runtime.launchManaged(ctx, profile, sessionID, true, mcpConfig, authority.bindingID)
	if controller == nil {
		return nil, err
	}
	return controller, err
}

func (runtime *LocalClaudeRuntime) launch(ctx context.Context, profile config.Profile, sessionID string, resume bool, mcpConfig string) (*claude.Controller, error) {
	return runtime.launchManaged(ctx, profile, sessionID, resume, mcpConfig, "")
}

func (runtime *LocalClaudeRuntime) launchManaged(ctx context.Context, profile config.Profile, sessionID string, resume bool, mcpConfig, bindingID string) (*claude.Controller, error) {
	if profile.ClaudeBinary == "" {
		return nil, nativeprocess.WrapLaunchError(errors.New("prepared Claude executable is required"), false, nativeprocess.Identity{})
	}
	arguments, err := claudeArguments(profile, sessionID, resume, mcpConfig)
	if err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	return claude.Launch(ctx, claude.LaunchOptions{
		Executable: profile.ClaudeBinary, Args: arguments, Directory: profile.Workspace,
		Environment: runtime.launchEnvironment(bindingID), ExpectedSessionID: sessionID,
		CloseGrace: runtime.closeGrace,
	})
}

func (runtime *LocalClaudeRuntime) launchEnvironment(bindingID string) []string {
	return bindingEnvironment(runtime.environment, bindingID)
}

func (runtime *LocalClaudeRuntime) ProxyConfig(profile config.Profile, bindingID, sessionID, lifecycleSocket, driverSocket string) (string, error) {
	if runtime.managerExecutable == "" {
		return "", errors.New("session manager executable is required")
	}
	return ClaudeProxyConfig(runtime.managerExecutable, profile.TeamupBinary, profile.Workspace, bindingID, sessionID, lifecycleSocket, driverSocket)
}

func (runtime *LocalClaudeRuntime) OpenControl(bindingID, sessionID string) (ClaudeControlPlane, error) {
	directory, err := os.MkdirTemp("", "tu-sm-claude.")
	if err != nil {
		return nil, errors.New("create private Claude control directory")
	}
	cleanupDirectory := func() { _ = os.Remove(directory) }
	if err = os.Chmod(directory, 0o700); err != nil {
		cleanupDirectory()
		return nil, errors.New("protect Claude control directory")
	}
	lifecycle, err := codexproxy.ListenLifecycle(directory, bindingID)
	if err != nil {
		cleanupDirectory()
		return nil, err
	}
	deferred := newDeferredClaudeController(sessionID)
	driver, err := claudedriver.New(bindingID, sessionID, deferred)
	if err != nil {
		_ = lifecycle.Close()
		cleanupDirectory()
		return nil, err
	}
	controlContext, cancel := context.WithCancel(context.Background())
	driver.SetRecorder(runtime.recorderFor(bindingID, sessionID), controlContext)
	server, err := claudedriver.Listen(controlContext, directory, driver)
	if err != nil {
		cancel()
		_ = lifecycle.Close()
		cleanupDirectory()
		return nil, err
	}
	return &localClaudeControl{
		directory: directory, lifecycle: lifecycle, driver: server,
		deferred: deferred, cancel: cancel,
	}, nil
}

type localClaudeControl struct {
	directory string
	lifecycle *codexproxy.LifecycleListener
	driver    *claudedriver.Server
	deferred  *deferredClaudeController
	cancel    context.CancelFunc
	closeMu   sync.Mutex
	closeOnce sync.Once
}

func (control *localClaudeControl) Lifecycle() ProxyLifecycle { return control.lifecycle }

// Deliver runs one delivery request through the control plane's driver.
func (control *localClaudeControl) Deliver(ctx context.Context, request claudedriver.Request) claudedriver.Response {
	return control.driver.Execute(ctx, request)
}
func (control *localClaudeControl) DriverPath() string { return control.driver.Path() }
func (control *localClaudeControl) SetManagedContext(managed teamup.ManagedContext) error {
	return control.driver.SetManagedContext(managed)
}
func (control *localClaudeControl) Bind(controller ClaudeController) error {
	return control.deferred.Bind(controller)
}
func (control *localClaudeControl) Close() error {
	control.closeMu.Lock()
	defer control.closeMu.Unlock()
	control.closeOnce.Do(func() {
		control.deferred.Close()
		control.cancel()
	})
	// Endpoint shutdown is idempotent. Retry unfinished directory cleanup;
	// an earlier filesystem error is not evidence that it still fails now.
	closeErr := errors.Join(control.driver.Close(), control.lifecycle.Close())
	if err := os.Remove(control.directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		closeErr = errors.Join(closeErr, err)
	}
	return closeErr
}

type deferredClaudeController struct {
	sessionID string
	ready     chan struct{}
	mu        sync.Mutex
	control   ClaudeController
	closed    bool
	bound     bool
}

func newDeferredClaudeController(sessionID string) *deferredClaudeController {
	return &deferredClaudeController{sessionID: sessionID, ready: make(chan struct{})}
}

func (deferred *deferredClaudeController) Bind(controller ClaudeController) error {
	if controller == nil || controller.SessionID() != deferred.sessionID {
		return errors.New("exact Claude controller identity is required")
	}
	deferred.mu.Lock()
	defer deferred.mu.Unlock()
	if deferred.closed || deferred.bound {
		return errors.New("Claude control plane is no longer bindable")
	}
	deferred.control = controller
	deferred.bound = true
	close(deferred.ready)
	return nil
}

func (deferred *deferredClaudeController) Close() {
	deferred.mu.Lock()
	defer deferred.mu.Unlock()
	if deferred.closed {
		return
	}
	deferred.closed = true
	if !deferred.bound {
		close(deferred.ready)
	}
}

func (deferred *deferredClaudeController) waitBound(ctx context.Context) (ClaudeController, error) {
	select {
	case <-deferred.ready:
	case <-ctx.Done():
		return nil, &claude.ControllerError{Kind: claude.ErrorTimeout, Operation: "driver-bind", Message: ctx.Err().Error(), Cause: ctx.Err()}
	}
	deferred.mu.Lock()
	controller, closed := deferred.control, deferred.closed
	deferred.mu.Unlock()
	if closed || controller == nil {
		return nil, &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "driver-bind", Message: "controller is unavailable"}
	}
	return controller, nil
}

// WaitStarted and WaitResult follow one submitted command; they wait for the
// bound controller like Submit does.
func (deferred *deferredClaudeController) WaitStarted(ctx context.Context, commandID string) (claude.Receipt, error) {
	controller, err := deferred.waitBound(ctx)
	if err != nil {
		return claude.Receipt{}, err
	}
	starter, ok := controller.(interface {
		WaitStarted(context.Context, string) (claude.Receipt, error)
	})
	if !ok {
		return claude.Receipt{}, errors.New("controller cannot report a command start")
	}
	return starter.WaitStarted(ctx, commandID)
}

func (deferred *deferredClaudeController) WaitResult(ctx context.Context, commandID string) (claude.Result, error) {
	controller, err := deferred.waitBound(ctx)
	if err != nil {
		return claude.Result{}, err
	}
	return controller.WaitResult(ctx, commandID)
}

func (deferred *deferredClaudeController) Submit(ctx context.Context, commandID, text string) (claude.Receipt, error) {
	select {
	case <-deferred.ready:
	case <-ctx.Done():
		return claude.Receipt{}, &claude.ControllerError{Kind: claude.ErrorTimeout, Operation: "driver-bind", Message: ctx.Err().Error(), DefiniteNoEffect: true, Cause: ctx.Err()}
	}
	deferred.mu.Lock()
	controller, closed := deferred.control, deferred.closed
	deferred.mu.Unlock()
	if closed || controller == nil {
		return claude.Receipt{}, &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "driver-bind", Message: "controller is unavailable", DefiniteNoEffect: true}
	}
	return controller.Submit(ctx, commandID, text)
}

// Activity is unknown until the exact controller is bound and after the
// control plane closes; it never waits for binding.
func (deferred *deferredClaudeController) Activity() string {
	deferred.mu.Lock()
	controller, closed := deferred.control, deferred.closed
	deferred.mu.Unlock()
	if closed || controller == nil {
		return claude.ActivityUnknown
	}
	return controller.Activity()
}

// Runtime is empty until the exact controller is bound and after the
// control plane closes; it never waits for binding.
func (deferred *deferredClaudeController) Runtime() claude.Runtime {
	deferred.mu.Lock()
	controller, closed := deferred.control, deferred.closed
	deferred.mu.Unlock()
	if closed || controller == nil {
		return claude.Runtime{}
	}
	return controller.Runtime()
}

var _ ClaudeRuntime = (*LocalClaudeRuntime)(nil)
var _ ClaudeControlPlane = (*localClaudeControl)(nil)
var _ claudedriver.Controller = (*deferredClaudeController)(nil)

// Only deterministic saved-settings checks produce this error. Launch proof
// remains separate: classification also requires proof that exec never started.
type claudeSettingsRefusal struct{ summary string }

func (e *claudeSettingsRefusal) Error() string { return e.summary }

func claudeArguments(profile config.Profile, sessionID string, resume bool, mcpConfig string) ([]string, error) {
	if profile.Adapter != config.ClaudeAdapterID {
		return nil, errors.New("complete Claude profile is required")
	}
	if profile.Model == "" && profile.ReasoningEffort != "" {
		return nil, &claudeSettingsRefusal{summary: "This worker's saved Claude settings can't be used: an effort level needs a model. Change its model, then try again."}
	}
	// Match the existing configuration text bound; the native app continues to
	// decide which named effort levels it supports.
	if len(profile.ReasoningEffort) > config.MaximumTextBytes || profile.ReasoningEffort != strings.TrimSpace(profile.ReasoningEffort) || strings.IndexByte(profile.ReasoningEffort, 0) >= 0 {
		return nil, &claudeSettingsRefusal{summary: "This worker's saved Claude settings can't be used: that effort level isn't valid. Change it, then try again."}
	}
	if profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		return nil, errors.New("Claude managed v1 requires the disclosed full-access profile")
	}
	if sessionID == "" || len(mcpConfig) == 0 || len(mcpConfig) > 64<<10 || !json.Valid([]byte(mcpConfig)) {
		return nil, errors.New("exact session identity and bounded MCP configuration are required")
	}
	arguments := []string{
		"--print", "--verbose",
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--replay-user-messages",
		"--permission-mode", "bypassPermissions", "--allow-dangerously-skip-permissions",
		"--setting-sources", "", "--strict-mcp-config", "--mcp-config", mcpConfig,
		"--allowedTools", "mcp__teamup__attach",
		// Questions go to the user as Teamup messages; the native ask tool
		// would wait on a terminal nobody watches.
		"--disallowedTools", "AskUserQuestion",
		"--no-chrome",
	}
	if profile.Model != "" {
		arguments = append(arguments, "--model", profile.Model)
	}
	if profile.ReasoningEffort != "" {
		arguments = append(arguments, "--effort", profile.ReasoningEffort)
	}
	systemPrompt := askUserInstruction
	if profile.BaseInstructions != "" {
		systemPrompt += "\n\n" + profile.BaseInstructions
	}
	arguments = append(arguments, "--append-system-prompt", systemPrompt)
	if resume {
		arguments = append(arguments, "--resume", sessionID)
	} else {
		arguments = append(arguments, "--session-id", sessionID)
	}
	return arguments, nil
}
