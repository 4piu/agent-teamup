package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	fakeProcess
	// prompts are the direct messages queued on this server.
	prompts   []fakePrompt
	promptErr error
	// promptErrs are answered first, one per call, before promptErr.
	promptErrs        []error
	done              chan struct{}
	closeOnce         sync.Once
	memberID          string
	attachErr         error
	created           int
	createdSession    string
	loaded            []string
	moved             []string
	attached          []string
	waited            []string
	createErr         error
	waitErr           error
	model             *managedopencode.ModelRef
	observedModel     *managedopencode.ModelRef
	models            []managedopencode.ModelOption
	active            bool
	switched          []managedopencode.ModelRef
	listErr           error
	activeErr         error
	switchErr         error
	workspace         string
	sessionDirectory  string
	pendingMove       string
	moveErr           error
	moveEffectOnError bool
	moveStaysOld      bool
	echoNativeDefault bool
	drainFn           func(context.Context, string) error
	releaseEvents     []string
	sessionList       func(*string) (managedopencode.SessionListPage, error)
}

func (controller *fakeOpenCodeController) ListSessions(_ context.Context, cursor *string) (managedopencode.SessionListPage, error) {
	if controller.sessionList == nil {
		return managedopencode.SessionListPage{Sessions: []managedopencode.SessionSummary{}}, nil
	}
	return controller.sessionList(cursor)
}

func (controller *fakeOpenCodeController) CreateSession(_ context.Context, options managedopencode.CreateOptions) (managedopencode.Session, error) {
	controller.created++
	if controller.createErr != nil {
		return managedopencode.Session{}, controller.createErr
	}
	controller.model = options.Model
	id := controller.createdSession
	if id == "" {
		id = openCodeFixtureSession
	}
	return controller.session(id), nil
}
func (controller *fakeOpenCodeController) GetSession(_ context.Context, sessionID string) (managedopencode.Session, error) {
	controller.loaded = append(controller.loaded, sessionID)
	if sessionID != openCodeFixtureSession && sessionID != controller.createdSession {
		return managedopencode.Session{}, managedopencode.ErrSessionNotFound
	}
	return controller.session(sessionID), nil
}
func (controller *fakeOpenCodeController) MoveSession(_ context.Context, sessionID, directory string) error {
	if sessionID != openCodeFixtureSession {
		return managedopencode.ErrSessionNotFound
	}
	controller.moved = append(controller.moved, directory)
	if !controller.moveStaysOld && (controller.moveErr == nil || controller.moveEffectOnError) {
		controller.pendingMove = directory
	}
	return controller.moveErr
}
func (controller *fakeOpenCodeController) ListModels(context.Context) ([]managedopencode.ModelOption, error) {
	if controller.models == nil {
		return []managedopencode.ModelOption{
			{Model: "provider/model", DisplayName: "Fixture", Variants: []string{"low"}},
			{Model: "provider/plain", DisplayName: "Plain"},
		}, controller.listErr
	}
	return append([]managedopencode.ModelOption(nil), controller.models...), controller.listErr
}
func (controller *fakeOpenCodeController) Attach(_ context.Context, sessionID string) (managedopencode.Attachment, error) {
	controller.attached = append(controller.attached, sessionID)
	if controller.attachErr != nil {
		return managedopencode.Attachment{}, controller.attachErr
	}
	return managedopencode.Attachment{MemberID: controller.memberID, NativeSubject: sessionID}, nil
}
func (controller *fakeOpenCodeController) WaitIdle(_ context.Context, sessionID string) error {
	controller.releaseEvents = append(controller.releaseEvents, "idle")
	controller.waited = append(controller.waited, sessionID)
	if controller.waitErr == nil && controller.pendingMove != "" {
		controller.sessionDirectory = controller.pendingMove
		controller.pendingMove = ""
	}
	return controller.waitErr
}
func (controller *fakeOpenCodeController) DrainManaged(ctx context.Context, sessionID string) error {
	controller.releaseEvents = append(controller.releaseEvents, "drain")
	if controller.drainFn != nil {
		return controller.drainFn(ctx, sessionID)
	}
	return nil
}
func (controller *fakeOpenCodeController) SessionActive(context.Context, string) (bool, error) {
	return controller.active, controller.activeErr
}
func (controller *fakeOpenCodeController) SwitchModel(_ context.Context, sessionID string, model managedopencode.ModelRef) (managedopencode.Session, error) {
	controller.switched = append(controller.switched, model)
	if controller.switchErr != nil {
		return managedopencode.Session{}, controller.switchErr
	}
	controller.model = &model
	observed := model
	if controller.echoNativeDefault && observed.Variant == "" {
		observed.Variant = "default"
	}
	controller.observedModel = &observed
	return controller.session(sessionID), nil
}
func (controller *fakeOpenCodeController) Done() <-chan struct{} { return controller.done }
func (controller *fakeOpenCodeController) Close(context.Context) error {
	controller.closeOnce.Do(func() {
		controller.releaseEvents = append(controller.releaseEvents, "close")
		close(controller.done)
	})
	controller.processClosed()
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
	directory := controller.sessionDirectory
	if directory == "" {
		directory = controller.workspace
	}
	return managedopencode.Session{ID: sessionID, ProjectID: "project", Location: managedopencode.Location{Directory: directory}, Model: model}
}

