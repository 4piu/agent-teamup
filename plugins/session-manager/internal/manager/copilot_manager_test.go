package manager

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const copilotFixtureSession = "33333333-3333-4333-8333-333333333333"

type fakeCopilotController struct {
	sessionID string
	done      chan struct{}
	closeOnce sync.Once
	newCalls  int
	loads     []string
	prompts   int
	active    bool
}

func (controller *fakeCopilotController) Initialize(context.Context) (copilotacp.Capabilities, error) {
	return copilotacp.Capabilities{ProtocolVersion: 1, AgentVersion: config.CopilotPinnedVersion, LoadSession: true, HTTPMCP: true}, nil
}
func (controller *fakeCopilotController) NewSession(_ context.Context, _ string, servers []copilotacp.MCPServer) (copilotacp.Session, error) {
	controller.newCalls++
	if len(servers) != 1 {
		return copilotacp.Session{}, context.Canceled
	}
	return copilotacp.Session{ID: controller.sessionID}, nil
}
func (controller *fakeCopilotController) LoadSession(_ context.Context, _ string, sessionID string, servers []copilotacp.MCPServer) (copilotacp.Session, error) {
	controller.loads = append(controller.loads, sessionID)
	if len(servers) != 1 {
		return copilotacp.Session{}, context.Canceled
	}
	return copilotacp.Session{ID: sessionID}, nil
}
func (controller *fakeCopilotController) Prompt(context.Context, string, string) (copilotacp.PromptResult, error) {
	controller.prompts++
	return copilotacp.PromptResult{SessionID: controller.sessionID, StopReason: "end_turn"}, nil
}
func (controller *fakeCopilotController) Idle() bool { return !controller.active }
func (controller *fakeCopilotController) WaitIdle(context.Context) error {
	if controller.active {
		return context.DeadlineExceeded
	}
	return nil
}
func (controller *fakeCopilotController) Done() <-chan struct{} { return controller.done }
func (controller *fakeCopilotController) Close(context.Context) error {
	controller.closeOnce.Do(func() { close(controller.done) })
	return nil
}

type fakeCopilotBridge struct {
	sessionID string
	memberID  string
	done      chan struct{}
	closeOnce sync.Once
}

func (bridge *fakeCopilotBridge) MCPServer() copilotacp.MCPServer {
	return copilotacp.MCPServer{Type: "http", Name: "teamup", URL: "http://127.0.0.1:54321/mcp", Headers: []copilotacp.HTTPHeader{{Name: "Authorization", Value: "Bearer fixture"}}}
}
func (bridge *fakeCopilotBridge) Bind(sessionID string) error {
	bridge.sessionID = sessionID
	return nil
}
func (bridge *fakeCopilotBridge) AwaitAttach(context.Context) (copilotbridge.AttachEvidence, error) {
	return copilotbridge.AttachEvidence{SessionID: bridge.sessionID, MemberID: bridge.memberID}, nil
}
func (bridge *fakeCopilotBridge) Done() <-chan struct{} { return bridge.done }
func (bridge *fakeCopilotBridge) Close(context.Context) error {
	bridge.closeOnce.Do(func() { close(bridge.done) })
	return nil
}

type fakeCopilotRuntime struct {
	controllers []*fakeCopilotController
	bridges     []*fakeCopilotBridge
	nextMember  string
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
func (runtime *fakeCopilotRuntime) Launch(context.Context, config.Profile) (CopilotController, error) {
	controller := &fakeCopilotController{sessionID: copilotFixtureSession, done: make(chan struct{})}
	runtime.controllers = append(runtime.controllers, controller)
	return controller, nil
}

func TestCopilotManagerSpawnReleaseAcquireExactSession(t *testing.T) {
	manager, state, runtime := copilotManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-spawn"), Input: operations.SpawnInput{ProfileID: "copilot"},
	}))
	if spawned.AdapterID != copilotacp.AdapterID || spawned.MemberID == nil || *spawned.MemberID != nativeMember || runtime.controllers[0].newCalls != 1 || runtime.controllers[0].prompts != 1 {
		t.Fatalf("spawned=%+v controller=%+v", spawned, runtime.controllers[0])
	}
	binding, err := state.Get(context.Background(), spawned.BindingID)
	if err != nil || binding.NativeLocator != copilotFixtureSession {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_copilot_release", InputDigest: testDigest("copilot-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_copilot_acquire", InputDigest: testDigest("copilot-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || len(runtime.controllers) != 2 || len(runtime.controllers[1].loads) != 1 || runtime.controllers[1].loads[0] != copilotFixtureSession {
		t.Fatalf("acquired=%+v controllers=%+v", acquired, runtime.controllers)
	}
}

func TestCopilotAcquireRejectsDifferentRecoveredMember(t *testing.T) {
	manager, _, runtime := copilotManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("copilot-member-spawn"), Input: operations.SpawnInput{ProfileID: "copilot"},
	}))
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_copilot_member_release", InputDigest: testDigest("copilot-member-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	runtime.nextMember = "mem_different"
	outcome := manager.Mutate(context.Background(), MutationRequest{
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
	state, err := store.Open(context.Background(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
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
	return manager, state, runtime
}

var _ CopilotRuntime = (*fakeCopilotRuntime)(nil)
