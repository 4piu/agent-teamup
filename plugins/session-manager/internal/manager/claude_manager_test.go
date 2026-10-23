package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// Exercise production argument validation at each manager launch boundary,
// then use the model-free controller for ownership and onboarding.
type at187ArgumentRuntime struct {
	ClaudeRuntime
	profiles       []config.Profile
	args           [][]string
	forced         error
	unknown        bool
	started        bool
	effortOverride *string
}

func (r *at187ArgumentRuntime) launch(ctx context.Context, authority RegisteredBinding, profile config.Profile, sessionID string, resume bool, mcp string) (ClaudeController, error) {
	if r.effortOverride != nil {
		profile.ReasoningEffort = *r.effortOverride
	}
	args, err := claudeArguments(profile, sessionID, resume, mcp)
	r.profiles = append(r.profiles, profile)
	r.args = append(r.args, args)
	if err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	if r.forced != nil && !r.started {
		if r.unknown {
			return nil, r.forced
		}
		return nil, nativeprocess.WrapLaunchError(r.forced, false, nativeprocess.Identity{})
	}
	var controller ClaudeController
	if resume {
		controller, err = r.ClaudeRuntime.LaunchResume(ctx, authority, profile, sessionID, mcp)
	} else {
		controller, err = r.ClaudeRuntime.LaunchNew(ctx, authority, profile, sessionID, mcp)
	}
	if r.forced != nil && err == nil {
		return controller, nativeprocess.WrapLaunchError(r.forced, true, nativeprocess.Identity{})
	}
	return controller, err
}
func (r *at187ArgumentRuntime) LaunchNew(ctx context.Context, a RegisteredBinding, p config.Profile, id, mcp string) (ClaudeController, error) {
	return r.launch(ctx, a, p, id, false, mcp)
}
func (r *at187ArgumentRuntime) LaunchResume(ctx context.Context, a RegisteredBinding, p config.Profile, id, mcp string) (ClaudeController, error) {
	return r.launch(ctx, a, p, id, true, mcp)
}

func at187NoEffort(t *testing.T, binding store.PublicBinding, model string) {
	t.Helper()
	if binding.RequestedSettings.ReasoningEffort != nil || binding.EffectiveSettings.ReasoningEffort != nil || binding.RequestedSettings.Model == nil || *binding.RequestedSettings.Model != model || binding.EffectiveSettings.Model == nil || *binding.EffectiveSettings.Model != model {
		t.Fatalf("invented/lost settings: %+v", binding)
	}
}

func TestAT187ClaudeFreshClearAndResume(t *testing.T) {
	ctx := authorizedContext()
	manager, state, fake := claudeManagerFixture(t)
	profile := manager.config.Profiles["claude"]
	profile.ReasoningEffort = ""
	manager.config.Profiles["claude"] = profile
	runtime := &at187ArgumentRuntime{ClaudeRuntime: fake}
	manager.claudeRuntime = runtime
	// A1 governs saved profiles at the launch boundary. Public creation's
	// separate preset-selection restrictions remain outside this repair.
	spawned := successfulProjection(t, manager.spawnClaude(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("at187-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}, profile))
	at187NoEffort(t, spawned, "haiku")
	cleared := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_at187_clear", InputDigest: testDigest("at187-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}))
	at187NoEffort(t, cleared, "haiku")
	if cleared.MemberID == nil || *cleared.MemberID != *spawned.MemberID || cleared.NativeConversationID == nil || *cleared.NativeConversationID == *spawned.NativeConversationID || fake.launchedNew != 2 {
		t.Fatalf("clear=%+v runtime=%+v", cleared, fake)
	}
	for _, args := range runtime.args {
		if slices.Contains(args, "--effort") || !slices.Contains(args, "--model") {
			t.Fatalf("arguments=%v", args)
		}
	}
	released := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_at187_release", InputDigest: testDigest("at187-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: cleared.BindingID, ExpectedRevision: cleared.Revision}}))
	resumed := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_at187_resume", InputDigest: testDigest("at187-resume"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: cleared.BindingID, ExpectedRevision: released.Revision}}))
	last := runtime.args[len(runtime.args)-1]
	if fake.launchedResume != 1 || slices.Contains(last, "--model") || slices.Contains(last, "--effort") || !slices.Contains(last, "--resume") || *resumed.NativeConversationID != *cleared.NativeConversationID {
		t.Fatalf("existing resume changed: %+v args=%v", resumed, last)
	}
	stored, err := state.Get(ctx, spawned.BindingID)
	if err != nil || stored.RequestedSettings.ReasoningEffort != nil {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
}

