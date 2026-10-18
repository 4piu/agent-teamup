package manager

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const copilotFixtureSession = "33333333-3333-4333-8333-333333333333"
const copilotFixtureSessionTwo = "44444444-4444-4444-8444-444444444444"

type fakeCopilotController struct {
	fakeProcess
	sessionID       string
	done            chan struct{}
	closeOnce       sync.Once
	newCalls        int
	loads           []string
	prompts         int
	active          bool
	resolveRef      string
	resolveErr      error
	loadErr         error
	waitIdleFn      func(context.Context) error
	promptDeadlines []bool
	promptTexts     []string
	sessionList     func(cwd string, cursor *string) (acp.SessionPage, error)
}

func (controller *fakeCopilotController) Initialize(context.Context) (acp.Capabilities, error) {
	return acp.Capabilities{ProtocolVersion: 1, AgentVersion: config.CopilotPinnedVersion, LoadSession: true, HTTPMCP: true, ListSessions: true}, nil
}
func (controller *fakeCopilotController) ListSessionPage(_ context.Context, cwd string, cursor *string) (acp.SessionPage, error) {
	if controller.sessionList == nil {
		return acp.SessionPage{}, nil
	}
	return controller.sessionList(cwd, cursor)
}
func (controller *fakeCopilotController) NewSession(_ context.Context, _ string, servers []acp.MCPServer) (acp.Session, error) {
	controller.newCalls++
	if len(servers) != 1 {
		return acp.Session{}, context.Canceled
	}
	return acp.Session{ID: controller.sessionID}, nil
}
func (controller *fakeCopilotController) LoadSession(_ context.Context, _ string, sessionID string, servers []acp.MCPServer) (acp.Session, error) {
	controller.loads = append(controller.loads, sessionID)
	if controller.loadErr != nil {
		return acp.Session{}, controller.loadErr
	}
	if sessionID != copilotFixtureSession && sessionID != copilotFixtureSessionTwo {
		return acp.Session{}, &acp.ControllerError{Kind: acp.ErrorRemote, Operation: "session/load", Message: "session not found", Code: -32001, DefiniteNoEffect: true}
	}
	controller.sessionID = sessionID
	if len(servers) != 1 {
		return acp.Session{}, context.Canceled
	}
	return acp.Session{ID: sessionID}, nil
}
func (controller *fakeCopilotController) ResolveSessionReference(_ context.Context, cwd, reference string) (acp.SessionInfo, error) {
	controller.resolveRef = reference
	if controller.resolveErr != nil {
		return acp.SessionInfo{}, controller.resolveErr
	}
	return acp.SessionInfo{ID: controller.sessionID, CWD: cwd}, nil
}
func (controller *fakeCopilotController) Prompt(ctx context.Context, _ string, text string) (acp.PromptResult, error) {
	controller.prompts++
	_, deadline := ctx.Deadline()
	controller.promptDeadlines = append(controller.promptDeadlines, deadline)
	controller.promptTexts = append(controller.promptTexts, text)
	return acp.PromptResult{SessionID: controller.sessionID, StopReason: "end_turn"}, nil
}
func (controller *fakeCopilotController) Idle() bool { return !controller.active }
func (controller *fakeCopilotController) WaitIdle(ctx context.Context) error {
	if controller.waitIdleFn != nil {
		return controller.waitIdleFn(ctx)
	}
	if controller.active {
		return context.DeadlineExceeded
	}
	return nil
}
func (controller *fakeCopilotController) Done() <-chan struct{}    { return controller.done }
func (controller *fakeCopilotController) Faulted() <-chan struct{} { return nil }
func (controller *fakeCopilotController) Close(context.Context) error {
	controller.closeOnce.Do(func() { close(controller.done) })
	controller.processClosed()
	return nil
}

type fakeCopilotBridge struct {
	// direct are the direct messages submitted; refuse makes SubmitDirect fail.
	direct []fakeDirect
	refuse error
	// open is true from a submission until the test says its prompt ended.
	open      bool
	managed   *teamup.ManagedContext
	sessionID string
	memberID  string
	done      chan struct{}
	closeOnce sync.Once
	drainFn   func(context.Context) error
	onClose   func()
}

func (bridge *fakeCopilotBridge) MCPServer() acp.MCPServer {
	return acp.MCPServer{Type: "http", Name: "teamup", URL: "http://127.0.0.1:54321/mcp", Headers: []acp.HTTPHeader{{Name: "Authorization", Value: "Bearer fixture"}}}
}
func (bridge *fakeCopilotBridge) Bind(sessionID string, _ copilotbridge.PromptController) error {
	if bridge.managed == nil || bridge.managed.SubjectValue != sessionID {
		return context.Canceled
	}
	bridge.sessionID = sessionID
	return nil
}
func (bridge *fakeCopilotBridge) AwaitAttach(context.Context) (copilotbridge.AttachEvidence, error) {
	return copilotbridge.AttachEvidence{SessionID: bridge.sessionID, MemberID: bridge.memberID}, nil
}
func (bridge *fakeCopilotBridge) EnableDeliveries() error { return nil }
func (bridge *fakeCopilotBridge) Done() <-chan struct{}   { return bridge.done }
func (bridge *fakeCopilotBridge) Drain(ctx context.Context) error {
	if bridge.drainFn != nil {
		return bridge.drainFn(ctx)
	}
	return nil
}
func (bridge *fakeCopilotBridge) Close(context.Context) error {
	bridge.closeOnce.Do(func() {
		if bridge.onClose != nil {
			bridge.onClose()
		}
		close(bridge.done)
	})
	return nil
}