type fakeOpenCodeRuntime struct {
	onLaunch             func(any)
	controllers          []*fakeOpenCodeController
	nextMember           string
	createErr            error
	waitErr              error
	nextObservedModel    *managedopencode.ModelRef
	models               []managedopencode.ModelOption
	active               bool
	switchErr            error
	nextSessionDirectory string
	moveErr              error
	moveEffectOnError    bool
	moveStaysOld         bool
	attachErr            error
	sessionList          func(*string) (managedopencode.SessionListPage, error)
}

func (runtime *fakeOpenCodeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}

func (runtime *fakeOpenCodeRuntime) Launch(_ context.Context, authority RegisteredBinding, profile config.Profile) (OpenCodeController, error) {
	member := runtime.nextMember
	if member == "" {
		member = nativeMember
	}
	runtime.nextMember = ""
	controller := &fakeOpenCodeController{
		done: make(chan struct{}), memberID: member, createErr: runtime.createErr,
		waitErr: runtime.waitErr, workspace: profile.Workspace, observedModel: runtime.nextObservedModel,
		models: append([]managedopencode.ModelOption(nil), runtime.models...), active: runtime.active, switchErr: runtime.switchErr,
		sessionDirectory: runtime.nextSessionDirectory, moveErr: runtime.moveErr,
		moveEffectOnError: runtime.moveEffectOnError, moveStaysOld: runtime.moveStaysOld,
		sessionList: runtime.sessionList, attachErr: runtime.attachErr,
	}
	runtime.nextObservedModel = nil
	runtime.nextSessionDirectory = ""
	runtime.controllers = append(runtime.controllers, controller)
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	return controller, nil
}

func (r *fakeOpenCodeRuntime) LaunchProbe(ctx context.Context, p config.Profile) (OpenCodeCatalogProbe, error) {
	c, err := r.Launch(ctx, testRegisteredBinding(), p)
	if c == nil {
		return nil, err
	}
	return &openCodeCatalogProbe{c}, err
}

func TestOpenCodeSpawnReleaseAndExactAcquire(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	if spawned.AdapterID != managedopencode.AdapterID || spawned.MemberID == nil || *spawned.MemberID != nativeMember || spawned.NativeConversationID == nil {
		t.Fatalf("spawned=%+v", spawned)
	}
	first := runtime.controllers[0]
	if first.created != 1 || len(first.attached) != 1 || first.attached[0] != openCodeFixtureSession {
		t.Fatalf("first controller=%+v", first)
	}
	binding, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || binding.NativeLocator != openCodeFixtureSession || binding.ControllerState != "ready" || binding.AttachmentState != "online" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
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
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_acquire", InputDigest: testDigest("opencode-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	second := runtime.controllers[1]
	if acquired.ControllerState != "ready" || len(second.loaded) != 1 || second.loaded[0] != openCodeFixtureSession || len(second.moved) != 0 || len(second.attached) != 1 {
		t.Fatalf("acquired=%+v controller=%+v", acquired, second)
	}
}

