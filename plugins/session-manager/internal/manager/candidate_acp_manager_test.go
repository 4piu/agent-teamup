package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type fakeCandidateACPRuntime struct {
	onLaunch      func(any)
	descriptor    CandidateACPDescriptor
	controllers   []*fakeCopilotController
	bridges       []*fakeCopilotBridge
	nextMember    string
	authenticated int
	configured    int
	configureErr  error
}

func (runtime *fakeCandidateACPRuntime) Descriptor() CandidateACPDescriptor {
	return runtime.descriptor
}
func (runtime *fakeCandidateACPRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}
func (runtime *fakeCandidateACPRuntime) OpenBridge(context.Context, config.Profile) (CopilotBridge, error) {
	member := runtime.nextMember
	if member == "" {
		member = nativeMember
	}
	runtime.nextMember = ""
	bridge := &fakeCopilotBridge{memberID: member, done: make(chan struct{})}
	runtime.bridges = append(runtime.bridges, bridge)
	return bridge, nil
}
func (runtime *fakeCandidateACPRuntime) Launch(context.Context, RegisteredBinding, config.Profile) (CopilotController, error) {
	sessionID := copilotFixtureSession
	if len(runtime.controllers) > 0 {
		sessionID = copilotFixtureSessionTwo
	}
	controller := &fakeCopilotController{sessionID: sessionID, done: make(chan struct{})}
	runtime.controllers = append(runtime.controllers, controller)
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	return controller, nil
}
func (runtime *fakeCandidateACPRuntime) Authenticate(context.Context, CopilotController, acp.Capabilities, config.Profile) error {
	runtime.authenticated++
	return nil
}
func (runtime *fakeCandidateACPRuntime) Configure(ctx context.Context, controller CopilotController, bridge CopilotBridge, profile config.Profile, session acp.Session) (acp.Session, error) {
	runtime.configured++
	if runtime.configureErr != nil {
		return acp.Session{}, runtime.configureErr
	}
	return controller.LoadSession(ctx, profile.Workspace, session.ID, []acp.MCPServer{bridge.MCPServer()})
}

func TestCandidateACPManagerLifecycleForFrozenRoster(t *testing.T) {
	for _, adapter := range []string{config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID} {
		t.Run(adapter, func(t *testing.T) {
			manager, state, runtime := candidateACPManagerFixture(t, adapter, true)
			spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest(adapter + "-spawn"), Input: operations.SpawnInput{HarnessID: "candidate", ProfileID: "candidate"},
			}))
			if spawned.AdapterID != adapter || spawned.MemberID == nil || *spawned.MemberID != nativeMember || runtime.authenticated != 1 || runtime.configured != 1 {
				t.Fatalf("spawned=%+v runtime=%+v", spawned, runtime)
			}
			binding, err := state.Get(context.Background(), spawned.BindingID)
			if err != nil || binding.NativeLocator != copilotFixtureSession || binding.SubjectNamespace != runtime.descriptor.SubjectNamespace {
				t.Fatalf("binding=%+v err=%v", binding, err)
			}
			released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
				CommandID: "cmd_candidate_release", InputDigest: testDigest(adapter + "-release"), Operation: "controller.release",
				Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
			}))
			acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
				CommandID: "cmd_candidate_acquire", InputDigest: testDigest(adapter + "-acquire"), Operation: "controller.acquire",
				Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
			}))
			if acquired.MemberID == nil || *acquired.MemberID != nativeMember || runtime.authenticated != 2 || runtime.configured != 1 || len(runtime.controllers[1].loads) != 1 || runtime.controllers[1].loads[0] != copilotFixtureSession {
				t.Fatalf("acquired=%+v runtime=%+v controller=%+v", acquired, runtime, runtime.controllers[1])
			}
		})
	}
}

func TestCandidateACPManagerEnrollsExactDomainReference(t *testing.T) {
	for _, adapter := range []string{config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID} {
		t.Run(adapter, func(t *testing.T) {
			manager, _, runtime := candidateACPManagerFixture(t, adapter, true)
			reference := copilotFixtureSession
			managed := successfulProjection(t, manager.Enroll(context.Background(), EnrollRequest{
				CommandID: testCommand, InputDigest: testDigest(adapter + "-enroll"),
				Input: operations.EnrollInput{HarnessID: "candidate", ProfileID: "candidate", NativeConversationID: reference},
			}))
			controller := runtime.controllers[0]
			if managed.NativeConversationID == nil || *managed.NativeConversationID != reference || controller.resolveRef != "" || controller.newCalls != 0 || len(controller.loads) != 1 || runtime.configured != 0 {
				t.Fatalf("managed=%+v controller=%+v runtime=%+v", managed, controller, runtime)
			}
		})
	}
}

