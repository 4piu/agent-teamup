package manager

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
)

func TestExactResumeAdoptsCurrentAuthAndNativeSettingsWithoutRestoringIntent(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("current-auth-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_current_auth_release", InputDigest: testDigest("current-auth-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	// An external native controller changes defaults under a different current
	// login. The same exact conversation remains accessible to that login.
	currentAccount := "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	current := &fakeNativeController{profile: config.Profile{Model: "terra", ReasoningEffort: "high"}, accountContext: currentAccount}
	runtime.controllers = append(runtime.controllers, current)
	request := MutationRequest{CommandID: "cmd_current_auth_acquire", InputDigest: testDigest("current-auth-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision}}
	acquired := successfulProjection(t, manager.Mutate(context.Background(), request))
	if acquired.BindingID != created.BindingID || *acquired.MemberID != *created.MemberID || *acquired.NativeConversationID != *created.NativeConversationID ||
		current.resumeOptions.Model != "" || current.resumeOptions.ReasoningEffort != "" || current.updateCalls != 0 ||
		acquired.EffectiveSettings.Model == nil || *acquired.EffectiveSettings.Model != "terra" || acquired.EffectiveSettings.ReasoningEffort == nil || *acquired.EffectiveSettings.ReasoningEffort != "high" {
		t.Fatalf("resume restored stale intent: acquired=%+v options=%+v updates=%d", acquired, current.resumeOptions, current.updateCalls)
	}
	stored, err := state.Get(context.Background(), created.BindingID)
	if err != nil || stored.RequestedSettings.Model == nil || *stored.RequestedSettings.Model != "fixture-model" || stored.EffectiveSettings.AccountContext == nil || *stored.EffectiveSettings.AccountContext != currentAccount {
		t.Fatalf("intent/evidence conflated: stored=%+v err=%v", stored, err)
	}
	if replay := successfulProjection(t, manager.Mutate(context.Background(), request)); replay.Revision != acquired.Revision || current.resumeCalls != 1 {
		t.Fatalf("replay duplicated resume: %+v calls=%d", replay, current.resumeCalls)
	}
}

func TestConfigureOmittedValuesUseCurrentNativePair(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("native-pair-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.profile.Model, controller.profile.ReasoningEffort = "terra", "high"
	model := "terra"
	configured := successfulProjection(t, manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_native_pair_configure", InputDigest: testDigest("native-pair-configure"),
		Input: operations.ConfigureInput{BindingID: created.BindingID, ExpectedRevision: created.Revision, Model: &model},
	}))
	if controller.updateCalls != 0 || configured.RequestedSettings.ReasoningEffort == nil || *configured.RequestedSettings.ReasoningEffort != "high" || configured.EffectiveSettings.ObservedAt == nil {
		t.Fatalf("Configure copied the old requested effort: %+v updates=%d", configured, controller.updateCalls)
	}
}

func TestOpenCodeAcquireAdoptsExternallyChangedDefaultsWithoutSwitch(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("native-defaults-opencode"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"},
	}))
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_native_defaults_release", InputDigest: testDigest("native-defaults-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	}))
	runtime.nextObservedModel = &managedopencode.ModelRef{ProviderID: "provider", ID: "plain"}
	acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_native_defaults_acquire", InputDigest: testDigest("native-defaults-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision},
	}))
	if len(runtime.controllers[1].switched) != 0 || acquired.EffectiveSettings.Model == nil || *acquired.EffectiveSettings.Model != "provider/plain" || acquired.EffectiveSettings.ReasoningEffort != nil || *acquired.RequestedSettings.Model != "provider/model" {
		t.Fatalf("native defaults restored from stale intent: %+v switches=%+v", acquired, runtime.controllers[1].switched)
	}
}

func TestUnobservedNativeSettingsStayUnknown(t *testing.T) {
	settings := effectiveSettings(codex.ControllerObservation{}, "")
	if settings.Model != nil || settings.ReasoningEffort != nil || settings.Sandbox != nil || settings.AccountContext != nil {
		t.Fatalf("missing observation manufactured settings: %+v", settings)
	}
	openCode := effectiveOpenCodeSettings(managedopencode.Session{}, config.Profile{Model: "stale/model", ReasoningEffort: "high", Sandbox: "danger-full-access"})
	if openCode.Model != nil || openCode.ReasoningEffort != nil {
		t.Fatalf("missing native readback copied profile: %+v", openCode)
	}
}

func TestOptionalReadbackDoesNotGateDiscoveryOrExplicitConfigure(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("optional-readback"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForCodexObserver(t, controller)
	controller.omitReadSettings = true
	options := manager.ConfigureOptions(context.Background(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: created.BindingID}})
	if options.Terminal != "succeeded" {
		t.Fatalf("optional readback gated discovery: %+v", options)
	}
	result := options.Result.(operations.ConfigurationOptionsResult)
	if result.Effective.Model != nil || result.Effective.ReasoningEffort != nil || result.ObservedAt == "" {
		t.Fatalf("discovery fabricated missing settings: %+v", result)
	}
	model, effort := "terra", "high"
	configured := successfulProjection(t, manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_explicit_pair", InputDigest: testDigest("explicit-pair"),
		Input: operations.ConfigureInput{BindingID: created.BindingID, ExpectedRevision: created.Revision, Model: &model, ReasoningEffort: &effort},
	}))
	if controller.updateCalls != 1 || configured.EffectiveSettings.Model == nil || *configured.EffectiveSettings.Model != model || configured.EffectiveSettings.ReasoningEffort == nil || *configured.EffectiveSettings.ReasoningEffort != effort {
		t.Fatalf("explicit setter proof not retained: %+v updates=%d", configured, controller.updateCalls)
	}
}
