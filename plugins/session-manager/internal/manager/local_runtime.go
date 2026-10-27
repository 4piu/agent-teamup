package manager

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexdriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/google/uuid"
)

// LocalCodexRuntime launches the pinned local harness without a shell. The
// request-local lifecycle endpoint is added in the same runtime so no project
// configuration is rewritten per worker.
type LocalCodexRuntime struct {
	managerExecutable string
	environment       []string
	closeGrace        time.Duration
	connectTimeout    time.Duration
	launchStdio       func(context.Context, codex.LaunchOptions) (*codex.Controller, error)
	launchUnix        func(context.Context, codex.LaunchOptions) (*codex.Controller, error)
	attachRegistry    *codex.AttachRegistry
	recorder          turnlog.Recorder
}

// SetTurnRecorder makes every control plane this runtime opens write one turn
// record per native submission.
func (runtime *LocalCodexRuntime) SetTurnRecorder(recorder turnlog.Recorder) {
	runtime.recorder = recorder
}

func NewLocalCodexRuntime(managerExecutable string, environment []string, statePaths ...string) (*LocalCodexRuntime, error) {
	if len(statePaths) > 1 {
		return nil, errors.New("at most one manager state path is allowed")
	}
	resolved, err := resolveExecutable(managerExecutable, "")
	if err != nil {
		return nil, errors.New("resolve session manager executable")
	}
	if environment == nil {
		environment = os.Environ()
	}
	result := &LocalCodexRuntime{
		managerExecutable: resolved, environment: append([]string(nil), environment...),
		closeGrace: 2 * time.Second, connectTimeout: 2 * time.Second,
		launchStdio: codex.Launch, launchUnix: codex.LaunchUnix,
	}
	if len(statePaths) == 1 {
		result.attachRegistry, err = codex.NewAttachRegistry(statePaths[0])
		if err != nil {
			return nil, errors.New("configure Codex attach registry")
		}
	}
	return result, nil
}

func (runtime *LocalCodexRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	var err error
	profile.CodexBinary, err = resolveExecutable(profile.CodexBinary, "codex")
	if err != nil {
		return config.Profile{}, errors.New("resolve Codex executable")
	}
	profile.TeamupBinary, err = resolveTeamupExecutable(profile.TeamupBinary, profile.Workspace)
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	if profile.Workspace != "" {
		if err := prepareCodexManagedHook(profile.Workspace); err != nil {
			return config.Profile{}, err
		}
	}
	return profile, nil
}

func (runtime *LocalCodexRuntime) PrepareContext(ctx context.Context, profile config.Profile) (config.Profile, error) {
	prepared, err := runtime.Prepare(profile)
	if err != nil {
		return config.Profile{}, err
	}
	if version, versionErr := observedHarnessVersion(ctx, prepared.CodexBinary); versionErr == nil {
		prepared.SupportedVersion = version
	}
	return prepared, nil
}

func (runtime *LocalCodexRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CodexController, error) {
	if err := authority.validate(runtime); err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	return runtime.launchManaged(ctx, profile, authority.bindingID)
}

func (runtime *LocalCodexRuntime) LaunchProbe(ctx context.Context, profile config.Profile) (CodexCatalogProbe, error) {
	controller, err := runtime.launch(ctx, profile)
	if controller == nil {
		return nil, err
	}
	return &codexCatalogProbe{controller}, err
}