func TestAT187ClaudeSettingsRefusalAndLaunchClassifications(t *testing.T) {
	for _, tc := range []struct {
		name, model, effort, terminal, code, summary string
		unknown, started, typedCause                 bool
	}{
		{name: "effort only", effort: "low", terminal: "failed", code: "unsupported_configuration", summary: "This worker's saved Claude settings can't be used: an effort level needs a model. Change its model, then try again."},
		{name: "invalid effort", model: "haiku", effort: " low", terminal: "failed", code: "unsupported_configuration", summary: "This worker's saved Claude settings can't be used: that effort level isn't valid. Change it, then try again."},
		{name: "other never started", model: "haiku", terminal: "failed", code: "provider_unavailable", summary: "Claude stream could not be started"},
		{name: "launched and cleaned", model: "haiku", started: true, terminal: "failed", code: "provider_unavailable", summary: "Claude stream could not be started"},
		{name: "unknown", model: "haiku", unknown: true, terminal: "outcome_unknown", code: "state_unknown"},
		{name: "typed cause after launch", model: "haiku", started: true, typedCause: true, terminal: "failed", code: "provider_unavailable", summary: "Claude stream could not be started"},
		{name: "typed cause without launch proof", model: "haiku", unknown: true, typedCause: true, terminal: "outcome_unknown", code: "state_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := authorizedContext()
			manager, state, fake := claudeManagerFixture(t)
			profile := manager.config.Profiles["claude"]
			profile.Model, profile.ReasoningEffort = tc.model, tc.effort
			// Invalid text cannot enter through configuration decoding or the
			// store. Inject it only at the local runtime validation boundary.
			if tc.name == "invalid effort" {
				profile.ReasoningEffort = "low"
			}
			manager.config.Profiles["claude"] = profile
			runtime := &at187ArgumentRuntime{ClaudeRuntime: fake, unknown: tc.unknown, started: tc.started}
			if tc.name == "invalid effort" {
				runtime.effortOverride = &tc.effort
			}
			if tc.effort == "" {
				runtime.forced = errors.New("native launch failed")
			}
			if tc.typedCause {
				_, runtime.forced = claudeArguments(config.Profile{Adapter: config.ClaudeAdapterID, ReasoningEffort: "low"}, "", false, "")
			}
			manager.claudeRuntime = runtime
			outcome := manager.spawnClaude(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("at187-refusal"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}, profile)
			if outcome.Terminal != tc.terminal || outcome.Code != tc.code || tc.summary != "" && outcome.Summary != tc.summary {
				t.Fatalf("outcome=%+v", outcome)
			}
			binding, err := state.GetByOrigin(ctx, testCommand)
			if err != nil {
				t.Fatal(err)
			}
			attempts, err := state.ListWorkerLaunchAttempts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.unknown {
				if len(attempts) != 1 {
					t.Fatalf("unknown attempt incorrectly closed: %+v", attempts)
				}
				return
			}
			if len(attempts) != 0 || binding.ActiveCommandID != "" || binding.ControllerState != "none" || binding.PendingControlClaim != nil || binding.PendingOwnerRelease != nil || len(fake.planes) != 1 || fake.planes[0].closed != 1 {
				t.Fatalf("proof/cleanup leaked: binding=%+v attempts=%+v planes=%+v", binding, attempts, fake.planes)
			}
			if tc.started {
				if len(fake.launches) != 1 || fake.launches[0].closed != 1 {
					t.Fatalf("started controller not cleaned: %+v", fake)
				}
			} else if len(fake.launches) != 0 || binding.NativeLocator != "" {
				t.Fatalf("refusal launched or recorded native identity: %+v %+v", binding, fake)
			}
		})
	}
}