type fakeCopilotRuntime struct {
	onLaunch    func(any)
	controllers []*fakeCopilotController
	bridges     []*fakeCopilotBridge
	nextMember  string
	resolveErr  error
	loadErr     error
	probes      int
	sessionList func(cwd string, cursor *string) (acp.SessionPage, error)
}

func (runtime *fakeCopilotRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}

func (runtime *fakeCopilotRuntime) OpenBridge(context.Context, config.Profile) (CopilotBridge, error) {
	member := runtime.nextMember
	if member == "" {
		member = nativeMember
	}
	runtime.nextMember = ""
	bridge := &fakeCopilotBridge{memberID: member, done: make(chan struct{})}
	runtime.bridges = append(runtime.bridges, bridge)
	return bridge, nil
}
func (runtime *fakeCopilotRuntime) Launch(context.Context, RegisteredBinding, config.Profile) (CopilotController, error) {
	sessionID := copilotFixtureSession
	if len(runtime.controllers) > 0 {
		sessionID = copilotFixtureSessionTwo
	}
	controller := &fakeCopilotController{sessionID: sessionID, done: make(chan struct{}), resolveErr: runtime.resolveErr, loadErr: runtime.loadErr}
	runtime.controllers = append(runtime.controllers, controller)
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	return controller, nil
}

// LaunchProbe serves sessionList through a fake controller that is not
// recorded as a worker controller.
func (runtime *fakeCopilotRuntime) LaunchProbe(context.Context, config.Profile) (CopilotCatalogProbe, error) {
	runtime.probes++
	controller := &fakeCopilotController{done: make(chan struct{}), sessionList: runtime.sessionList}
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	return &copilotCatalogProbe{controller}, nil
}

func TestCopilotEnrollResolvesRedactedReferenceAndLoadsExactSession(t *testing.T) {
	manager, state, runtime := copilotManagerFixture(t)
	reference := copilotFixtureSession
	managed := successfulProjection(t, manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-enroll"),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: reference},
	}))
	if managed.AdapterID != acp.AdapterID || managed.NativeConversationID == nil || *managed.NativeConversationID != reference || managed.MemberID == nil || *managed.MemberID != nativeMember {
		t.Fatalf("managed=%+v", managed)
	}
	controller := runtime.controllers[0]
	if controller.resolveRef != "" || controller.newCalls != 0 || len(controller.loads) != 1 || controller.loads[0] != copilotFixtureSession || controller.prompts != 1 {
		t.Fatalf("controller=%+v", controller)
	}
	binding, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || binding.NativeLocator != copilotFixtureSession || binding.ControllerState != "ready" || binding.AttachmentState != "online" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestCopilotEnrollMissingReferenceHasNoBindingOrResumeEffect(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	reference := "00000000-0000-4000-8000-000000000099"
	outcome := manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-enroll-missing"),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: reference},
	})
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" || len(runtime.controllers) != 1 || len(runtime.controllers[0].loads) != 1 || len(runtime.bridges) != 1 {
		t.Fatalf("outcome=%+v controllers=%+v bridges=%d", outcome, runtime.controllers, len(runtime.bridges))
	}
}

func TestCopilotEnrollDefiniteLoadRejectionReleasesIdentityReservation(t *testing.T) {
	manager, state, runtime := copilotManagerFixture(t)
	runtime.loadErr = &acp.ControllerError{Operation: "session/load", Message: "busy", DefiniteNoEffect: true}
	reference := copilotFixtureSession
	outcome := manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-enroll-load-rejected"),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot", NativeConversationID: reference},
	})
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" {
		t.Fatalf("outcome=%+v", outcome)
	}
	journal, found, err := state.Journal(authorizedContext(), testCommand)
	if err != nil || !found {
		t.Fatalf("journal=%+v found=%t err=%v", journal, found, err)
	}
	binding, err := state.Get(authorizedContext(), journal.BindingID)
	if err != nil || binding.NativeLocator != "" || binding.Projection().NativeConversationID != nil {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestCopilotManagerKeepsTwoLiveBindingsIsolated(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	first := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-isolation-first"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
	}))
	runtime.nextMember = nativeMember2
	second := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: "cmd_copilot_isolation_second", InputDigest: testDigest("copilot-isolation-second"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
	}))
	if first.BindingID == second.BindingID || first.NativeConversationID == nil || second.NativeConversationID == nil || *first.NativeConversationID == *second.NativeConversationID || first.MemberID == nil || second.MemberID == nil || *first.MemberID == *second.MemberID {
		t.Fatalf("bindings not isolated: first=%+v second=%+v", first, second)
	}
	manager.mu.Lock()
	controls := len(manager.copilotControls)
	manager.mu.Unlock()
	if controls != 2 {
		t.Fatalf("live Copilot controls = %d", controls)
	}
}