func TestOpenCodeAcquireMovesExactSessionBeforeAttachment(t *testing.T) {
	for _, test := range []struct {
		name              string
		moveErr           error
		moveEffectOnError bool
		moveStaysOld      bool
		waitErr           error
		wantSuccess       bool
	}{
		{name: "verified move", wantSuccess: true},
		{name: "lost move response but verified", moveErr: context.DeadlineExceeded, moveEffectOnError: true, wantSuccess: true},
		{name: "accepted but old directory remains", moveStaysOld: true},
		{name: "move rejected", moveErr: errors.New("native move unavailable")},
		{name: "move did not settle", waitErr: context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, state, runtime := openCodeManagerFixture(t)
			spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest(test.name + "-spawn"),
				Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
			}))
			released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
				CommandID: "cmd_opencode_move_release", InputDigest: testDigest(test.name + "-release"),
				Operation: "controller.release", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
			}))
			runtime.nextSessionDirectory = "/old/opencode-workspace"
			runtime.moveErr = test.moveErr
			runtime.moveEffectOnError = test.moveEffectOnError
			runtime.moveStaysOld = test.moveStaysOld
			runtime.waitErr = test.waitErr
			outcome := manager.Mutate(authorizedContext(), MutationRequest{
				CommandID: "cmd_opencode_move_acquire", InputDigest: testDigest(test.name + "-acquire"),
				Operation: "controller.acquire", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
			})
			controller := runtime.controllers[1]
			if len(controller.moved) != 1 || controller.moved[0] != manager.config.Workspace {
				t.Fatalf("native move targets=%q want=%q", controller.moved, manager.config.Workspace)
			}
			if test.wantSuccess {
				acquired := successfulProjection(t, outcome)
				if acquired.BindingID != spawned.BindingID || acquired.NativeConversationID == nil || *acquired.NativeConversationID != openCodeFixtureSession ||
					controller.sessionDirectory != manager.config.Workspace || len(controller.attached) != 1 || len(controller.waited) != 1 {
					t.Fatalf("acquired=%+v controller=%+v", acquired, controller)
				}
				return
			}
			if outcome.Terminal != "outcome_unknown" || outcome.Code != "context_mismatch" || len(controller.attached) != 0 {
				t.Fatalf("unsafe native move was attached: outcome=%+v controller=%+v", outcome, controller)
			}
			binding, err := state.Get(authorizedContext(), spawned.BindingID)
			if err != nil || binding.NativeLocator != openCodeFixtureSession || binding.ConversationState != "unavailable" {
				t.Fatalf("failed move lost pinned identity: binding=%+v err=%v", binding, err)
			}
		})
	}
}

func TestOpenCodeEnrollResolvesRedactedReferenceAndLoadsExactSession(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	reference := openCodeFixtureSession
	managed := successfulProjection(t, manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-enroll"),
		Input: operations.EnrollInput{HarnessID: "opencode", ProfileID: "opencode", NativeConversationID: reference},
	}))
	controller := runtime.controllers[0]
	if managed.AdapterID != managedopencode.AdapterID || managed.MemberID == nil || *managed.MemberID != nativeMember ||
		len(controller.loaded) != 2 || controller.loaded[0] != openCodeFixtureSession || controller.loaded[1] != openCodeFixtureSession {
		t.Fatalf("managed=%+v controller=%+v", managed, controller)
	}
	binding, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || binding.NativeLocator != openCodeFixtureSession || binding.ControllerState != "ready" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestOpenCodeEnrollMissingExactIDDoesNotCreate(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	outcome := manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-missing-exact"),
		Input: operations.EnrollInput{HarnessID: "opencode", ProfileID: "opencode", NativeConversationID: "ses_aaaaaaaaaaaaaaaa"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" || len(runtime.controllers) != 1 || runtime.controllers[0].created != 0 || len(runtime.controllers[0].attached) != 0 {
		t.Fatalf("missing exact ID caused native effect: outcome=%+v controllers=%+v", outcome, runtime.controllers)
	}
	if _, err := state.GetByOrigin(authorizedContext(), testCommand); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing ID created a binding: %v", err)
	}
}