type fakeManagedClaudeController struct {
	fakeProcess
	sessionID string
	submits   int
	commandID string
	text      string
	closed    int
	done      chan struct{}
	exitOnce  sync.Once
	active    bool
	submitErr error
	resultErr error
	// resultText, when set, makes the terminal result an error whose text is this.
	resultText  string
	waitIdleErr error
	closeErr    error
	// receiptOverride replaces the queued receipt; blockResult makes the
	// terminal result arrive only when the caller's context ends.
	receiptOverride *claude.Receipt
	blockResult     bool
}

func (controller *fakeManagedClaudeController) Submit(_ context.Context, commandID, text string) (claude.Receipt, error) {
	controller.submits++
	controller.commandID, controller.text = commandID, text
	if controller.submitErr != nil {
		return claude.Receipt{}, controller.submitErr
	}
	if controller.receiptOverride != nil {
		return *controller.receiptOverride, nil
	}
	return claude.Receipt{MessageID: commandID, SessionID: controller.sessionID, State: "queued"}, nil
}

// WaitStarted reports the command started at once.
func (controller *fakeManagedClaudeController) WaitStarted(_ context.Context, commandID string) (claude.Receipt, error) {
	return claude.Receipt{MessageID: commandID, SessionID: controller.sessionID, State: "started"}, nil
}
func (controller *fakeManagedClaudeController) WaitResult(ctx context.Context, commandID string) (claude.Result, error) {
	if controller.blockResult {
		<-ctx.Done()
		return claude.Result{}, &claude.ControllerError{Kind: claude.ErrorTimeout, Operation: "wait-result", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
	}
	if controller.resultErr != nil {
		return claude.Result{}, controller.resultErr
	}
	if controller.resultText != "" {
		return claude.Result{MessageID: commandID, SessionID: controller.sessionID, LifecycleState: "completed", IsError: true, Text: controller.resultText}, nil
	}
	return claude.Result{MessageID: commandID, SessionID: controller.sessionID, LifecycleState: "completed"}, nil
}
func (controller *fakeManagedClaudeController) Idle() bool { return !controller.active }
func (controller *fakeManagedClaudeController) Activity() string {
	if controller.active {
		return claude.ActivityBusy
	}
	return claude.ActivityIdle
}
func (controller *fakeManagedClaudeController) Runtime() claude.Runtime { return claude.Runtime{} }
func (controller *fakeManagedClaudeController) WaitIdle(context.Context) error {
	if controller.waitIdleErr != nil {
		return controller.waitIdleErr
	}
	if controller.active {
		return errors.New("active")
	}
	return nil
}
func (controller *fakeManagedClaudeController) SessionID() string     { return controller.sessionID }
func (controller *fakeManagedClaudeController) Done() <-chan struct{} { return controller.done }
func (controller *fakeManagedClaudeController) Close(context.Context) error {
	controller.closed++
	if controller.closeErr == nil {
		controller.processClosed()
	}
	controller.exitOnce.Do(func() { close(controller.done) })
	return controller.closeErr
}
func (controller *fakeManagedClaudeController) crash() {
	controller.exitOnce.Do(func() { close(controller.done) })
}

type fakeClaudePlane struct {
	managed   *teamup.ManagedContext
	lifecycle *fakeClaudeEvidence
	sessionID string
	bound     ClaudeController
	closed    int
}

func (plane *fakeClaudePlane) Lifecycle() ProxyLifecycle { return plane.lifecycle }
func (plane *fakeClaudePlane) DriverPath() string        { return "/tmp/teamup-claude-driver.sock" }
func (plane *fakeClaudePlane) Bind(controller ClaudeController) error {
	if controller.SessionID() != plane.sessionID || plane.managed == nil || plane.managed.SubjectValue != plane.sessionID {
		return context.Canceled
	}
	plane.bound = controller
	return nil
}
func (plane *fakeClaudePlane) Close() error { plane.closed++; return nil }

type fakeClaudeEvidence struct {
	binding, member string
	armed           chan string
	drains          int
	drainGraceful   bool
	drainErr        error
}

func (evidence *fakeClaudeEvidence) Path() string                        { return "/tmp/teamup-manager-evidence.sock" }
func (evidence *fakeClaudeEvidence) WaitConnected(context.Context) error { return nil }
func (evidence *fakeClaudeEvidence) ArmContext(_ context.Context, sessionID string) error {
	evidence.armed <- sessionID
	return nil
}
func (evidence *fakeClaudeEvidence) AwaitAttach(ctx context.Context) (codexproxy.AttachEvidence, error) {
	select {
	case sessionID := <-evidence.armed:
		return codexproxy.AttachEvidence{Version: 1, BindingID: evidence.binding, ThreadID: sessionID, NativeSubject: sessionID, MemberID: evidence.member}, nil
	case <-ctx.Done():
		return codexproxy.AttachEvidence{}, ctx.Err()
	}
}
func (evidence *fakeClaudeEvidence) Drain(context.Context) (codexproxy.DrainResult, error) {
	evidence.drains++
	return codexproxy.DrainResult{Graceful: evidence.drainGraceful}, evidence.drainErr
}
func (evidence *fakeClaudeEvidence) Close() error { return nil }

type fakeClaudeRuntime struct {
	onLaunch       func(any)
	prepared       int
	opened         int
	launchedNew    int
	launchedResume int
	launches       []*fakeManagedClaudeController
	planes         []*fakeClaudePlane
	bindingID      string
	sessionID      string
	mcpConfig      string
	nextMember     string
	nextSubmitErr  error
	nextResultErr  error
	nextResultText string
	// nextLaunchErr makes the next launch (new or resume) fail with this error, once.
	nextLaunchErr error
}

func (runtime *fakeClaudeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	runtime.prepared++
	return profile, nil
}
func (runtime *fakeClaudeRuntime) OpenControl(bindingID, sessionID string) (ClaudeControlPlane, error) {
	runtime.opened++
	runtime.bindingID, runtime.sessionID = bindingID, sessionID
	member := runtime.nextMember
	if member == "" {
		member = nativeMember
	}
	runtime.nextMember = ""
	plane := &fakeClaudePlane{
		lifecycle: &fakeClaudeEvidence{binding: bindingID, member: member, armed: make(chan string, 1), drainGraceful: true}, sessionID: sessionID,
	}
	runtime.planes = append(runtime.planes, plane)
	return plane, nil
}
func (runtime *fakeClaudeRuntime) ProxyConfig(_ config.Profile, bindingID, sessionID, lifecycle, driver string) (string, error) {
	if bindingID != runtime.bindingID || sessionID != runtime.sessionID || lifecycle == "" || driver == "" {
		return "", context.Canceled
	}
	runtime.mcpConfig = `{"mcpServers":{"teamup":{"command":"/fixture"}}}`
	return runtime.mcpConfig, nil
}
func (runtime *fakeClaudeRuntime) LaunchNew(_ context.Context, _ RegisteredBinding, _ config.Profile, sessionID, mcpConfig string) (ClaudeController, error) {
	runtime.launchedNew++
	if sessionID != runtime.sessionID || mcpConfig != runtime.mcpConfig {
		return nil, context.Canceled
	}
	controller := &fakeManagedClaudeController{sessionID: sessionID, done: make(chan struct{}), submitErr: runtime.nextSubmitErr, resultErr: runtime.nextResultErr, resultText: runtime.nextResultText}
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	runtime.nextSubmitErr, runtime.nextResultErr, runtime.nextResultText = nil, nil, ""
	runtime.launches = append(runtime.launches, controller)
	return controller, nil
}
func (runtime *fakeClaudeRuntime) LaunchResume(context.Context, RegisteredBinding, config.Profile, string, string) (ClaudeController, error) {
	runtime.launchedResume++
	if err := runtime.nextLaunchErr; err != nil {
		runtime.nextLaunchErr = nil
		return nil, err
	}
	controller := &fakeManagedClaudeController{sessionID: runtime.sessionID, done: make(chan struct{}), submitErr: runtime.nextSubmitErr, resultErr: runtime.nextResultErr, resultText: runtime.nextResultText}
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	runtime.nextSubmitErr, runtime.nextResultErr, runtime.nextResultText = nil, nil, ""
	runtime.launches = append(runtime.launches, controller)
	return controller, nil
}

func TestClaudeManagerSpawnsExactSessionAndRetainsControl(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(authorizedContext(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	profile := config.Profile{
		Adapter: config.ClaudeAdapterID, SupportedVersion: config.ClaudePinnedVersion,
		Workspace: t.TempDir(), Model: "haiku", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"),
		Profiles: map[string]config.Profile{"claude": profile},
	}
	codexRuntime := &fakeRuntime{}
	claudeRuntime := &fakeClaudeRuntime{}
	manager, err := NewMultiHarnessManager(state, document, codexRuntime, claudeRuntime)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	claudeRuntime.onLaunch = fakeProcessLauncher(t, manager)
	request := SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-spawn"),
		Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
	}
	projection := successfulProjection(t, manager.Spawn(authorizedContext(), request))
	if projection.AdapterID != claude.AdapterID || projection.AdapterVersion != managedAdapterVersion || projection.SubjectNamespace != claude.SubjectNamespace || projection.MemberID == nil || *projection.MemberID != nativeMember || projection.ControllerState != "ready" || projection.AttachmentState != "online" {
		t.Fatalf("projection=%+v", projection)
	}
	if claudeRuntime.prepared != 1 || claudeRuntime.opened != 1 || claudeRuntime.launchedNew != 1 || len(claudeRuntime.launches) != 1 || claudeRuntime.launches[0].submits != 1 || claudeRuntime.launches[0].text != claudeOnboardingText(claudeRuntime.sessionID) || claudeRuntime.planes[0].bound != claudeRuntime.launches[0] {
		t.Fatalf("runtime=%+v controller=%+v plane=%+v", claudeRuntime, claudeRuntime.launches[0], claudeRuntime.planes[0])
	}
	stored, err := state.Get(authorizedContext(), projection.BindingID)
	if err != nil || stored.NativeLocator != claudeRuntime.sessionID || stored.MemberID != nativeMember || stored.ActiveCommandID != "" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	if replay := successfulProjection(t, manager.Spawn(authorizedContext(), request)); replay.BindingID != projection.BindingID || claudeRuntime.launchedNew != 1 {
		t.Fatalf("replay=%+v launches=%d", replay, claudeRuntime.launchedNew)
	}
	if outcome := manager.ConfigureOptions(authorizedContext(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: projection.BindingID}}); outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" {
		t.Fatalf("Claude configure options=%+v", outcome)
	}
	model := "sonnet"
	if outcome := manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_3123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-configure"),
		Input: operations.ConfigureInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision, Model: &model},
	}); outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" {
		t.Fatalf("Claude configure=%+v", outcome)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision},
	}))
	if released.ControllerState != "none" || released.AttachmentState != "unknown" || claudeRuntime.launches[0].closed != 1 || claudeRuntime.planes[0].lifecycle.drains != 1 || claudeRuntime.planes[0].closed != 1 {
		t.Fatalf("released=%+v controller=%+v plane=%+v", released, claudeRuntime.launches[0], claudeRuntime.planes[0])
	}
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || acquired.ControllerState != "ready" || claudeRuntime.launchedResume != 1 || claudeRuntime.sessionID != stored.NativeLocator || len(claudeRuntime.launches) != 2 || claudeRuntime.launches[1].submits != 1 {
		t.Fatalf("acquired=%+v runtime=%+v", acquired, claudeRuntime)
	}
	if err = manager.CloseOwned(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	if claudeRuntime.launches[1].closed != 1 || claudeRuntime.planes[1].lifecycle.drains != 1 || claudeRuntime.planes[1].closed != 1 {
		t.Fatalf("controller=%+v plane=%+v", claudeRuntime.launches[1], claudeRuntime.planes[1])
	}
}

