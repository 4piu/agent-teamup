package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const (
	nativeThread  = "00000000-0000-7000-8000-000000000002"
	nativeTurn    = "00000000-0000-7000-8000-000000000003"
	nativeMember  = "mem_00000000000000000000000000"
	nativeAccount = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
)

type fakeNativeController struct {
	mu              sync.Mutex
	profile         config.Profile
	correlation     string
	startErr        error
	resumeErr       error
	readStatus      string
	readStatuses    []string
	readCalls       int
	closed          int
	startCalls      int
	resumeCalls     int
	onboardingCalls int
}

func (controller *fakeNativeController) Preflight(context.Context, codex.PreflightOptions) (codex.PreflightObservation, error) {
	return codex.PreflightObservation{HookTrusted: true, AccountContext: nativeAccount, ModelAvailable: true}, nil
}
func (controller *fakeNativeController) Start(_ context.Context, options codex.StartOptions) (codex.ControllerObservation, error) {
	controller.startCalls++
	if controller.startErr != nil {
		return codex.ControllerObservation{}, controller.startErr
	}
	controller.profile = config.Profile{Workspace: options.CWD, Model: options.Model, ReasoningEffort: options.ReasoningEffort, Sandbox: options.Sandbox}
	return controller.observation(), nil
}
func (controller *fakeNativeController) Resume(_ context.Context, options codex.ResumeOptions) (codex.ControllerObservation, error) {
	controller.resumeCalls++
	if controller.resumeErr != nil {
		return codex.ControllerObservation{}, controller.resumeErr
	}
	if options.ThreadID != nativeThread {
		return codex.ControllerObservation{}, errors.New("wrong thread")
	}
	controller.profile = config.Profile{Workspace: options.CWD, Model: options.Model, ReasoningEffort: options.ReasoningEffort, Sandbox: options.Sandbox}
	return controller.observation(), nil
}
func (controller *fakeNativeController) StartOnboarding(_ context.Context, threadID, correlation, _ string) (codex.Turn, error) {
	controller.onboardingCalls++
	if threadID != nativeThread {
		return codex.Turn{}, errors.New("wrong thread")
	}
	controller.mu.Lock()
	controller.correlation = correlation
	controller.mu.Unlock()
	return codex.Turn{ID: nativeTurn, Status: "inProgress"}, nil
}
func (controller *fakeNativeController) WaitTurnTerminal(context.Context, string, string) (codex.Turn, error) {
	return codex.Turn{ID: nativeTurn, Status: "completed"}, nil
}
func (controller *fakeNativeController) Read(_ context.Context, threadID string, includeTurns bool) (codex.Thread, error) {
	controller.mu.Lock()
	correlation := controller.correlation
	controller.mu.Unlock()
	status := controller.readStatus
	if controller.readCalls < len(controller.readStatuses) {
		status = controller.readStatuses[controller.readCalls]
	}
	controller.readCalls++
	if status == "" {
		status = "idle"
	}
	thread := codex.Thread{ID: threadID, SessionID: threadID, CLIVersion: codex.PinnedVersion, CWD: controller.profile.Workspace, Source: "appServer", Status: codex.ThreadStatus{Type: status}}
	if includeTurns {
		items, _ := json.Marshal([]map[string]any{{"type": "userMessage", "clientId": correlation}})
		thread.Turns = []codex.Turn{{ID: nativeTurn, Status: "completed", Items: items}}
	}
	return thread, nil
}
func (controller *fakeNativeController) Close(context.Context) error { controller.closed++; return nil }
func (controller *fakeNativeController) observation() codex.ControllerObservation {
	effort := controller.profile.ReasoningEffort
	return codex.ControllerObservation{
		Thread: codex.Thread{ID: nativeThread, SessionID: nativeThread, CLIVersion: codex.PinnedVersion, CWD: controller.profile.Workspace, Source: "appServer", Status: codex.ThreadStatus{Type: "idle"}},
		CWD:    controller.profile.Workspace, Model: controller.profile.Model, ReasoningEffort: &effort,
		Sandbox: controller.profile.Sandbox, SandboxPolicy: codex.SandboxObservation{Type: "dangerFullAccess"}, ApprovalPolicy: "never",
	}
}

type fakeEvidence struct {
	binding, thread, member string
	drains                  int
	drainGraceful           *bool
	drainErr                error
}