func TestOpenCodeEnrollMalformedIDFailsBeforeNativeLaunch(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	outcome := manager.Enroll(authorizedContext(), EnrollRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-malformed-exact"),
		Input: operations.EnrollInput{HarnessID: "opencode", ProfileID: "opencode", NativeConversationID: "not-an-opencode-session"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" || len(runtime.controllers) != 0 {
		t.Fatalf("malformed enrollment=%+v controllers=%+v", outcome, runtime.controllers)
	}
	if _, err := state.GetByOrigin(authorizedContext(), testCommand); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("malformed ID created a binding: %v", err)
	}
}

func TestOpenCodeCreateLossIsUncertainAndClosesService(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	runtime.createErr = context.DeadlineExceeded
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-create-loss"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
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
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-model-mismatch"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "unsupported_configuration" {
		t.Fatalf("outcome=%+v", outcome)
	}
}

func TestOpenCodeAcquireRejectsDifferentMember(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-member-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_member_release", InputDigest: testDigest("opencode-member-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	runtime.nextMember = nativeMember2
	outcome := manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_member_acquire", InputDigest: testDigest("opencode-member-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	})
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" {
		t.Fatalf("outcome=%+v", outcome)
	}
}

func TestOpenCodeUnexpectedServiceExitReconciles(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-exit"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	_ = runtime.controllers[0].Close(authorizedContext())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		binding, err := state.Get(authorizedContext(), spawned.BindingID)
		if err == nil && binding.ControllerState == "none" && binding.AttachmentState == "unknown" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	binding, _ := state.Get(authorizedContext(), spawned.BindingID)
	t.Fatalf("unexpected exit was not reconciled: %+v", binding)
}