// NativeStore names the Codex store this runtime launches against: its
// CODEX_HOME, or the default under HOME. Empty when neither is absolute.
func (runtime *LocalCodexRuntime) NativeStore() string {
	home, codexHome := "", ""
	for _, entry := range runtime.environment {
		if value, ok := strings.CutPrefix(entry, "CODEX_HOME="); ok {
			codexHome = value
		}
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	if codexHome == "" && home != "" {
		codexHome = filepath.Join(home, ".codex")
	}
	if !filepath.IsAbs(codexHome) {
		return ""
	}
	return filepath.Clean(codexHome)
}

// LaunchInspection launches a read-only Codex connection against an exact
// captured store for the P3b reconciler. Its caller records the attempt and
// holds before calling.
func (runtime *LocalCodexRuntime) LaunchInspection(ctx context.Context, profile config.Profile, nativeStore string) (CodexInspection, error) {
	if !filepath.IsAbs(nativeStore) {
		return nil, nativeprocess.WrapLaunchError(errors.New("an exact native store is required"), false, nativeprocess.Identity{})
	}
	scoped := *runtime
	scoped.environment = append(append([]string(nil), runtime.environment...), "CODEX_HOME="+nativeStore)
	controller, err := scoped.launch(ctx, profile)
	if controller == nil {
		return nil, err
	}
	return &codexInspection{controller}, err
}

type codexInspection struct{ CodexController }

func (inspection *codexInspection) ProcessID() int {
	return inspection.CodexController.(interface{ ProcessID() int }).ProcessID()
}

func (runtime *LocalCodexRuntime) launch(ctx context.Context, profile config.Profile) (CodexController, error) {
	return runtime.launchManaged(ctx, profile, "")
}

func (runtime *LocalCodexRuntime) launchManaged(ctx context.Context, profile config.Profile, bindingID string) (CodexController, error) {
	if !filepath.IsAbs(profile.CodexBinary) || filepath.Clean(profile.CodexBinary) != profile.CodexBinary {
		return nil, nativeprocess.WrapLaunchError(errors.New("prepared Codex executable is required"), false, nativeprocess.Identity{})
	}
	options := codex.LaunchOptions{
		Executable:      profile.CodexBinary,
		Args:            []string{"app-server"},
		Directory:       profile.Workspace,
		Environment:     runtime.launchEnvironment(bindingID),
		ExpectedVersion: profile.SupportedVersion,
		ConnectTimeout:  runtime.connectTimeout,
		CloseGrace:      runtime.closeGrace,
	}
	var controller *codex.Controller
	var err error
	if profile.AllowExternalClients {
		controller, err = runtime.launchUnix(ctx, options)
	} else {
		controller, err = runtime.launchStdio(ctx, options)
	}
	if controller == nil {
		return nil, err
	}
	return controller, err
}

func (runtime *LocalCodexRuntime) launchEnvironment(bindingID string) []string {
	return bindingEnvironment(runtime.environment, bindingID)
}

func (runtime *LocalCodexRuntime) PublishAttach(profile config.Profile, bindingID string, controller CodexController) error {
	if !profile.AllowExternalClients {
		return nil
	}
	if runtime.attachRegistry == nil {
		return errors.New("Codex attach registry is unavailable")
	}
	attachable, ok := controller.(interface{ UnixSocketPath() string })
	if !ok || attachable.UnixSocketPath() == "" {
		return errors.New("Codex controller has no private attach endpoint")
	}
	_, err := runtime.attachRegistry.Publish(
		bindingID, attachable.UnixSocketPath(), profile.CodexBinary,
		profile.SupportedVersion, profile.Workspace, controller.Done(),
	)
	return err
}

func (runtime *LocalCodexRuntime) ProxyConfig(profile config.Profile, bindingID, lifecycleSocket, driverSocket string) (map[string]any, error) {
	return CodexProxyConfig(runtime.managerExecutable, profile.TeamupBinary, profile.CodexBinary, profile.Workspace, bindingID, lifecycleSocket, driverSocket)
}

func (runtime *LocalCodexRuntime) OpenControl(bindingID string) (CodexControlPlane, error) {
	directory, err := os.MkdirTemp("", "tu-sm-codex.")
	if err != nil {
		return nil, errors.New("create private Codex control directory")
	}
	cleanupDirectory := func() { _ = os.Remove(directory) }
	if err = os.Chmod(directory, 0o700); err != nil {
		cleanupDirectory()
		return nil, errors.New("protect Codex control directory")
	}
	lifecycle, err := codexproxy.ListenLifecycle(directory, bindingID)
	if err != nil {
		cleanupDirectory()
		return nil, err
	}
	deferred := newDeferredCodexController()
	driver, err := codexdriver.New(bindingID, deferred)
	if err != nil {
		_ = lifecycle.Close()
		cleanupDirectory()
		return nil, err
	}
	controlContext, cancel := context.WithCancel(context.Background())
	driver.SetRecorder(runtime.recorder, controlContext)
	server, err := codexdriver.Listen(controlContext, directory, driver)
	if err != nil {
		cancel()
		_ = lifecycle.Close()
		cleanupDirectory()
		return nil, err
	}
	return &localCodexControl{
		directory: directory, lifecycle: lifecycle, driver: server,
		deferred: deferred, cancel: cancel,
	}, nil
}

type localCodexControl struct {
	directory string
	lifecycle *codexproxy.LifecycleListener
	driver    *codexdriver.Server
	deferred  *deferredCodexController
	cancel    context.CancelFunc
	closeMu   sync.Mutex
	closeOnce sync.Once
}

func (control *localCodexControl) Lifecycle() ProxyLifecycle { return control.lifecycle }

// Deliver runs one delivery request through the control plane's driver.
func (control *localCodexControl) Deliver(ctx context.Context, request codexdriver.Request) codexdriver.Response {
	return control.driver.ExecuteDirect(ctx, request)
}
func (control *localCodexControl) DriverPath() string { return control.driver.Path() }
func (control *localCodexControl) SetManagedContext(managed teamup.ManagedContext) error {
	return control.driver.SetManagedContext(managed)
}
func (control *localCodexControl) Bind(controller CodexController, threadID string) error {
	return control.deferred.Bind(controller, threadID)
}
func (control *localCodexControl) Close() error {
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

type deferredCodexController struct {
	ready chan struct{}
	mu    sync.Mutex

	control  CodexController
	threadID string
	closed   bool
	bound    bool
}

func newDeferredCodexController() *deferredCodexController {
	return &deferredCodexController{ready: make(chan struct{})}
}

func (deferred *deferredCodexController) Bind(controller CodexController, threadID string) error {
	if controller == nil || !canonicalNativeID(threadID) {
		return errors.New("exact Codex controller identity is required")
	}
	deferred.mu.Lock()
	defer deferred.mu.Unlock()
	if deferred.closed || deferred.bound {
		return errors.New("Codex control plane is no longer bindable")
	}
	deferred.control, deferred.threadID, deferred.bound = controller, threadID, true
	close(deferred.ready)
	return nil
}

func (deferred *deferredCodexController) Close() {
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

func (deferred *deferredCodexController) controller(ctx context.Context, threadID, operation string) (CodexController, error) {
	select {
	case <-deferred.ready:
	case <-ctx.Done():
		return nil, &codex.ControllerError{Kind: codex.ErrorTimeout, Method: operation, Message: ctx.Err().Error(), DefiniteNoEffect: true, Cause: ctx.Err()}
	}
	deferred.mu.Lock()
	controller, expected, closed := deferred.control, deferred.threadID, deferred.closed
	deferred.mu.Unlock()
	if closed || controller == nil {
		return nil, &codex.ControllerError{Kind: codex.ErrorTransport, Method: operation, Message: "controller is unavailable", DefiniteNoEffect: true}
	}
	if threadID != expected {
		return nil, &codex.ControllerError{Kind: codex.ErrorProtocol, Method: operation, Message: "native thread does not match the binding", DefiniteNoEffect: true}
	}
	return controller, nil
}

func (deferred *deferredCodexController) Read(ctx context.Context, threadID string, includeTurns bool) (codex.Thread, error) {
	controller, err := deferred.controller(ctx, threadID, "thread/read")
	if err != nil {
		return codex.Thread{}, err
	}
	return controller.Read(ctx, threadID, includeTurns)
}

func (deferred *deferredCodexController) Steer(ctx context.Context, threadID, turnID, correlation, text string) (codex.SteerReceipt, error) {
	controller, err := deferred.controller(ctx, threadID, "turn/steer")
	if err != nil {
		return codex.SteerReceipt{}, err
	}
	return controller.Steer(ctx, threadID, turnID, correlation, text)
}

func (deferred *deferredCodexController) StartTurn(ctx context.Context, threadID, correlation, text string) (codex.Turn, error) {
	controller, err := deferred.controller(ctx, threadID, "turn/start")
	if err != nil {
		return codex.Turn{}, err
	}
	return controller.StartOnboarding(ctx, threadID, correlation, text)
}

func (deferred *deferredCodexController) WaitTurnTerminal(ctx context.Context, threadID, turnID string) (codex.Turn, error) {
	controller, err := deferred.controller(ctx, threadID, "turn/completed")
	if err != nil {
		return codex.Turn{}, err
	}
	return controller.WaitTurnTerminal(ctx, threadID, turnID)
}

func canonicalNativeID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.String() == value
}

func resolveExecutable(value, fallback string) (string, error) {
	if value == "" {
		value = fallback
	}
	if value == "" {
		return "", errors.New("executable is required")
	}
	resolved, err := exec.LookPath(value)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("executable path is not an executable regular file")
	}
	return resolved, nil
}

const projectCoreRelativePath = ".teamup/programs/core/teamup-core"

func resolveTeamupExecutable(value, workspace string) (string, error) {
	if value == "" {
		value = projectCoreRelativePath
	}
	if value == projectCoreRelativePath {
		if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
			return "", errors.New("project core requires a current room workspace")
		}
		value = filepath.Join(workspace, projectCoreRelativePath)
	}
	return resolveExecutable(value, "")
}