func (evidence *fakeEvidence) Path() string                        { return "/tmp/teamup-manager-evidence.sock" }
func (evidence *fakeEvidence) WaitConnected(context.Context) error { return nil }
func (evidence *fakeEvidence) ArmContext(_ context.Context, thread string) error {
	evidence.thread = thread
	return nil
}
func (evidence *fakeEvidence) AwaitAttach(context.Context) (codexproxy.AttachEvidence, error) {
	return codexproxy.AttachEvidence{Version: 1, BindingID: evidence.binding, ThreadID: evidence.thread, NativeSubject: evidence.thread, MemberID: evidence.member}, nil
}
func (evidence *fakeEvidence) Drain(context.Context) (codexproxy.DrainResult, error) {
	evidence.drains++
	graceful := true
	if evidence.drainGraceful != nil {
		graceful = *evidence.drainGraceful
	}
	return codexproxy.DrainResult{Graceful: graceful}, evidence.drainErr
}
func (evidence *fakeEvidence) Close() error { return nil }

type fakeRuntime struct {
	mu          sync.Mutex
	controllers []*fakeNativeController
	lifecycles  []*fakeEvidence
	launched    int
	member      string
}

func (runtime *fakeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}
func (runtime *fakeRuntime) Launch(context.Context, config.Profile) (CodexController, error) {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	controller := &fakeNativeController{}
	if runtime.launched < len(runtime.controllers) {
		controller = runtime.controllers[runtime.launched]
	} else {
		runtime.controllers = append(runtime.controllers, controller)
	}
	runtime.launched++
	return controller, nil
}
func (runtime *fakeRuntime) ListenLifecycle(binding string) (ProxyLifecycle, func() error, error) {
	member := runtime.member
	if member == "" {
		member = nativeMember
	}
	lifecycle := &fakeEvidence{binding: binding, member: member}
	runtime.lifecycles = append(runtime.lifecycles, lifecycle)
	return lifecycle, func() error { return nil }, nil
}
func (runtime *fakeRuntime) ProxyConfig(config.Profile, string, string) (map[string]any, error) {
	return map[string]any{"mcp_servers": map[string]any{"teamup": map[string]any{"command": "/fixture"}}}, nil
}

func TestNativeManagerSpawnReplayReleaseAndAcquireExactBinding(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("spawn"), Input: operations.SpawnInput{ProfileID: "default"}}
	created := manager.Spawn(context.Background(), spawn)
	projection := successfulProjection(t, created)
	if projection.NativeConversationRef == nil || projection.MemberID == nil || *projection.MemberID != nativeMember || projection.ControllerState != "ready" {
		t.Fatalf("spawn projection=%+v", projection)
	}
	if replayed := manager.Spawn(context.Background(), spawn); replayed.Terminal != "succeeded" || runtime.launched != 1 {
		t.Fatalf("spawn replay=%+v launches=%d", replayed, runtime.launched)
	}
	runtime.controllers[0].readStatuses = []string{"idle", "active", "idle"}
	runtime.controllers[0].readCalls = 0

	release := MutationRequest{CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision}}
	released := successfulProjection(t, manager.Mutate(context.Background(), release))
	if released.ControllerState != "none" || released.AttachmentState != "unknown" || runtime.controllers[0].closed != 1 || runtime.controllers[0].readCalls < 3 || runtime.lifecycles[0].drains != 1 {
		t.Fatalf("released=%+v controller=%+v", released, runtime.controllers[0])
	}
	if replayed := manager.Mutate(context.Background(), release); replayed.Terminal != "succeeded" || runtime.controllers[0].closed != 1 {
		t.Fatalf("release replay=%+v close=%d", replayed, runtime.controllers[0].closed)
	}

	acquire := MutationRequest{CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: released.Revision}}
	acquired := successfulProjection(t, manager.Mutate(context.Background(), acquire))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || acquired.ControllerState != "ready" || runtime.launched != 2 || runtime.controllers[1].resumeCalls != 1 {
		t.Fatalf("acquired=%+v launches=%d resume=%d", acquired, runtime.launched, runtime.controllers[1].resumeCalls)
	}
	stored, err := state.Get(context.Background(), projection.BindingID)
	if err != nil || stored.NativeLocator != nativeThread || stored.ActiveCommandID != "" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
}