func TestOpenCodeConfigureOptionsAndSwitchPreserveIdentity(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	runtime.models = []managedopencode.ModelOption{
		{Model: "provider/model", DisplayName: "Original", Variants: []string{"low", "high"}},
		{Model: "provider/nested/model", DisplayName: "Nested", Variants: []string{"medium", "high"}},
		{Model: "provider/plain", DisplayName: "Plain"},
	}
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-configure-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	optionsOutcome := manager.ConfigureOptions(authorizedContext(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: spawned.BindingID}})
	options, ok := optionsOutcome.Result.(operations.ConfigurationOptionsResult)
	if optionsOutcome.Terminal != "succeeded" || !ok || len(options.Models) != 3 || options.Models[0].DefaultReasoningEffort != nil || options.Effective.Model == nil || *options.Effective.Model != "provider/model" {
		t.Fatalf("options=%+v outcome=%+v", options, optionsOutcome)
	}
	model, effort := "provider/nested/model", "medium"
	configured := successfulProjection(t, manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_configure", InputDigest: testDigest("opencode-configure"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision, Model: &model, ReasoningEffort: &effort},
	}))
	controller := runtime.controllers[0]
	if configured.MemberID == nil || spawned.MemberID == nil || *configured.MemberID != *spawned.MemberID ||
		configured.NativeConversationID == nil || spawned.NativeConversationID == nil || *configured.NativeConversationID != *spawned.NativeConversationID ||
		len(controller.switched) != 1 || controller.switched[0].ProviderID != "provider" || controller.switched[0].ID != "nested/model" || controller.switched[0].Variant != "medium" {
		t.Fatalf("spawned=%+v configured=%+v switches=%+v", spawned, configured, controller.switched)
	}
	binding, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || binding.NativeLocator != openCodeFixtureSession || binding.RequestedSettings.Model == nil || *binding.RequestedSettings.Model != model ||
		binding.RequestedSettings.ReasoningEffort == nil || *binding.RequestedSettings.ReasoningEffort != effort {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestOpenCodeConfigureVariantlessModelAndActiveTurn(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	runtime.models = []managedopencode.ModelOption{
		{Model: "provider/model", DisplayName: "Original", Variants: []string{"low"}},
		{Model: "provider/plain", DisplayName: "Plain"},
	}
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-plain-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	plain := "provider/plain"
	configured := successfulProjection(t, manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_plain", InputDigest: testDigest("opencode-plain"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision, Model: &plain},
	}))
	if configured.RequestedSettings.ReasoningEffort != nil || configured.EffectiveSettings.ReasoningEffort != nil || runtime.controllers[0].switched[0].Variant != "" {
		t.Fatalf("configured=%+v switches=%+v", configured, runtime.controllers[0].switched)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_plain_release", InputDigest: testDigest("opencode-plain-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: configured.BindingID, ExpectedRevision: configured.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_plain_acquire", InputDigest: testDigest("opencode-plain-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: configured.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.MemberID == nil || configured.MemberID == nil || *acquired.MemberID != *configured.MemberID || acquired.RequestedSettings.ReasoningEffort != nil {
		t.Fatalf("configured=%+v acquired=%+v", configured, acquired)
	}

	manager2, _, runtime2 := openCodeManagerFixture(t)
	runtime2.models = runtime.models
	spawned2 := successfulProjection(t, manager2.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-active-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	runtime2.controllers[0].active = true
	high := "low"
	outcome := manager2.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_active", InputDigest: testDigest("opencode-active"),
		Input: operations.ConfigureInput{BindingID: spawned2.BindingID, ExpectedRevision: spawned2.Revision, ReasoningEffort: &high},
	})
	if outcome.Terminal != "failed" || outcome.Code != "turn_active" || len(runtime2.controllers[0].switched) != 0 {
		t.Fatalf("outcome=%+v switches=%+v", outcome, runtime2.controllers[0].switched)
	}
}

// D5: Default (no variant) is valid for every model. A model change that keeps the current effort falls back to Default
// when the target model does not list that level, rather than refusing; a named level that is not listed still refuses.
func TestOpenCodeConfigureFallsBackToDefaultWhenModelDoesNotShareCurrentVariant(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	runtime.models = []managedopencode.ModelOption{
		{Model: "provider/model", DisplayName: "Original", Variants: []string{"low"}},
		{Model: "provider/other", DisplayName: "Other", Variants: []string{"high"}},
		{Model: "provider/plain", DisplayName: "Plain"},
	}
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-variant-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	other := "provider/other"
	changed := successfulProjection(t, manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_variant", InputDigest: testDigest("opencode-variant"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision, Model: &other},
	}))
	switches := runtime.controllers[0].switched
	if len(switches) != 1 || switches[0].ID != "other" || switches[0].Variant != "" || changed.RequestedSettings.ReasoningEffort != nil {
		t.Fatalf("a model change did not fall back to Default: %+v switches=%+v", changed.RequestedSettings, switches)
	}
	// A named level the model does not list is still refused.
	unlisted := "low"
	refused := manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_variant_unlisted", InputDigest: testDigest("opencode-variant-unlisted"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: changed.Revision, ReasoningEffort: &unlisted},
	})
	if refused.Terminal != "failed" || refused.Code != "unsupported_configuration" {
		t.Fatalf("an unlisted level was accepted: %+v", refused)
	}
	// A model with no named variant is usable with Default, and refuses a named level.
	plain := "provider/plain"
	empty := ""
	runtime.controllers[0].echoNativeDefault = true
	toPlain := successfulProjection(t, manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_variant_plain", InputDigest: testDigest("opencode-variant-plain"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: changed.Revision, Model: &plain, ReasoningEffort: &empty},
	}))
	if toPlain.RequestedSettings.ReasoningEffort != nil || toPlain.EffectiveSettings.ReasoningEffort != nil {
		t.Fatalf("Default was not kept for a model without variants: requested=%+v effective=%+v", toPlain.RequestedSettings, toPlain.EffectiveSettings)
	}
	high := "high"
	named := manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_variant_named", InputDigest: testDigest("opencode-variant-named"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: toPlain.Revision, ReasoningEffort: &high},
	})
	if named.Terminal != "failed" || named.Code != "unsupported_configuration" {
		t.Fatalf("a named level on a model without variants was accepted: %+v", named)
	}
}