var _ CodexRuntime = (*LocalCodexRuntime)(nil)
var _ CodexControlPlane = (*localCodexControl)(nil)
var _ codexdriver.Controller = (*deferredCodexController)(nil)

// RuntimeObservation forwards only the immutable exact controller's received
// account observations. It does not contact the provider.
func (deferred *deferredCodexController) RuntimeObservation(ctx context.Context, threadID string) (codex.RuntimeObservation, error) {
	controller, err := deferred.controller(ctx, threadID, "runtime/observation")
	if err != nil {
		return codex.RuntimeObservation{}, err
	}
	source, ok := controller.(interface {
		RuntimeObservation(context.Context, string) (codex.RuntimeObservation, error)
	})
	if !ok {
		return codex.RuntimeObservation{}, nil
	}
	return source.RuntimeObservation(ctx, threadID)
}

// ConnectDisposition launches a cleanup-owned app-server on the exact
// captured CODEX_HOME for a P3b B4 archive or delete.
func (runtime *LocalCodexRuntime) ConnectDisposition(ctx context.Context, profile config.Profile, nativeStore, _ string) (DispositionConnection, error) {
	prepared, err := runtime.PrepareContext(ctx, profile)
	if err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	if err := requireVerifiedBinary(ctx, config.CodexAdapterID, prepared.CodexBinary); err != nil {
		return nil, err
	}
	inspection, err := runtime.LaunchInspection(ctx, prepared, nativeStore)
	if inspection == nil {
		return nil, err
	}
	controller, ok := inspection.(*codexInspection).CodexController.(*codex.Controller)
	if !ok {
		_ = inspection.Close(context.Background())
		return nil, errors.New("the Codex cleanup connection has no native controller")
	}
	return &codexDisposition{codexInspection: inspection.(*codexInspection), controller: controller}, err
}