func TestClaudeManagerPreservesNativeEffectBoundaryDuringOnboarding(t *testing.T) {
	for _, test := range []struct {
		name, terminal, code string
		err                  error
		controllerState      string
	}{
		{
			name: "definite pre-effect rejection", terminal: "failed", code: "provider_unavailable", controllerState: "none",
			err: &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "submit", Message: "rejected", DefiniteNoEffect: true},
		},
		{
			name: "post-write receipt loss", terminal: "outcome_unknown", code: "state_unknown", controllerState: "unknown",
			err: &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "submit", Message: "lost", OutcomeUnknown: true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, state, runtime := claudeManagerFixture(t)
			runtime.nextSubmitErr = test.err
			outcome := manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest(test.name), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
			})
			if outcome.Terminal != test.terminal || outcome.Code != test.code || len(runtime.launches) != 1 || runtime.launches[0].closed != 1 || len(runtime.planes) != 1 || runtime.planes[0].closed != 1 {
				t.Fatalf("outcome=%+v runtime=%+v", outcome, runtime)
			}
			journal, found, err := state.Journal(authorizedContext(), testCommand)
			if err != nil || !found {
				t.Fatalf("journal=%+v found=%t err=%v", journal, found, err)
			}
			binding, err := state.Get(authorizedContext(), journal.BindingID)
			if err != nil || binding.ControllerState != test.controllerState || binding.NativeLocator == "" || binding.MemberID != nativeMember || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "byoc" || binding.AttachmentState == "online" {
				t.Fatalf("binding=%+v err=%v", binding, err)
			}
		})
	}
}