// D5 at spawn: Default is accepted for a model that lists variants too.
func TestOpenCodeSpawnAcceptsDefaultForAModelWithVariants(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	runtime.models = []managedopencode.ModelOption{{Model: "provider/model", DisplayName: "M", Variants: []string{"low", "high"}}}
	profile := manager.config.Profiles["opencode"]
	profile.Model = "provider/model"
	profile.ReasoningEffort = ""
	manager.config.Profiles["opencode"] = profile
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-default-with-variants"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	if spawned.RequestedSettings.ReasoningEffort != nil || runtime.controllers[0].model == nil || runtime.controllers[0].model.Variant != "" {
		t.Fatalf("spawned=%+v model=%+v", spawned, runtime.controllers[0].model)
	}
}

func TestOpenCodeSpawnAllowsNativeDefaultVariant(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	// OpenCode 2.0.32 reports the omitted variant as the native sentinel
	// "default" in the created session, including for a model with no named
	// variants. That observation is the same Default selection Teamup sent.
	runtime.nextObservedModel = &managedopencode.ModelRef{ProviderID: "provider", ID: "plain", Variant: "default"}
	profile := manager.config.Profiles["opencode"]
	profile.Model = "provider/plain"
	profile.ReasoningEffort = ""
	manager.config.Profiles["opencode"] = profile
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-default-variant-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	if spawned.RequestedSettings.ReasoningEffort != nil || spawned.EffectiveSettings.ReasoningEffort != nil ||
		runtime.controllers[0].model == nil || runtime.controllers[0].model.Variant != "" {
		t.Fatalf("spawned=%+v model=%+v", spawned, runtime.controllers[0].model)
	}
}

func TestOpenCodeConfigureResponseLossIsUnknownWithoutRetry(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	runtime.models = []managedopencode.ModelOption{
		{Model: "provider/model", DisplayName: "Original", Variants: []string{"low"}},
		{Model: "provider/other", DisplayName: "Other", Variants: []string{"high"}},
	}
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-loss-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	runtime.controllers[0].switchErr = context.DeadlineExceeded
	model, effort := "provider/other", "high"
	outcome := manager.Configure(authorizedContext(), ConfigureRequest{
		CommandID: "cmd_opencode_loss", InputDigest: testDigest("opencode-loss"),
		Input: operations.ConfigureInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision, Model: &model, ReasoningEffort: &effort},
	})
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" || len(runtime.controllers[0].switched) != 1 {
		t.Fatalf("outcome=%+v switches=%+v", outcome, runtime.controllers[0].switched)
	}
	binding, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || binding.EffectiveSettings.Model != nil || binding.EffectiveSettings.ReasoningEffort != nil {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func openCodeManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeOpenCodeRuntime) {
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
	workspace := t.TempDir()
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"),
		Workspace: workspace,
		Profiles: map[string]config.Profile{"opencode": {
			Adapter: config.OpenCodeAdapterID, SupportedVersion: config.OpenCodePinnedVersion,
			Workspace: workspace, Model: "provider/model", ReasoningEffort: "low",
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	runtime := &fakeOpenCodeRuntime{}
	manager, err := NewAllHarnessManager(state, document, &fakeRuntime{}, nil, nil, runtime)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	runtime.onLaunch = fakeProcessLauncher(t, manager)
	return manager, state, runtime
}

func TestOpenCodeDirectSpawnCanReacquirePinnedConversationWithoutPreset(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	manager.config.Workspace = manager.config.Profiles["opencode"].Workspace
	model, effort := "provider/model", "low"
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-direct"),
		Input: operations.SpawnInput{HarnessID: "opencode", Model: &model, ReasoningEffort: &effort},
	}))
	if spawned.ProfileID != directProfileID || len(runtime.controllers) != 1 {
		t.Fatalf("direct OpenCode binding=%+v", spawned)
	}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_direct_release", InputDigest: testDigest("opencode-direct-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_direct_acquire", InputDigest: testDigest("opencode-direct-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.BindingID != spawned.BindingID || acquired.ProfileID != directProfileID || len(runtime.controllers) != 2 {
		t.Fatalf("direct OpenCode binding was not reacquired exactly: %+v", acquired)
	}
}