type codexDisposition struct {
	*codexInspection
	controller *codex.Controller
}

func (connection *codexDisposition) Effect(ctx context.Context, action, locator string) error {
	var err error
	switch action {
	case store.ActionArchive:
		err = connection.controller.ArchiveThread(ctx, locator)
	case store.ActionDelete:
		err = connection.controller.DeleteThread(ctx, locator)
	default:
		return errors.New("unsupported Codex disposition")
	}
	if native, ok := codex.AsControllerError(err); ok && native.DefiniteNoEffect {
		return fmt.Errorf("%w: %v", ErrDispositionNotPerformed, err)
	}
	return err
}

func (connection *codexDisposition) Observe(ctx context.Context, action, locator string) (bool, map[string]any, error) {
	switch action {
	case store.ActionArchive:
		listed, err := connection.controller.ArchivedThreadListed(ctx, locator)
		return listed, map[string]any{"source": "codex thread/list archived", "listed": listed}, err
	case store.ActionDelete:
		_, err := connection.controller.Read(ctx, locator, false)
		if codex.ThreadAbsent(err, locator) {
			return true, map[string]any{"source": "codex thread/read", "not_found": true}, nil
		}
		return false, map[string]any{"source": "codex thread/read", "readable": err == nil}, err
	}
	return false, nil, errors.New("unsupported Codex disposition")
}
