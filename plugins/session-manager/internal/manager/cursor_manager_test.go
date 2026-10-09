package manager

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/cursoracp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const cursorFixtureSession = "55555555-5555-4555-8555-555555555555"
const cursorFixtureSessionTwo = "66666666-6666-4666-8666-666666666666"

type fakeCursorController struct {
	fakeProcess
	sessionID       string
	done            chan struct{}
	closeOnce       sync.Once
	authenticated   bool
	newCalls        int
	loads           []string
	prompts         int
	model           string
	effort          string
	mode            string
	active          bool
	resolveRef      string
	promptDeadlines []bool
	promptTexts     []string
}

func (controller *fakeCursorController) Initialize(context.Context) (cursoracp.Capabilities, error) {
	return cursoracp.Capabilities{ProtocolVersion: 1, LoadSession: true, HTTPMCP: true, ListSessions: true}, nil
}
func (controller *fakeCursorController) Authenticate(context.Context) error {
	controller.authenticated = true
	return nil
}
func (controller *fakeCursorController) NewSession(_ context.Context, _ string, servers []cursoracp.MCPServer) (cursoracp.Session, error) {
	if !controller.authenticated || len(servers) != 1 {
		return cursoracp.Session{}, context.Canceled
	}
	controller.newCalls++
	return controller.session(), nil
}
func (controller *fakeCursorController) LoadSession(_ context.Context, _ string, sessionID string, servers []cursoracp.MCPServer) (cursoracp.Session, error) {
	if !controller.authenticated || len(servers) != 1 {
		return cursoracp.Session{}, context.Canceled
	}
	controller.loads = append(controller.loads, sessionID)
	controller.sessionID = sessionID
	return controller.session(), nil
}
func (controller *fakeCursorController) ResolveSessionReference(_ context.Context, cwd, reference string) (cursoracp.SessionInfo, error) {
	controller.resolveRef = reference
	return cursoracp.SessionInfo{ID: controller.sessionID, CWD: cwd}, nil
}
func (controller *fakeCursorController) SetMode(_ context.Context, _ string, value string) error {
	controller.mode = value
	return nil
}
func (controller *fakeCursorController) SetModel(_ context.Context, _ string, value string) error {
	controller.model = value
	return nil
}
func (controller *fakeCursorController) SetConfigOption(_ context.Context, _ string, id, value string) error {
	if id != "effort" {
		return context.Canceled
	}
	controller.effort = value
	return nil
}
func (controller *fakeCursorController) Prompt(ctx context.Context, _ string, text string) (cursoracp.PromptResult, error) {
	controller.prompts++
	_, deadline := ctx.Deadline()
	controller.promptDeadlines = append(controller.promptDeadlines, deadline)
	controller.promptTexts = append(controller.promptTexts, text)
	return cursoracp.PromptResult{SessionID: controller.sessionID, StopReason: "end_turn"}, nil
}
func (controller *fakeCursorController) Idle() bool { return !controller.active }
func (controller *fakeCursorController) WaitIdle(context.Context) error {
	if controller.active {
		return context.DeadlineExceeded
	}
	return nil
}
func (controller *fakeCursorController) Done() <-chan struct{}    { return controller.done }
func (controller *fakeCursorController) Faulted() <-chan struct{} { return nil }
func (controller *fakeCursorController) Close(context.Context) error {
	controller.closeOnce.Do(func() { close(controller.done) })
	controller.processClosed()
	return nil
}
func (controller *fakeCursorController) session() cursoracp.Session {
	return cursoracp.Session{
		ID: controller.sessionID, Modes: map[string]any{"currentModeId": controller.mode}, Models: map[string]any{"currentModelId": controller.model},
		ConfigOptions: []map[string]any{{"id": "effort", "currentValue": controller.effort}},
	}
}

type fakeCursorRuntime struct {
	onLaunch    func(any)
	controllers []*fakeCursorController
	bridges     []*fakeCopilotBridge
	nextMember  string
}

