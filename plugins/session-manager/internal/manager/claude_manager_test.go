package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type fakeManagedClaudeController struct {
	sessionID string
	submits   int
	commandID string
	text      string
	closed    int
	done      chan struct{}
}

func (controller *fakeManagedClaudeController) Submit(_ context.Context, commandID, text string) (claude.Receipt, error) {
	controller.submits++
	controller.commandID, controller.text = commandID, text
	return claude.Receipt{MessageID: commandID, SessionID: controller.sessionID, State: "queued"}, nil
}
func (controller *fakeManagedClaudeController) WaitResult(_ context.Context, commandID string) (claude.Result, error) {
	return claude.Result{MessageID: commandID, SessionID: controller.sessionID, LifecycleState: "completed"}, nil
}
func (controller *fakeManagedClaudeController) Idle() bool                     { return true }
func (controller *fakeManagedClaudeController) WaitIdle(context.Context) error { return nil }
func (controller *fakeManagedClaudeController) SessionID() string              { return controller.sessionID }
func (controller *fakeManagedClaudeController) Done() <-chan struct{}          { return controller.done }
func (controller *fakeManagedClaudeController) Close(context.Context) error {
	controller.closed++
	return nil
}

type fakeClaudePlane struct {
	lifecycle *fakeClaudeEvidence
	sessionID string
	bound     ClaudeController
	closed    int
}

func (plane *fakeClaudePlane) Lifecycle() ProxyLifecycle { return plane.lifecycle }
func (plane *fakeClaudePlane) DriverPath() string        { return "/tmp/teamup-claude-driver.sock" }
func (plane *fakeClaudePlane) Bind(controller ClaudeController) error {
	if controller.SessionID() != plane.sessionID {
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
	return codexproxy.DrainResult{Graceful: true}, nil
}
func (evidence *fakeClaudeEvidence) Close() error { return nil }

type fakeClaudeRuntime struct {
	prepared       int
	opened         int
	launchedNew    int
	launchedResume int
	launches       []*fakeManagedClaudeController
	planes         []*fakeClaudePlane
	bindingID      string
	sessionID      string
	mcpConfig      string
}

func (runtime *fakeClaudeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	runtime.prepared++
	return profile, nil
}
func (runtime *fakeClaudeRuntime) OpenControl(bindingID, sessionID string) (ClaudeControlPlane, error) {
	runtime.opened++
	runtime.bindingID, runtime.sessionID = bindingID, sessionID
	plane := &fakeClaudePlane{
		lifecycle: &fakeClaudeEvidence{binding: bindingID, member: nativeMember, armed: make(chan string, 1)}, sessionID: sessionID,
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
func (runtime *fakeClaudeRuntime) LaunchNew(_ context.Context, _ config.Profile, sessionID, mcpConfig string) (ClaudeController, error) {
	runtime.launchedNew++
	if sessionID != runtime.sessionID || mcpConfig != runtime.mcpConfig {
		return nil, context.Canceled
	}
	controller := &fakeManagedClaudeController{sessionID: sessionID, done: make(chan struct{})}
	runtime.launches = append(runtime.launches, controller)
	return controller, nil
}
func (runtime *fakeClaudeRuntime) LaunchResume(context.Context, config.Profile, string, string) (ClaudeController, error) {
	runtime.launchedResume++
	controller := &fakeManagedClaudeController{sessionID: runtime.sessionID, done: make(chan struct{})}
	runtime.launches = append(runtime.launches, controller)
	return controller, nil
}

func TestClaudeManagerSpawnsExactSessionAndRetainsControl(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(context.Background(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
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
	request := SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-spawn"),
		Input: operations.SpawnInput{ProfileID: "claude"},
	}
	projection := successfulProjection(t, manager.Spawn(context.Background(), request))
	if projection.AdapterID != claude.AdapterID || projection.AdapterVersion != config.ClaudePinnedVersion || projection.SubjectNamespace != claude.SubjectNamespace || projection.MemberID == nil || *projection.MemberID != nativeMember || projection.ControllerState != "ready" || projection.AttachmentState != "online" {
		t.Fatalf("projection=%+v", projection)
	}
	if claudeRuntime.prepared != 1 || claudeRuntime.opened != 1 || claudeRuntime.launchedNew != 1 || len(claudeRuntime.launches) != 1 || claudeRuntime.launches[0].submits != 1 || claudeRuntime.launches[0].text != claudeOnboardingText(claudeRuntime.sessionID) || claudeRuntime.planes[0].bound != claudeRuntime.launches[0] {
		t.Fatalf("runtime=%+v controller=%+v plane=%+v", claudeRuntime, claudeRuntime.launches[0], claudeRuntime.planes[0])
	}
	stored, err := state.Get(context.Background(), projection.BindingID)
	if err != nil || stored.NativeLocator != claudeRuntime.sessionID || stored.MemberID != nativeMember || stored.ActiveCommandID != "" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	if replay := successfulProjection(t, manager.Spawn(context.Background(), request)); replay.BindingID != projection.BindingID || claudeRuntime.launchedNew != 1 {
		t.Fatalf("replay=%+v launches=%d", replay, claudeRuntime.launchedNew)
	}
	if outcome := manager.ConfigureOptions(context.Background(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: projection.BindingID}}); outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" {
		t.Fatalf("Claude configure options=%+v", outcome)
	}
	model := "sonnet"
	if outcome := manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_3123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-configure"),
		Input: operations.ConfigureInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision, Model: &model},
	}); outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" {
		t.Fatalf("Claude configure=%+v", outcome)
	}
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision},
	}))
	if released.ControllerState != "none" || released.AttachmentState != "unknown" || claudeRuntime.launches[0].closed != 1 || claudeRuntime.planes[0].lifecycle.drains != 1 || claudeRuntime.planes[0].closed != 1 {
		t.Fatalf("released=%+v controller=%+v plane=%+v", released, claudeRuntime.launches[0], claudeRuntime.planes[0])
	}
	acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || acquired.ControllerState != "ready" || claudeRuntime.launchedResume != 1 || claudeRuntime.sessionID != stored.NativeLocator || len(claudeRuntime.launches) != 2 || claudeRuntime.launches[1].submits != 1 {
		t.Fatalf("acquired=%+v runtime=%+v", acquired, claudeRuntime)
	}
	if err = manager.CloseOwned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if claudeRuntime.launches[1].closed != 1 || claudeRuntime.planes[1].lifecycle.drains != 1 || claudeRuntime.planes[1].closed != 1 {
		t.Fatalf("controller=%+v plane=%+v", claudeRuntime.launches[1], claudeRuntime.planes[1])
	}
}