func TestOpenCodePauseDrainsTheExactManagedSessionThenResumesIt(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	fences := &fakePauseFence{}
	manager.SetPauseFenceClient(fences)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-pause-spawn"),
		Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	pausing := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_pause", InputDigest: testDigest("opencode-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	if pausing.PauseState != "pausing" || fences.fence.State != "fenced" {
		t.Fatalf("pause admission=%+v fence=%+v", pausing, fences.fence)
	}
	manager.reconcilePauses(authorizedContext())
	paused, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || paused.PauseState != "paused" || paused.ControllerState != "none" ||
		!reflect.DeepEqual(runtime.controllers[0].releaseEvents, []string{"drain", "close"}) {
		t.Fatalf("paused=%+v events=%v err=%v", paused, runtime.controllers[0].releaseEvents, err)
	}
	resumed := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_resume", InputDigest: testDigest("opencode-resume"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: paused.ID, ExpectedRevision: paused.Revision},
	}))
	if resumed.PauseState != "none" || resumed.ControllerState != "ready" || fences.fence.State != "released" || len(runtime.controllers) != 2 {
		t.Fatalf("resumed=%+v fence=%+v controllers=%d", resumed, fences.fence, len(runtime.controllers))
	}
}

func TestOpenCodePauseRechecksIdleAfterDrain(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	manager.SetPauseFenceClient(&fakePauseFence{})
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-pause-active-after-drain"),
		Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	controller := runtime.controllers[0]
	controller.drainFn = func(context.Context, string) error { controller.active = true; return nil }
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_pause_active", InputDigest: testDigest("opencode-pause-active"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	current, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || current.PauseState == "paused" || !reflect.DeepEqual(controller.releaseEvents, []string{"drain"}) {
		t.Fatalf("post-drain activity was ignored: binding=%+v events=%v err=%v", current, controller.releaseEvents, err)
	}
}

func TestOpenCodePauseStopsWhenDrainFails(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	manager.SetPauseFenceClient(&fakePauseFence{})
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-pause-drain-error"),
		Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	controller := runtime.controllers[0]
	controller.drainFn = func(context.Context, string) error { return errors.New("drain failed") }
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_pause_drain_error", InputDigest: testDigest("opencode-pause-drain-error-mutation"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	current, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || current.PauseState == "paused" || !reflect.DeepEqual(controller.releaseEvents, []string{"drain"}) {
		t.Fatalf("drain error was ignored: binding=%+v events=%v err=%v", current, controller.releaseEvents, err)
	}
}