func TestNativeManagerDoesNotReplayUncertainThreadStart(t *testing.T) {
	uncertain := &codex.ControllerError{Kind: codex.ErrorTransport, Method: "thread/start", Message: "lost response", OutcomeUnknown: true}
	manager, state, runtime := nativeManagerFixture(t)
	runtime.controllers = []*fakeNativeController{{startErr: uncertain}}
	request := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("unknown"), Input: operations.SpawnInput{ProfileID: "default"}}
	first := manager.Spawn(context.Background(), request)
	if first.Terminal != "outcome_unknown" || first.Code != "state_unknown" || runtime.launched != 1 {
		t.Fatalf("first=%+v launches=%d", first, runtime.launched)
	}
	second := manager.Spawn(context.Background(), request)
	if second.Terminal != "outcome_unknown" || runtime.launched != 1 {
		t.Fatalf("replay=%+v launches=%d", second, runtime.launched)
	}
	binding, err := state.GetByOrigin(context.Background(), request.CommandID)
	if err != nil || binding.ControllerState != "unknown" || binding.ActiveCommandID != "" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestAcquireMapsOnlyPinnedActiveWriterToBusy(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("busy-spawn"), Input: operations.SpawnInput{ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(context.Background(), spawn))
	release := MutationRequest{CommandID: "cmd_5123456789abcdefghjkmnpqrs", InputDigest: testDigest("busy-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}
	released := successfulProjection(t, manager.Mutate(context.Background(), release))
	runtime.controllers = append(runtime.controllers, &fakeNativeController{resumeErr: &codex.ControllerError{
		Kind: codex.ErrorBusy, Method: "thread/resume", Message: "thread already has an active writer", DefiniteNoEffect: true,
	}})
	request := MutationRequest{CommandID: "cmd_6123456789abcdefghjkmnpqrs", InputDigest: testDigest("busy-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}}
	outcome := manager.Mutate(context.Background(), request)
	if outcome.Terminal != "failed" || outcome.Code != "busy" || runtime.launched != 2 {
		t.Fatalf("busy outcome=%+v launches=%d", outcome, runtime.launched)
	}
	if replay := manager.Mutate(context.Background(), request); replay.Terminal != "failed" || replay.Code != "busy" || runtime.launched != 2 {
		t.Fatalf("busy replay=%+v launches=%d", replay, runtime.launched)
	}
}

func TestReleasePreservesOwnedControllerWhenDrainIsUncertain(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("drain-spawn"), Input: operations.SpawnInput{ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(context.Background(), spawn))
	forced := false
	runtime.lifecycles[0].drainGraceful = &forced
	release := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("drain-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}
	outcome := manager.Mutate(context.Background(), release)
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" || runtime.controllers[0].closed != 0 {
		t.Fatalf("release=%+v closed=%d", outcome, runtime.controllers[0].closed)
	}
	manager.mu.Lock()
	control := manager.controls[managed.BindingID]
	manager.mu.Unlock()
	stored, err := state.Get(context.Background(), managed.BindingID)
	if control == nil || err != nil || stored.ControllerState != "unknown" || stored.ActiveCommandID != "" {
		t.Fatalf("control=%v stored=%+v err=%v", control != nil, stored, err)
	}
}

func TestRestartReconciliationNeverResumesAndUsesRecordedPhase(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("restart-spawn"), Input: operations.SpawnInput{ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(context.Background(), spawn))
	if _, _, _, err := state.Reserve(context.Background(), store.MutationRequest{
		CommandID: "cmd_3123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-release"),
		BindingID: managed.BindingID, Operation: "controller.release", ExpectedRevision: managed.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.CloseOwned(context.Background()); err != nil {
		t.Fatal(err)
	}
	profile := manager.config.Profiles["default"]
	snapshot, err := encodeProfileSnapshot(profile, nativeAccount)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = state.CreateSpawn(context.Background(), store.SpawnRequest{
		CommandID: "cmd_4123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-reserved"),
		ProfileID: "default", AdapterID: config.CodexAdapterID, AdapterVersion: config.CodexPinnedVersion,
		SubjectNamespace: codexSubjectNamespace, Workspace: profile.Workspace, ProfileSnapshot: snapshot,
	}); err != nil {
		t.Fatal(err)
	}
	if err = manager.ReconcileRestart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if runtime.launched != 1 {
		t.Fatalf("restart launched native controller: %d", runtime.launched)
	}
	released, err := state.Get(context.Background(), managed.BindingID)
	if err != nil || released.ControllerState != "none" || released.TurnState != "idle" {
		t.Fatalf("released=%+v err=%v", released, err)
	}
	failed, err := state.GetByOrigin(context.Background(), "cmd_4123456789abcdefghjkmnpqrs")
	if err != nil || failed.BindingState != "failed" || failed.ControllerState != "none" {
		t.Fatalf("pre-effect spawn=%+v err=%v", failed, err)
	}
}

func nativeManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeRuntime) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(context.Background(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	workspace := t.TempDir()
	document := config.Document{FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"), Profiles: map[string]config.Profile{
		"default": {Adapter: config.CodexAdapterID, SupportedVersion: config.CodexPinnedVersion, Workspace: workspace, Model: "fixture-model", ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never"},
	}}
	runtime := &fakeRuntime{}
	manager, err := NewNativeManager(state, document, runtime)
	if err != nil {
		t.Fatal(err)
	}
	return manager, state, runtime
}

func successfulProjection(t *testing.T, outcome service.Outcome) store.PublicBinding {
	t.Helper()
	if outcome.Terminal != "succeeded" {
		t.Fatalf("outcome=%+v", outcome)
	}
	projection, ok := outcome.Result.(store.PublicBinding)
	if !ok {
		t.Fatalf("result type=%T value=%+v", outcome.Result, outcome.Result)
	}
	return projection
}

func testDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