func TestClaudeManagerUnexpectedExitPreservesIdentityAndAllowsAcquire(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-exit"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
	}))
	runtime.launches[0].crash()
	deadline := time.Now().Add(2 * time.Second)
	var current store.Binding
	for {
		var err error
		current, err = state.Get(authorizedContext(), managed.BindingID)
		if err == nil && current.ControllerState == "none" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("unexpected exit was not reconciled: binding=%+v err=%v", current, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if current.NativeLocator == "" || current.MemberID != nativeMember || current.AttachmentState != "unknown" {
		t.Fatalf("reconciled binding=%+v", current)
	}
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-exit-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: current.Revision},
	}))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || runtime.launchedResume != 1 {
		t.Fatalf("acquired=%+v runtime=%+v", acquired, runtime)
	}
	_ = manager.CloseOwned(authorizedContext())
}

func TestClaudeManagerReleaseIsIdleOnlyAndDrainUncertaintyIsRetained(t *testing.T) {
	t.Run("active turn", func(t *testing.T) {
		manager, state, runtime := claudeManagerFixture(t)
		managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
			CommandID: testCommand, InputDigest: testDigest("claude-active-release"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
		}))
		runtime.launches[0].active = true
		outcome := manager.Mutate(authorizedContext(), MutationRequest{
			CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-active-rejected"), Operation: "controller.release",
			Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
		})
		if outcome.Terminal != "failed" || outcome.Code != "turn_active" || runtime.launches[0].closed != 0 || runtime.planes[0].closed != 0 {
			t.Fatalf("outcome=%+v controller=%+v plane=%+v", outcome, runtime.launches[0], runtime.planes[0])
		}
		current, err := state.Get(authorizedContext(), managed.BindingID)
		if err != nil || current.ControllerState != "ready" {
			t.Fatalf("binding=%+v err=%v", current, err)
		}
		runtime.launches[0].active = false
		_ = successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
			CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-idle-release"), Operation: "controller.release",
			Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: current.Revision},
		}))
	})

	t.Run("uncertain drain", func(t *testing.T) {
		manager, state, runtime := claudeManagerFixture(t)
		managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
			CommandID: testCommand, InputDigest: testDigest("claude-drain-loss"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
		}))
		runtime.planes[0].lifecycle.drainGraceful = false
		runtime.planes[0].lifecycle.drainErr = errors.New("lost drain acknowledgement")
		outcome := manager.Mutate(authorizedContext(), MutationRequest{
			CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-drain-unknown"), Operation: "controller.release",
			Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
		})
		if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" || runtime.launches[0].closed != 0 || runtime.planes[0].closed != 0 {
			t.Fatalf("outcome=%+v controller=%+v plane=%+v", outcome, runtime.launches[0], runtime.planes[0])
		}
		current, err := state.Get(authorizedContext(), managed.BindingID)
		if err != nil || current.ControllerState != "unknown" || manager.claudeControls[managed.BindingID] == nil {
			t.Fatalf("binding=%+v retained=%v err=%v", current, manager.claudeControls[managed.BindingID], err)
		}
		_ = manager.CloseOwned(authorizedContext())
	})
}

