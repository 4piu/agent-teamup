package manager

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// configurableClaude adds the native model switch to the manager's fake
// Claude controller. SetModel records each call and the journal phase at
// that moment.
type configurableClaude struct {
	*fakeManagedClaudeController
	state       *store.Store
	commandID   string
	models      []claude.ModelOption
	applied     claude.AppliedSettings
	listErr     error
	readErr     error
	setErr      error
	setApplied  *claude.AppliedSettings
	onRead      func()
	onSet       func()
	setCalls    []string
	setPhases   []string
	appliedRead int
}

func (c *configurableClaude) ListModels(context.Context) ([]claude.ModelOption, error) {
	return append([]claude.ModelOption(nil), c.models...), c.listErr
}

func (c *configurableClaude) GetAppliedSettings(context.Context) (claude.AppliedSettings, error) {
	c.appliedRead++
	if c.onRead != nil {
		c.onRead()
	}
	if c.readErr != nil {
		return claude.AppliedSettings{}, c.readErr
	}
	applied := c.applied
	applied.ObservedAt = time.Now().UTC()
	return applied, nil
}

func (c *configurableClaude) SetModel(_ context.Context, model string) (claude.AppliedSettings, error) {
	c.setCalls = append(c.setCalls, model)
	if c.onSet != nil {
		c.onSet()
	}
	if journal, found, err := c.state.Journal(authorizedContext(), c.commandID); err == nil && found {
		c.setPhases = append(c.setPhases, journal.Phase)
	}
	if c.setErr != nil {
		return claude.AppliedSettings{}, c.setErr
	}
	if c.setApplied != nil {
		return *c.setApplied, nil
	}
	effort := "low"
	c.applied.Model, c.applied.Effort = &model, &effort
	applied := c.applied
	applied.ObservedAt = time.Now().UTC()
	return applied, nil
}

const claudeSwitchCommand = "cmd_4123456789abcdefghjkmnpqrs"

// The session's list as recorded (E/in-session-switch/stream-switch.jsonl).
func recordedClaudeModels() []claude.ModelOption {
	return []claude.ModelOption{
		{Value: "default", ResolvedModel: "claude-opus-5-5", DisplayName: "Default (recommended)"},
		{Value: "opus", ResolvedModel: "claude-opus-5-5", DisplayName: "Opus"},
		{Value: "fable", ResolvedModel: "claude-fable-5-1", DisplayName: "Fable"},
		{Value: "sonnet", ResolvedModel: "claude-sonnet-5-5", DisplayName: "Sonnet"},
		{Value: "haiku", ResolvedModel: "claude-haiku-4-5-20251001", DisplayName: "Haiku"},
	}
}

// configurableClaudeFixture spawns a direct Claude worker (no profile model,
// so no stored requested or effective model) and gives its retained control
// the native model switch, applied at haiku with a null effort.
func configurableClaudeFixture(t *testing.T) (*NativeManager, *store.Store, store.PublicBinding, *configurableClaude) {
	t.Helper()
	manager, state, _ := claudeManagerFixture(t)
	manager.config.Workspace = manager.config.Profiles["claude"].Workspace
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-switch-spawn"),
		Input: operations.SpawnInput{HarnessID: "claude"},
	}))
	if spawned.RequestedSettings.Model != nil || spawned.EffectiveSettings.Model != nil || spawned.EffectiveSettings.ReasoningEffort != nil {
		t.Fatalf("fixture must start without a stored model: %+v", spawned)
	}
	manager.mu.Lock()
	control := manager.claudeControls[spawned.BindingID]
	haiku := "claude-haiku-4-5-20251001"
	configurable := &configurableClaude{
		fakeManagedClaudeController: control.controller.(*fakeManagedClaudeController),
		state:                       state, commandID: claudeSwitchCommand, models: recordedClaudeModels(),
		applied: claude.AppliedSettings{SessionID: control.controller.SessionID(), Model: &haiku},
	}
	// A new entry, never a write to the retained one: its exit monitor
	// keeps reading the original entry (they share the Done channel).
	manager.claudeControls[spawned.BindingID] = &managedClaudeControl{controller: configurable, plane: control.plane, owner: control.owner, exit: control.exit}
	manager.mu.Unlock()
	return manager, state, spawned, configurable
}

func switchClaude(manager *NativeManager, binding store.PublicBinding, model string) ConfigureRequest {
	return ConfigureRequest{
		CommandID: claudeSwitchCommand, InputDigest: testDigest("claude-switch-" + model),
		Input: operations.ConfigureInput{BindingID: binding.BindingID, ExpectedRevision: binding.Revision, Model: &model},
	}
}

