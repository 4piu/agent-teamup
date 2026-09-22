package manager

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const openCodeFixtureSession = "ses_0123456789abcdefghijklmnop"

type fakeOpenCodeController struct {
	done          chan struct{}
	closeOnce     sync.Once
	memberID      string
	created       int
	loaded        []string
	resolved      []string
	attached      []string
	waited        []string
	createErr     error
	waitErr       error
	model         *managedopencode.ModelRef
	observedModel *managedopencode.ModelRef
	workspace     string
}

func (controller *fakeOpenCodeController) CreateSession(_ context.Context, options managedopencode.CreateOptions) (managedopencode.Session, error) {
	controller.created++
	if controller.createErr != nil {
		return managedopencode.Session{}, controller.createErr
	}
	controller.model = options.Model
	return controller.session(openCodeFixtureSession), nil
}
func (controller *fakeOpenCodeController) GetSession(_ context.Context, sessionID string) (managedopencode.Session, error) {
	controller.loaded = append(controller.loaded, sessionID)
	return controller.session(sessionID), nil
}
func (controller *fakeOpenCodeController) ResolveSessionReference(_ context.Context, reference string) (managedopencode.Session, error) {
	controller.resolved = append(controller.resolved, reference)
	wanted, _ := managedopencode.NativeConversationReference(openCodeFixtureSession)
	if reference != wanted {
		return managedopencode.Session{}, &managedopencode.SessionResolutionError{Code: "not_found"}
	}
	return controller.session(openCodeFixtureSession), nil
}
func (controller *fakeOpenCodeController) Attach(_ context.Context, sessionID string) (managedopencode.Attachment, error) {
	controller.attached = append(controller.attached, sessionID)
	return managedopencode.Attachment{MemberID: controller.memberID, NativeSubject: sessionID}, nil
}
func (controller *fakeOpenCodeController) WaitIdle(_ context.Context, sessionID string) error {
	controller.waited = append(controller.waited, sessionID)
	return controller.waitErr
}
func (controller *fakeOpenCodeController) Done() <-chan struct{} { return controller.done }
func (controller *fakeOpenCodeController) Close(context.Context) error {
	controller.closeOnce.Do(func() { close(controller.done) })
	return nil
}
func (controller *fakeOpenCodeController) session(sessionID string) managedopencode.Session {
	model := controller.observedModel
	if model == nil {
		model = controller.model
	}
	if model == nil {
		model = &managedopencode.ModelRef{ProviderID: "provider", ID: "model", Variant: "low"}
	}
	return managedopencode.Session{ID: sessionID, ProjectID: "project", Location: managedopencode.Location{Directory: controller.workspace}, Model: model}
}

type fakeOpenCodeRuntime struct {
	controllers       []*fakeOpenCodeController
	nextMember        string
	createErr         error
	waitErr           error
	nextObservedModel *managedopencode.ModelRef
}

func (runtime *fakeOpenCodeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}
func (runtime *fakeOpenCodeRuntime) Launch(_ context.Context, profile config.Profile) (OpenCodeController, error) {
	member := runtime.nextMember
	if member == "" {
		member = nativeMember
	}
	runtime.nextMember = ""
	controller := &fakeOpenCodeController{
		done: make(chan struct{}), memberID: member, createErr: runtime.createErr,
		waitErr: runtime.waitErr, workspace: profile.Workspace, observedModel: runtime.nextObservedModel,
	}
	runtime.nextObservedModel = nil
	runtime.controllers = append(runtime.controllers, controller)
	return controller, nil
}