func TestCopilotUnexpectedControllerAndBridgeLossReconcile(t *testing.T) {
	for _, loss := range []string{"controller", "bridge"} {
		t.Run(loss, func(t *testing.T) {
			manager, state, runtime := copilotManagerFixture(t)
			managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("copilot-loss-" + loss), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
			}))
			if loss == "controller" {
				_ = runtime.controllers[0].Close(authorizedContext())
			} else {
				_ = runtime.bridges[0].Close(authorizedContext())
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				binding, err := state.Get(authorizedContext(), managed.BindingID)
				if err != nil {
					t.Fatal(err)
				}
				if binding.ControllerState == "none" && binding.AttachmentState == "unknown" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("loss was not reconciled: %+v", binding)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestCopilotReleaseRejectsActivePrompt(t *testing.T) {
	manager, state, runtime := copilotManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-active-release-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
	}))
	runtime.controllers[0].active = true
	outcome := manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_active_release", InputDigest: testDigest("copilot-active-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
	})
	if outcome.Terminal != "failed" || outcome.Code != "turn_active" {
		t.Fatalf("outcome=%+v", outcome)
	}
	binding, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || binding.ControllerState != "ready" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestCopilotManagerSpawnReleaseAcquireExactSession(t *testing.T) {
	manager, state, runtime := copilotManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
	}))
	if spawned.AdapterID != acp.AdapterID || spawned.MemberID == nil || *spawned.MemberID != nativeMember || runtime.controllers[0].newCalls != 1 || runtime.controllers[0].prompts != 1 {
		t.Fatalf("spawned=%+v controller=%+v", spawned, runtime.controllers[0])
	}
	binding, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || binding.NativeLocator != copilotFixtureSession {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_release", InputDigest: testDigest("copilot-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_acquire", InputDigest: testDigest("copilot-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || len(runtime.controllers) != 2 || len(runtime.controllers[1].loads) != 1 || runtime.controllers[1].loads[0] != copilotFixtureSession {
		t.Fatalf("acquired=%+v controllers=%+v", acquired, runtime.controllers)
	}
}

func TestCopilotAcquireRejectsDifferentRecoveredMember(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-member-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"},
	}))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_member_release", InputDigest: testDigest("copilot-member-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	runtime.nextMember = "mem_different"
	outcome := manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_member_acquire", InputDigest: testDigest("copilot-member-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	})
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" {
		t.Fatalf("outcome=%+v", outcome)
	}
}

func copilotManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeCopilotRuntime) {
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
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"),
		Profiles: map[string]config.Profile{"copilot": {
			Adapter: config.CopilotAdapterID, SupportedVersion: config.CopilotPinnedVersion,
			Workspace: t.TempDir(), Model: "auto", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	runtime := &fakeCopilotRuntime{}
	manager, err := NewMultiHarnessManager(state, document, &fakeRuntime{}, nil, runtime)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	runtime.onLaunch = fakeProcessLauncher(t, manager)
	return manager, state, runtime
}

func TestCopilotDirectSpawnUsesNativeDefaultsWithoutInventingSettings(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	manager.config.Workspace = manager.config.Profiles["copilot"].Workspace
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-direct-default"),
		Input: operations.SpawnInput{HarnessID: "copilot"},
	}))
	if spawned.ProfileID != directProfileID || spawned.RequestedSettings.Model != nil || spawned.RequestedSettings.ReasoningEffort != nil ||
		spawned.EffectiveSettings.Model != nil || spawned.EffectiveSettings.ReasoningEffort != nil || len(runtime.controllers) != 1 {
		t.Fatalf("direct Copilot settings were fabricated: %+v", spawned)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_direct_release", InputDigest: testDigest("copilot-direct-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_copilot_direct_acquire", InputDigest: testDigest("copilot-direct-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.BindingID != spawned.BindingID || acquired.ProfileID != directProfileID || len(runtime.controllers) != 2 {
		t.Fatalf("direct Copilot binding was not reacquired exactly: %+v", acquired)
	}
}

var _ CopilotRuntime = (*fakeCopilotRuntime)(nil)

type fakeDirect struct{ input, text string }

func (bridge *fakeCopilotBridge) SubmitDirect(input, text string) error {
	if bridge.refuse != nil {
		return bridge.refuse
	}
	bridge.direct = append(bridge.direct, fakeDirect{input, text})
	bridge.open = true
	return nil
}

func (bridge *fakeCopilotBridge) PromptOpen() bool { return bridge.open }