// The options reuse the existing configuration rows: one row per resolved
// ID in native order, a non-default alias naming a shared row, no effort
// offered, and the applied settings as the effective pair.
func TestClaudeConfigureOptionsOfferResolvedModelsWithoutEffort(t *testing.T) {
	manager, _, spawned, _ := configurableClaudeFixture(t)
	outcome := manager.ConfigureOptions(authorizedContext(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: spawned.BindingID}})
	result, ok := outcome.Result.(operations.ConfigurationOptionsResult)
	if outcome.Terminal != "succeeded" || !ok {
		t.Fatalf("options=%+v", outcome)
	}
	want := []string{"claude-opus-5-5/Opus", "claude-fable-5-1/Fable", "claude-sonnet-5-5/Sonnet", "claude-haiku-4-5-20251001/Haiku"}
	if len(result.Models) != len(want) {
		t.Fatalf("models=%+v", result.Models)
	}
	for index, row := range result.Models {
		if row.Model+"/"+row.DisplayName != want[index] || row.Hidden || row.DefaultReasoningEffort != nil || row.ReasoningEfforts == nil || len(row.ReasoningEfforts) != 0 {
			t.Fatalf("row %d=%+v", index, row)
		}
	}
	if result.Effective.Model == nil || *result.Effective.Model != "claude-haiku-4-5-20251001" || result.Effective.ReasoningEffort != nil || result.Requested.Model != nil {
		t.Fatalf("pairs requested=%+v effective=%+v", result.Requested, result.Effective)
	}
}

// From a binding with no stored model or effort (as after acquire or a
// spawn without a model), the alias resolves through the live list, the
// journal records the boundary before the one setter call, and success
// stores the normalized request and the read-back applied settings on the
// same conversation and member. Replay never calls the setter again.
func TestClaudeConfigureSwitchesFromNoStoredModel(t *testing.T) {
	manager, state, spawned, native := configurableClaudeFixture(t)
	outcome := manager.Configure(authorizedContext(), switchClaude(manager, spawned, "sonnet"))
	projection := successfulProjection(t, outcome)
	if len(native.setCalls) != 1 || native.setCalls[0] != "claude-sonnet-5-5" || len(native.setPhases) != 1 || native.setPhases[0] != "settings_update_requested" {
		t.Fatalf("setter calls=%v phases=%v", native.setCalls, native.setPhases)
	}
	if projection.RequestedSettings.Model == nil || *projection.RequestedSettings.Model != "claude-sonnet-5-5" || projection.RequestedSettings.ReasoningEffort != nil ||
		projection.EffectiveSettings.Model == nil || *projection.EffectiveSettings.Model != "claude-sonnet-5-5" ||
		projection.EffectiveSettings.ReasoningEffort == nil || *projection.EffectiveSettings.ReasoningEffort != "low" || projection.EffectiveSettings.ObservedAt == nil {
		t.Fatalf("settings requested=%+v effective=%+v", projection.RequestedSettings, projection.EffectiveSettings)
	}
	stored, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || stored.NativeLocator != native.SessionID() || stored.MemberID != nativeMember || stored.ControllerState != "ready" || stored.ActiveCommandID != "" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	if replay := successfulProjection(t, manager.Configure(authorizedContext(), switchClaude(manager, spawned, "sonnet"))); replay.Revision != projection.Revision || len(native.setCalls) != 1 {
		t.Fatalf("replay=%+v setter calls=%v", replay, native.setCalls)
	}
}