func TestClaudeAcquireRejectsDifferentRecoveredMember(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-member-mismatch"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
	}))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-member-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
	}))
	runtime.nextMember = nativeMember2
	outcome := manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-member-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision},
	})
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" || runtime.launches[1].closed != 1 || runtime.planes[1].closed != 1 {
		t.Fatalf("outcome=%+v runtime=%+v", outcome, runtime)
	}
	current, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || current.MemberID != nativeMember || current.NativeLocator == "" || current.ControllerState != "none" {
		t.Fatalf("binding=%+v err=%v", current, err)
	}
}

func claudeManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeClaudeRuntime) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(authorizedContext(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	noGap := 0 // these tests are not about launch spacing; the gate has its own tests
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"), ManagedClaudeLaunchGapMs: &noGap,
		Profiles: map[string]config.Profile{"claude": {
			Adapter: config.ClaudeAdapterID, SupportedVersion: config.ClaudePinnedVersion,
			Workspace: t.TempDir(), Model: "haiku", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	runtime := &fakeClaudeRuntime{}
	manager, err := NewMultiHarnessManager(state, document, &fakeRuntime{}, runtime)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	runtime.onLaunch = fakeProcessLauncher(t, manager)
	return manager, state, runtime
}

func TestClaudeDirectSpawnUsesNativeDefaultsWithoutInventingSettings(t *testing.T) {
	manager, _, runtime := claudeManagerFixture(t)
	manager.config.Workspace = manager.config.Profiles["claude"].Workspace
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-direct-default"),
		Input: operations.SpawnInput{HarnessID: "claude"},
	}))
	if spawned.ProfileID != directProfileID || spawned.RequestedSettings.Model != nil || spawned.RequestedSettings.ReasoningEffort != nil ||
		spawned.EffectiveSettings.Model != nil || spawned.EffectiveSettings.ReasoningEffort != nil || runtime.launchedNew != 1 {
		t.Fatalf("direct Claude settings were fabricated: %+v", spawned)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_claude_direct_release", InputDigest: testDigest("claude-direct-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_claude_direct_acquire", InputDigest: testDigest("claude-direct-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.BindingID != spawned.BindingID || acquired.ProfileID != directProfileID || runtime.launchedResume != 1 {
		t.Fatalf("direct Claude binding was not reacquired exactly: %+v", acquired)
	}
}

// C-2: a Claude onboarding that ends in an error keeps the first line of Claude's own text in the failure summary.
func TestClaudeOnboardingFailureCarriesClaudesReason(t *testing.T) {
	manager, _, runtime := claudeManagerFixture(t)
	runtime.nextResultText = "Failed to authenticate: OAuth session expired and could not be refreshed\nplease log in again"
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-oauth"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" || outcome.Summary != "Claude: Failed to authenticate: OAuth session expired and could not be refreshed" {
		t.Fatalf("outcome = %+v", outcome)
	}
}