func (runtime *fakeCursorRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}
func (runtime *fakeCursorRuntime) OpenBridge(context.Context, config.Profile) (CopilotBridge, error) {
	member := runtime.nextMember
	if member == "" {
		member = nativeMember
	}
	runtime.nextMember = ""
	bridge := &fakeCopilotBridge{memberID: member, done: make(chan struct{})}
	runtime.bridges = append(runtime.bridges, bridge)
	return bridge, nil
}
func (runtime *fakeCursorRuntime) Launch(context.Context, RegisteredBinding, config.Profile) (CursorController, error) {
	sessionID := cursorFixtureSession
	if len(runtime.controllers) > 0 {
		sessionID = cursorFixtureSessionTwo
	}
	controller := &fakeCursorController{sessionID: sessionID, done: make(chan struct{})}
	runtime.controllers = append(runtime.controllers, controller)
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	return controller, nil
}

func TestCursorManagerSpawnReleaseAcquireExactSession(t *testing.T) {
	manager, state, runtime := cursorManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("cursor-spawn"), Input: operations.SpawnInput{HarnessID: "cursor", ProfileID: "cursor"},
	}))
	if spawned.AdapterID != cursoracp.AdapterID || spawned.MemberID == nil || *spawned.MemberID != nativeMember || runtime.controllers[0].newCalls != 1 || runtime.controllers[0].prompts != 1 {
		t.Fatalf("spawned=%+v controller=%+v", spawned, runtime.controllers[0])
	}
	binding, err := state.Get(context.Background(), spawned.BindingID)
	if err != nil || binding.NativeLocator != cursorFixtureSession || binding.EffectiveSettings.Model == nil || *binding.EffectiveSettings.Model != "cursor-small" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_cursor_release", InputDigest: testDigest("cursor-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_cursor_acquire", InputDigest: testDigest("cursor-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || len(runtime.controllers) != 2 || len(runtime.controllers[1].loads) != 1 || runtime.controllers[1].loads[0] != cursorFixtureSession {
		t.Fatalf("acquired=%+v controllers=%+v", acquired, runtime.controllers)
	}
}

func TestCursorEnrollResolvesRedactedReferenceAndLoadsExactSession(t *testing.T) {
	manager, _, runtime := cursorManagerFixture(t)
	reference := cursorFixtureSession
	managed := successfulProjection(t, manager.Enroll(context.Background(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("cursor-enroll"),
		Input: operations.EnrollInput{HarnessID: "cursor", ProfileID: "cursor", NativeConversationID: reference},
	}))
	controller := runtime.controllers[0]
	if managed.AdapterID != cursoracp.AdapterID || controller.resolveRef != "" || controller.newCalls != 0 || len(controller.loads) != 1 || controller.loads[0] != cursorFixtureSession || controller.prompts != 1 || controller.model != "" || controller.effort != "" {
		t.Fatalf("managed=%+v controller=%+v", managed, controller)
	}
}

func TestCursorProfileRemainsDisabledWithoutExplicitCandidateRuntime(t *testing.T) {
	manager, state, _ := cursorManagerFixture(t)
	manager.cursorRuntime = nil
	outcome := manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("cursor-disabled"), Input: operations.SpawnInput{HarnessID: "cursor", ProfileID: "cursor"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "setup_required" {
		t.Fatalf("outcome=%+v", outcome)
	}
	if _, found, err := state.Journal(context.Background(), testCommand); err != nil || found {
		t.Fatalf("disabled Cursor spawn journal found=%t err=%v", found, err)
	}
}

func cursorManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeCursorRuntime) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(context.Background(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"),
		Profiles: map[string]config.Profile{"cursor": {
			Adapter: config.CursorAdapterID, SupportedVersion: config.CursorPinnedVersion,
			Workspace: t.TempDir(), Model: "cursor-small", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	runtime := &fakeCursorRuntime{}
	manager, err := NewAllHarnessManagerWithCursor(state, document, &fakeRuntime{}, nil, nil, nil, runtime)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	runtime.onLaunch = fakeProcessLauncher(t, manager)
	return manager, state, runtime
}

var _ CursorRuntime = (*fakeCursorRuntime)(nil)