func TestOpenCodeSpawnReleaseAndExactAcquire(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-spawn"), Input: operations.SpawnInput{ProfileID: "opencode"},
	}))
	if spawned.AdapterID != managedopencode.AdapterID || spawned.MemberID == nil || *spawned.MemberID != nativeMember || spawned.NativeConversationRef == nil {
		t.Fatalf("spawned=%+v", spawned)
	}
	first := runtime.controllers[0]
	if first.created != 1 || len(first.attached) != 1 || first.attached[0] != openCodeFixtureSession {
		t.Fatalf("first controller=%+v", first)
	}
	binding, err := state.Get(context.Background(), spawned.BindingID)
	if err != nil || binding.NativeLocator != openCodeFixtureSession || binding.ControllerState != "ready" || binding.AttachmentState != "online" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_opencode_release", InputDigest: testDigest("opencode-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	if released.ControllerState != "none" || len(first.waited) != 1 {
		t.Fatalf("released=%+v controller=%+v", released, first)
	}
	select {
	case <-first.done:
	default:
		t.Fatal("released OpenCode service is still running")
	}
	acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_opencode_acquire", InputDigest: testDigest("opencode-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	second := runtime.controllers[1]
	if acquired.ControllerState != "ready" || len(second.loaded) != 1 || second.loaded[0] != openCodeFixtureSession || len(second.attached) != 1 {
		t.Fatalf("acquired=%+v controller=%+v", acquired, second)
	}
}

func TestOpenCodeEnrollResolvesRedactedReferenceAndLoadsExactSession(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	reference, err := managedopencode.NativeConversationReference(openCodeFixtureSession)
	if err != nil {
		t.Fatal(err)
	}
	managed := successfulProjection(t, manager.Enroll(context.Background(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-enroll"),
		Input: operations.EnrollInput{ProfileID: "opencode", NativeConversationRef: reference},
	}))
	controller := runtime.controllers[0]
	if managed.AdapterID != managedopencode.AdapterID || managed.MemberID == nil || *managed.MemberID != nativeMember ||
		len(controller.resolved) != 1 || controller.resolved[0] != reference || len(controller.loaded) != 1 || controller.loaded[0] != openCodeFixtureSession {
		t.Fatalf("managed=%+v controller=%+v", managed, controller)
	}
	binding, err := state.Get(context.Background(), managed.BindingID)
	if err != nil || binding.NativeLocator != openCodeFixtureSession || binding.ControllerState != "ready" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestOpenCodeCreateLossIsUncertainAndClosesService(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	runtime.createErr = context.DeadlineExceeded
	outcome := manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-create-loss"), Input: operations.SpawnInput{ProfileID: "opencode"},
	})
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" {
		t.Fatalf("outcome=%+v", outcome)
	}
	select {
	case <-runtime.controllers[0].done:
	default:
		t.Fatal("uncertain OpenCode service was not closed")
	}
}

func TestOpenCodeSpawnRejectsMismatchedModelReceipt(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	runtime.nextObservedModel = &managedopencode.ModelRef{ProviderID: "provider", ID: "other", Variant: "low"}
	outcome := manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-model-mismatch"), Input: operations.SpawnInput{ProfileID: "opencode"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "unsupported_configuration" {
		t.Fatalf("outcome=%+v", outcome)
	}
}

func TestOpenCodeAcquireRejectsDifferentMember(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-member-spawn"), Input: operations.SpawnInput{ProfileID: "opencode"},
	}))
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_opencode_member_release", InputDigest: testDigest("opencode-member-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	runtime.nextMember = nativeMember2
	outcome := manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_opencode_member_acquire", InputDigest: testDigest("opencode-member-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	})
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" {
		t.Fatalf("outcome=%+v", outcome)
	}
}

func TestOpenCodeUnexpectedServiceExitReconciles(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-exit"), Input: operations.SpawnInput{ProfileID: "opencode"},
	}))
	_ = runtime.controllers[0].Close(context.Background())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		binding, err := state.Get(context.Background(), spawned.BindingID)
		if err == nil && binding.ControllerState == "none" && binding.AttachmentState == "unknown" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	binding, _ := state.Get(context.Background(), spawned.BindingID)
	t.Fatalf("unexpected exit was not reconciled: %+v", binding)
}

func openCodeManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeOpenCodeRuntime) {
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
		Profiles: map[string]config.Profile{"opencode": {
			Adapter: config.OpenCodeAdapterID, SupportedVersion: config.OpenCodePinnedVersion,
			Workspace: t.TempDir(), Model: "provider/model", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	runtime := &fakeOpenCodeRuntime{}
	manager, err := NewAllHarnessManager(state, document, &fakeRuntime{}, nil, nil, runtime)
	if err != nil {
		t.Fatal(err)
	}
	return manager, state, runtime
}

var _ OpenCodeRuntime = (*fakeOpenCodeRuntime)(nil)