func TestAT187ClaudeConfigureThenClearAndFreshStartKeepsDefaultEffort(t *testing.T) {
	ctx := authorizedContext()
	manager, state, spawned, native := configurableClaudeFixture(t)
	fake := manager.claudeRuntime.(*fakeClaudeRuntime)
	runtime := &at187ArgumentRuntime{ClaudeRuntime: fake}
	manager.claudeRuntime = runtime
	model := "claude-sonnet-5-5"
	native.setApplied = &claude.AppliedSettings{SessionID: native.SessionID(), Model: &model, ObservedAt: time.Now().UTC()}
	configured := successfulProjection(t, manager.Configure(ctx, switchClaude(manager, spawned, "sonnet")))
	at187NoEffort(t, configured, model)
	if len(runtime.profiles) != 0 || fake.launchedNew != 1 || fake.launchedResume != 0 {
		t.Fatal("configure launched a process")
	}
	released := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_at187_config_release", InputDigest: testDigest("at187-config-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: configured.Revision}}))
	cleared := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_at187_config_clear", InputDigest: testDigest("at187-config-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision}}))
	if cleared.NativeConversationID != nil || len(runtime.profiles) != 0 {
		t.Fatalf("stopped clear launched: %+v", cleared)
	}
	acquired := successfulProjection(t, manager.Mutate(ctx, MutationRequest{CommandID: "cmd_at187_config_start", InputDigest: testDigest("at187-config-start"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: cleared.Revision}}))
	at187NoEffort(t, acquired, model)
	if acquired.MemberID == nil || *acquired.MemberID != *spawned.MemberID || acquired.NativeConversationID == nil || *acquired.NativeConversationID == *spawned.NativeConversationID || fake.launchedNew != 2 || fake.launchedResume != 0 || len(runtime.profiles) != 1 || runtime.profiles[0].Model != model || runtime.profiles[0].ReasoningEffort != "" {
		t.Fatalf("fresh start=%+v profiles=%+v", acquired, runtime.profiles)
	}
	stored, err := state.Get(ctx, spawned.BindingID)
	if err != nil || stored.RequestedSettings.ReasoningEffort != nil || stored.EffectiveSettings.ReasoningEffort != nil {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
}

// Effort is not set by this slice: an effort, alone or with a model, is
// refused before any reservation or native call.
func TestClaudeConfigureRefusesEffortBeforeAnyEffect(t *testing.T) {
	manager, state, spawned, native := configurableClaudeFixture(t)
	model, effort := "sonnet", "high"
	for _, input := range []operations.ConfigureInput{
		{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision, ReasoningEffort: &effort},
		{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision, Model: &model, ReasoningEffort: &effort},
	} {
		outcome := manager.Configure(authorizedContext(), ConfigureRequest{CommandID: claudeSwitchCommand, InputDigest: testDigest("claude-effort"), Input: input})
		if outcome.Terminal != "failed" || outcome.Code != "unsupported_configuration" {
			t.Fatalf("effort input=%+v outcome=%+v", input, outcome)
		}
	}
	if _, found, err := state.Journal(authorizedContext(), claudeSwitchCommand); err != nil || found || len(native.setCalls) != 0 || native.appliedRead != 0 {
		t.Fatalf("journal found=%v err=%v setter=%v reads=%d", found, err, native.setCalls, native.appliedRead)
	}
}