func TestCandidateACPProfilesRemainDisabledWithoutInjectedRuntime(t *testing.T) {
	manager, state, _ := candidateACPManagerFixture(t, config.GrokAdapterID, false)
	outcome := manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("candidate-disabled"), Input: operations.SpawnInput{HarnessID: "candidate", ProfileID: "candidate"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "setup_required" {
		t.Fatalf("outcome=%+v", outcome)
	}
	if _, found, err := state.Journal(context.Background(), testCommand); err != nil || found {
		t.Fatalf("disabled candidate spawn journal found=%t err=%v", found, err)
	}
}

func TestCandidateACPConfigurationFailureIsOutcomeUnknown(t *testing.T) {
	manager, state, runtime := candidateACPManagerFixture(t, config.GrokAdapterID, true)
	runtime.configureErr = &acp.ControllerError{Operation: "session/set_config_option", Message: "lost response", OutcomeUnknown: true}
	outcome := manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("candidate-config-unknown"), Input: operations.SpawnInput{HarnessID: "candidate", ProfileID: "candidate"},
	})
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" {
		t.Fatalf("outcome=%+v", outcome)
	}
	journal, found, err := state.Journal(context.Background(), testCommand)
	if err != nil || !found {
		t.Fatalf("journal=%+v found=%t err=%v", journal, found, err)
	}
	binding, err := state.Get(context.Background(), journal.BindingID)
	if err != nil || binding.NativeLocator != copilotFixtureSession || binding.EffectiveSettings.ObservedAt != nil {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestCandidateACPUnexpectedControllerAndBridgeLossReconcile(t *testing.T) {
	for _, loss := range []string{"controller", "bridge"} {
		t.Run(loss, func(t *testing.T) {
			manager, state, runtime := candidateACPManagerFixture(t, config.GrokAdapterID, true)
			managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("candidate-loss-" + loss), Input: operations.SpawnInput{HarnessID: "candidate", ProfileID: "candidate"},
			}))
			if loss == "controller" {
				_ = runtime.controllers[0].Close(context.Background())
			} else {
				_ = runtime.bridges[0].Close(context.Background())
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				binding, err := state.Get(context.Background(), managed.BindingID)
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

func TestCandidateACPConstructorRejectsForgedAndDuplicateDescriptors(t *testing.T) {
	manager, state, runtime := candidateACPManagerFixture(t, config.GrokAdapterID, true)
	_ = manager
	document := config.Document{FormatVersion: config.FormatVersion, StatePath: filepath.Join(t.TempDir(), "state.sqlite3"), Profiles: map[string]config.Profile{"candidate": candidateProfile(config.GrokAdapterID, t.TempDir())}}
	forged := *runtime
	forged.descriptor.Label = "forged"
	if _, err := NewAllHarnessManagerWithCandidates(state, document, &fakeRuntime{}, nil, nil, nil, nil, &forged); err == nil {
		t.Fatal("forged candidate descriptor was accepted")
	}
	if _, err := NewAllHarnessManagerWithCandidates(state, document, &fakeRuntime{}, nil, nil, nil, nil, runtime, runtime); err == nil {
		t.Fatal("duplicate candidate runtime was accepted")
	}
}

func candidateACPManagerFixture(t *testing.T, adapter string, enabled bool) (*NativeManager, *store.Store, *fakeCandidateACPRuntime) {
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
	profile := candidateProfile(adapter, t.TempDir())
	document := config.Document{FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"), Profiles: map[string]config.Profile{"candidate": profile}}
	runtime := &fakeCandidateACPRuntime{descriptor: candidateACPDescriptors[adapter]}
	var candidates []CandidateACPRuntime
	if enabled {
		candidates = append(candidates, runtime)
	}
	manager, err := NewAllHarnessManagerWithCandidates(state, document, &fakeRuntime{}, nil, nil, nil, nil, candidates...)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	runtime.onLaunch = fakeProcessLauncher(t, manager)
	return manager, state, runtime
}

func candidateProfile(adapter, workspace string) config.Profile {
	descriptor := candidateACPDescriptors[adapter]
	profile := config.Profile{
		Adapter: adapter, SupportedVersion: descriptor.Version, Workspace: workspace,
		Model: "fixture-model", ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	if adapter == config.QwenAdapterID {
		profile.AuthenticationMethod = "fixture"
	}
	return profile
}

var _ CandidateACPRuntime = (*fakeCandidateACPRuntime)(nil)