func TestOpenCodePauseSuccessfulCloseClearsDrainMarker(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	manager.SetPauseFenceClient(&fakePauseFence{})
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-pause-marker"),
		Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_pause_marker", InputDigest: testDigest("opencode-pause-marker-mutation"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	manager.mu.Lock()
	marker := manager.pauseDrained[spawned.BindingID]
	manager.mu.Unlock()
	if marker || !reflect.DeepEqual(runtime.controllers[0].releaseEvents, []string{"drain", "close"}) {
		t.Fatalf("successful close retained drain marker: marker=%v events=%v", marker, runtime.controllers[0].releaseEvents)
	}
}

func TestOpenCodePauseExitAfterDrainDoesNotLeaveMarkerForNextController(t *testing.T) {
	manager, state, runtime := openCodeManagerFixture(t)
	manager.SetPauseFenceClient(&fakePauseFence{})
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("opencode-pause-exit-after-drain"),
		Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_pause_exit", InputDigest: testDigest("opencode-pause-exit"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
	}))
	first := runtime.controllers[0]
	first.drainFn = func(context.Context, string) error { first.active = true; return nil }
	manager.reconcilePauses(authorizedContext())
	_ = first.Close(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		_, present := manager.openCodeControls[spawned.BindingID]
		manager.mu.Unlock()
		if !present {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 0; i < 5; i++ {
		manager.reconcilePauses(authorizedContext())
	}
	paused, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || paused.PauseState != "paused" {
		t.Fatalf("pause did not recover exited controller: binding=%+v err=%v", paused, err)
	}
	first.active = false
	resumed := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_resume_after_exit", InputDigest: testDigest("opencode-resume-after-exit"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: paused.ID, ExpectedRevision: paused.Revision},
	}))
	successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_opencode_pause_again", InputDigest: testDigest("opencode-pause-again"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: resumed.BindingID, ExpectedRevision: resumed.Revision},
	}))
	manager.reconcilePauses(authorizedContext())
	second := runtime.controllers[len(runtime.controllers)-1]
	if !reflect.DeepEqual(second.releaseEvents, []string{"drain", "close"}) {
		t.Fatalf("new controller reused stale drain marker: events=%v", second.releaseEvents)
	}
}

var _ OpenCodeRuntime = (*fakeOpenCodeRuntime)(nil)

type fakePrompt struct{ session, id, text string }

func (controller *fakeOpenCodeController) Prompt(_ context.Context, session, id, text string) error {
	controller.prompts = append(controller.prompts, fakePrompt{session, id, text})
	if len(controller.promptErrs) > 0 {
		err := controller.promptErrs[0]
		controller.promptErrs = controller.promptErrs[1:]
		return err
	}
	return controller.promptErr
}

// D3: a typed connect_failed or identity_mismatch reply is a definite failed start; an opaque failure stays unknown.
func TestOpenCodeSpawnAttachFailureIsDefiniteOnlyWhenTyped(t *testing.T) {
	for name, test := range map[string]struct {
		err      error
		terminal string
		code     string
		binding  string
	}{
		"typed connect_failed":    {&managedopencode.AttachError{Code: "connect_failed"}, "failed", "connect_failed", "failed"},
		"typed identity_mismatch": {&managedopencode.AttachError{Code: "identity_mismatch"}, "failed", "connect_failed", "failed"},
		"opaque http failure":     {errors.New("OpenCode API returned HTTP 500"), "outcome_unknown", "state_unknown", "creating"},
	} {
		t.Run(name, func(t *testing.T) {
			manager, state, runtime := openCodeManagerFixture(t)
			runtime.attachErr = test.err
			outcome := manager.Spawn(authorizedContext(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("opencode-attach-" + name), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
			})
			if outcome.Terminal != test.terminal || outcome.Code != test.code {
				t.Fatalf("outcome=%+v", outcome)
			}
			bindings, _, err := state.List(authorizedContext(), "", 10)
			if err != nil || len(bindings) != 1 || bindings[0].BindingState != test.binding {
				t.Fatalf("bindings=%+v err=%v", bindings, err)
			}
		})
	}
}