// No setter call without its durable boundary: a stale revision, a failed
// journal advance or a replaced controller stops before set_model.
func TestClaudeConfigureNeverCallsTheSetterWithoutItsBoundary(t *testing.T) {
	t.Run("stale revision", func(t *testing.T) {
		manager, _, spawned, native := configurableClaudeFixture(t)
		stale := spawned
		stale.Revision--
		outcome := manager.Configure(authorizedContext(), switchClaude(manager, stale, "sonnet"))
		if outcome.Terminal != "failed" || len(native.setCalls) != 0 {
			t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
		}
	})
	t.Run("failed advance", func(t *testing.T) {
		manager, _, spawned, native := configurableClaudeFixture(t)
		db, err := sql.Open("sqlite", fixtureStatePath(manager))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err = db.Exec(`CREATE TRIGGER refuse_settings_boundary BEFORE UPDATE OF phase ON journals WHEN NEW.phase='settings_update_requested' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
			t.Fatal(err)
		}
		outcome := manager.Configure(authorizedContext(), switchClaude(manager, spawned, "sonnet"))
		if outcome.Terminal != "failed" || outcome.Code != "internal_error" || len(native.setCalls) != 0 {
			t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
		}
	})
	t.Run("replaced controller", func(t *testing.T) {
		manager, _, spawned, native := configurableClaudeFixture(t)
		native.onRead = native.crash
		outcome := manager.Configure(authorizedContext(), switchClaude(manager, spawned, "sonnet"))
		if outcome.Terminal != "failed" || len(native.setCalls) != 0 {
			t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
		}
	})
	t.Run("busy session", func(t *testing.T) {
		manager, _, spawned, native := configurableClaudeFixture(t)
		native.setErr = &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "set_model", Message: "busy", DefiniteNoEffect: true, Cause: claude.ErrNotIdle}
		outcome := manager.Configure(authorizedContext(), switchClaude(manager, spawned, "sonnet"))
		if outcome.Terminal != "failed" || outcome.Code != "turn_active" || len(native.setCalls) != 1 {
			t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
		}
	})
}

// Once set_model may have been written, anything short of a matching
// readback is outcome-unknown: effective settings are cleared, the request
// stays as it was, and nothing repeats the charged switch, by replay or by
// a new command.
func TestClaudeConfigureUnknownSwitchIsNeverRepeated(t *testing.T) {
	opus := "claude-opus-5-5"
	for name, arrange := range map[string]func(*configurableClaude){
		"lost answer": func(native *configurableClaude) {
			native.setErr = &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "set_model", Message: "control response was lost", OutcomeUnknown: true}
		},
		"readback of another model": func(native *configurableClaude) {
			native.setApplied = &claude.AppliedSettings{SessionID: native.SessionID(), Model: &opus, ObservedAt: time.Now()}
		},
		"readback without a model": func(native *configurableClaude) {
			native.setApplied = &claude.AppliedSettings{SessionID: native.SessionID(), ObservedAt: time.Now()}
		},
		"readback of another session": func(native *configurableClaude) {
			sonnet := "claude-sonnet-5-5"
			native.setApplied = &claude.AppliedSettings{SessionID: "11111111-1111-4111-8111-111111111111", Model: &sonnet, ObservedAt: time.Now()}
		},
		"refusal with another code": func(native *configurableClaude) {
			native.setErr = &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "set_model", OutcomeUnknown: true,
				Cause: &claude.ModelRefusal{Code: "restricted_by_org", Applied: &claude.AppliedSettings{SessionID: native.SessionID(), Model: native.applied.Model}}}
		},
		"catalog refusal without a readback": func(native *configurableClaude) {
			native.setErr = &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "set_model", OutcomeUnknown: true, Cause: &claude.ModelRefusal{Code: "catalog_unknown"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			manager, state, spawned, native := configurableClaudeFixture(t)
			arrange(native)
			request := switchClaude(manager, spawned, "sonnet")
			outcome := manager.Configure(authorizedContext(), request)
			if outcome.Terminal != "outcome_unknown" || len(native.setCalls) != 1 {
				t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
			}
			stored, err := state.Get(authorizedContext(), spawned.BindingID)
			if err != nil || stored.EffectiveSettings.Model != nil || stored.EffectiveSettings.ObservedAt != nil || stored.RequestedSettings.Model != nil {
				t.Fatalf("stored=%+v err=%v", stored, err)
			}
			if replay := manager.Configure(authorizedContext(), request); replay.Terminal != "outcome_unknown" || len(native.setCalls) != 1 {
				t.Fatalf("replay=%+v setter=%v", replay, native.setCalls)
			}
			again := switchClaude(manager, store.PublicBinding{BindingID: stored.ID, Revision: stored.Revision}, "sonnet")
			again.CommandID, again.InputDigest = "cmd_5123456789abcdefghjkmnpqrs", testDigest("claude-switch-again")
			if next := manager.Configure(authorizedContext(), again); next.Terminal != "failed" || len(native.setCalls) != 1 {
				t.Fatalf("new command after unknown=%+v setter=%v", next, native.setCalls)
			}
		})
	}
}

// Claude's catalog_unknown refusal is a definite failure only when the
// readback right after it shows the model from before; the stored settings
// stay as they were.
func TestClaudeConfigureCatalogRefusalWithUnchangedReadbackIsDefinite(t *testing.T) {
	manager, state, spawned, native := configurableClaudeFixture(t)
	native.setErr = &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "set_model", OutcomeUnknown: true,
		Cause: &claude.ModelRefusal{Code: "catalog_unknown", Message: "Model 'claude-nonexistent-9' not found", Applied: &claude.AppliedSettings{SessionID: native.SessionID(), Model: native.applied.Model}}}
	outcome := manager.Configure(authorizedContext(), switchClaude(manager, spawned, "claude-nonexistent-9"))
	if outcome.Terminal != "failed" || outcome.Code != "unsupported_configuration" || len(native.setCalls) != 1 || native.setCalls[0] != "claude-nonexistent-9" {
		t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
	}
	stored, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || stored.ControllerState != "ready" || stored.RequestedSettings.Model != nil {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
}

// A controller that ends after set_model may have been written makes even
// a corroborated refusal unknown: effective settings are cleared, the
// request stays, and replay never calls the setter again.
func TestClaudeConfigureRefusalAfterControllerLossIsUnknown(t *testing.T) {
	manager, state, spawned, native := configurableClaudeFixture(t)
	native.setErr = &claude.ControllerError{Kind: claude.ErrorProtocol, Operation: "set_model", OutcomeUnknown: true,
		Cause: &claude.ModelRefusal{Code: "catalog_unknown", Applied: &claude.AppliedSettings{SessionID: native.SessionID(), Model: native.applied.Model}}}
	native.onSet = native.crash
	request := switchClaude(manager, spawned, "claude-nonexistent-9")
	outcome := manager.Configure(authorizedContext(), request)
	if outcome.Terminal != "outcome_unknown" || len(native.setCalls) != 1 {
		t.Fatalf("outcome=%+v setter=%v", outcome, native.setCalls)
	}
	stored, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || stored.EffectiveSettings.ObservedAt != nil || stored.RequestedSettings.Model != nil {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	if replay := manager.Configure(authorizedContext(), request); replay.Terminal != "outcome_unknown" || len(native.setCalls) != 1 {
		t.Fatalf("replay=%+v setter=%v", replay, native.setCalls)
	}
}

// A model already applied completes from the actual read, with no setter
// call and so no native validation call.
func TestClaudeConfigureAlreadyAppliedModelMakesNoSwitch(t *testing.T) {
	manager, _, spawned, native := configurableClaudeFixture(t)
	projection := successfulProjection(t, manager.Configure(authorizedContext(), switchClaude(manager, spawned, "haiku")))
	if len(native.setCalls) != 0 || projection.EffectiveSettings.Model == nil || *projection.EffectiveSettings.Model != "claude-haiku-4-5-20251001" || projection.EffectiveSettings.ReasoningEffort != nil {
		t.Fatalf("projection=%+v setter=%v", projection, native.setCalls)
	}
}

// A controller without the switch keeps the existing unsupported answer.
func TestClaudeConfigureNeedsTheNativeSwitch(t *testing.T) {
	manager, _, spawned, native := configurableClaudeFixture(t)
	manager.mu.Lock()
	control := manager.claudeControls[spawned.BindingID]
	manager.claudeControls[spawned.BindingID] = &managedClaudeControl{controller: native.fakeManagedClaudeController, plane: control.plane, owner: control.owner, exit: control.exit}
	manager.mu.Unlock()
	if outcome := manager.Configure(authorizedContext(), switchClaude(manager, spawned, "sonnet")); outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" {
		t.Fatalf("outcome=%+v", outcome)
	}
	if outcome := manager.ConfigureOptions(authorizedContext(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: spawned.BindingID}}); outcome.Terminal != "failed" || outcome.Code != "unsupported_operation" {
		t.Fatalf("options=%+v", outcome)
	}
}

// A long list is limited only by the configuration result's byte bound,
// never by a row count.
func TestClaudeConfigureOptionsHaveNoRowCap(t *testing.T) {
	manager, _, spawned, native := configurableClaudeFixture(t)
	native.models = nil
	for index := 0; index < 200; index++ {
		id := fmt.Sprintf("claude-test-%03d", index)
		native.models = append(native.models, claude.ModelOption{Value: id, ResolvedModel: id, DisplayName: id})
	}
	outcome := manager.ConfigureOptions(authorizedContext(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: spawned.BindingID}})
	result, ok := outcome.Result.(operations.ConfigurationOptionsResult)
	if outcome.Terminal != "succeeded" || !ok || len(result.Models) != 200 {
		t.Fatalf("200 short rows: %+v", outcome)
	}
}

// A malformed or ambiguous list is refused, never mapped to invented IDs.
func TestClaudeConfigurationModelsRefuseMalformedLists(t *testing.T) {
	if _, err := claudeConfigurationModels([]claude.ModelOption{{Value: "x", ResolvedModel: "", DisplayName: "X"}}); err == nil {
		t.Fatal("a row without a resolved model was mapped")
	}
	long := make([]byte, 129)
	for index := range long {
		long[index] = 'm'
	}
	if _, err := claudeConfigurationModels([]claude.ModelOption{{Value: "x", ResolvedModel: string(long), DisplayName: "X"}}); err == nil {
		t.Fatal("an over-long model ID was mapped")
	}
	if _, err := claudeTargetModel([]claude.ModelOption{{Value: "a", ResolvedModel: "m1"}, {Value: "a", ResolvedModel: "m2"}}, "a"); err == nil {
		t.Fatal("an ambiguous alias was resolved")
	}
	if model, err := claudeTargetModel(recordedClaudeModels(), "claude-sonnet-5-5"); err != nil || model != "claude-sonnet-5-5" {
		t.Fatalf("an exact ID = %q, %v", model, err)
	}
	if model, err := claudeTargetModel(recordedClaudeModels(), "claude-unlisted-1"); err != nil || model != "claude-unlisted-1" {
		t.Fatalf("an unlisted ID = %q, %v (native validation decides)", model, err)
	}
}
