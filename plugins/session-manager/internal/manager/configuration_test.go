package manager

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestConfigureOptionsReturnsLiveBoundedProjectionWithoutMutation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("options-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	outcome := manager.ConfigureOptions(context.Background(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: managed.BindingID}})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("options=%+v", outcome)
	}
	result, ok := outcome.Result.(operations.ConfigurationOptionsResult)
	if !ok || result.BindingID != managed.BindingID || result.Revision != managed.Revision || result.Requested.Model == nil || *result.Requested.Model != "fixture-model" || result.Effective.Model == nil || *result.Effective.Model != "fixture-model" || len(result.Models) != 3 || result.ObservedAt == "" {
		t.Fatalf("options result=%T %+v", outcome.Result, outcome.Result)
	}
	stored, err := state.Get(context.Background(), managed.BindingID)
	if err != nil || stored.Revision != managed.Revision || stored.ActiveCommandID != "" || runtime.controllers[0].updateCalls != 0 {
		t.Fatalf("options mutated state: %+v err=%v updates=%d", stored, err, runtime.controllers[0].updateCalls)
	}
}

func TestConfigureChangesExactBindingAndAcquireInheritsNativeDefaults(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("configure-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	model, effort := "terra", "medium"
	request := ConfigureRequest{
		CommandID: "cmd_configure_success", InputDigest: testDigest("configure-success"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model, ReasoningEffort: &effort},
	}
	configured := successfulProjection(t, manager.Configure(context.Background(), request))
	if configured.BindingID != managed.BindingID || configured.MemberID == nil || managed.MemberID == nil || *configured.MemberID != *managed.MemberID || configured.NativeConversationID == nil || managed.NativeConversationID == nil || *configured.NativeConversationID != *managed.NativeConversationID || configured.RequestedSettings.Model == nil || *configured.RequestedSettings.Model != model || configured.EffectiveSettings.ReasoningEffort == nil || *configured.EffectiveSettings.ReasoningEffort != effort || runtime.controllers[0].updateCalls != 1 {
		t.Fatalf("configured=%+v updates=%d", configured, runtime.controllers[0].updateCalls)
	}

	release := MutationRequest{CommandID: "cmd_configure_release", InputDigest: testDigest("configure-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: configured.Revision}}
	released := successfulProjection(t, manager.Mutate(context.Background(), release))
	acquire := MutationRequest{CommandID: "cmd_configure_acquire", InputDigest: testDigest("configure-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}}
	reacquired := successfulProjection(t, manager.Mutate(context.Background(), acquire))
	if reacquired.BindingID != managed.BindingID || runtime.controllers[1].profile.Model != model || runtime.controllers[1].profile.ReasoningEffort != effort || runtime.controllers[1].resumeCalls != 1 || runtime.controllers[1].resumeOptions.Model != "" || runtime.controllers[1].resumeOptions.ReasoningEffort != "" {
		t.Fatalf("reacquired=%+v native profile=%+v", reacquired, runtime.controllers[1].profile)
	}
	stored, err := state.Get(context.Background(), managed.BindingID)
	if err != nil || stored.RequestedSettings.Model == nil || *stored.RequestedSettings.Model != model {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
}

func TestConfigureSamePairAdvancesRevisionWithoutNativeUpdateAndReplays(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("same-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	model := "fixture-model"
	request := ConfigureRequest{
		CommandID: "cmd_configure_same", InputDigest: testDigest("configure-same"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model},
	}
	configured := successfulProjection(t, manager.Configure(context.Background(), request))
	if configured.Revision != managed.Revision+2 || runtime.controllers[0].updateCalls != 0 {
		t.Fatalf("same-pair configured=%+v updates=%d", configured, runtime.controllers[0].updateCalls)
	}
	replayed := successfulProjection(t, manager.Configure(context.Background(), request))
	if replayed.Revision != configured.Revision || runtime.controllers[0].updateCalls != 0 {
		t.Fatalf("same-pair replay=%+v updates=%d", replayed, runtime.controllers[0].updateCalls)
	}
}

func TestConfigureActiveTurnChangesOnlySubsequentTurnDefaults(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("active-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	waitForCodexObserver(t, runtime.controllers[0])
	runtime.controllers[0].readStatus = "active"
	model := "terra"
	configured := successfulProjection(t, manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_configure_active", InputDigest: testDigest("configure-active"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model},
	}))
	stored, err := state.Get(context.Background(), managed.BindingID)
	if err != nil || configured.BindingID != managed.BindingID || runtime.controllers[0].updateCalls != 1 || runtime.controllers[0].onboardingCalls != 1 || stored.TurnState != "idle" {
		t.Fatalf("active configure=%+v stored=%+v err=%v updates=%d turns=%d", configured, stored, err, runtime.controllers[0].updateCalls, runtime.controllers[0].onboardingCalls)
	}
}

func TestConfigureRejectsUnsupportedPairBeforeEffect(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("unsupported-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	model := "missing"
	outcome := manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_configure_unsupported", InputDigest: testDigest("configure-unsupported"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model},
	})
	if outcome.Terminal != "failed" || outcome.Code != "unsupported_configuration" || runtime.controllers[0].updateCalls != 0 {
		t.Fatalf("outcome=%+v updates=%d", outcome, runtime.controllers[0].updateCalls)
	}
}

func TestConfigureUnknownClearsEffectiveEvidenceAndRetainsOwnedCleanup(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("unknown-configure-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	runtime.controllers[0].updateErr = &codex.ControllerError{Kind: codex.ErrorTransport, Method: "thread/settings/update", Message: "response lost", OutcomeUnknown: true}
	model := "terra"
	outcome := manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_configure_unknown", InputDigest: testDigest("configure-unknown"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model},
	})
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" {
		t.Fatalf("unknown outcome=%+v", outcome)
	}
	unknown, err := state.Get(context.Background(), managed.BindingID)
	if err != nil || unknown.ControllerState != "unknown" || unknown.TurnState != "unknown" || unknown.AttachmentState != "unknown" || unknown.EffectiveSettings.Model != nil || unknown.RequestedSettings.Model == nil || *unknown.RequestedSettings.Model != "fixture-model" {
		t.Fatalf("unknown binding=%+v err=%v", unknown, err)
	}
	manager.mu.Lock()
	retained := manager.controls[managed.BindingID] != nil
	manager.mu.Unlock()
	if !retained {
		t.Fatal("uncertain live controller was orphaned instead of retained for cleanup")
	}

	runtime.controllers[0].crash()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		unknown, err = state.Get(context.Background(), managed.BindingID)
		if err != nil {
			t.Fatal(err)
		}
		if unknown.ControllerState == "none" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if unknown.ControllerState != "none" || unknown.TurnState != "idle" {
		t.Fatalf("uncertain controller absence was not reconciled: %+v", unknown)
	}
}

func TestConfigureOptionsAndMutationUseCurrentAccount(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("account-drift-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	runtime.controllers[0].accountContext = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	options := manager.ConfigureOptions(context.Background(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: managed.BindingID}})
	if options.Terminal != "succeeded" {
		t.Fatalf("options drift=%+v", options)
	}
	model := "terra"
	configured := manager.Configure(context.Background(), ConfigureRequest{
		CommandID: "cmd_configure_account_drift", InputDigest: testDigest("configure-account-drift"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model},
	})
	if configured.Terminal != "succeeded" || runtime.controllers[0].updateCalls != 1 {
		t.Fatalf("configure drift=%+v updates=%d", configured, runtime.controllers[0].updateCalls)
	}
}

func TestConfigurationDetectsAccountDriftAcrossLiveSequence(t *testing.T) {
	t.Run("options", func(t *testing.T) {
		manager, _, runtime := nativeManagerFixture(t)
		managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
			CommandID: testCommand, InputDigest: testDigest("options-account-sequence-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
		}))
		runtime.controllers[0].accountContexts = []string{nativeAccount, "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"}
		outcome := manager.ConfigureOptions(context.Background(), ConfigureOptionsRequest{Input: operations.ConfigureOptionsInput{BindingID: managed.BindingID}})
		if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" {
			t.Fatalf("options drift=%+v", outcome)
		}
	})

	t.Run("before effect", func(t *testing.T) {
		manager, _, runtime := nativeManagerFixture(t)
		managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
			CommandID: testCommand, InputDigest: testDigest("pre-effect-account-sequence-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
		}))
		runtime.controllers[0].accountContexts = []string{nativeAccount, "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"}
		model := "terra"
		outcome := manager.Configure(context.Background(), ConfigureRequest{CommandID: "cmd_configure_pre_effect_drift", InputDigest: testDigest("pre-effect-account-drift"), Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model}})
		if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" || runtime.controllers[0].updateCalls != 0 {
			t.Fatalf("pre-effect drift=%+v updates=%d", outcome, runtime.controllers[0].updateCalls)
		}
	})

	t.Run("after effect", func(t *testing.T) {
		manager, state, runtime := nativeManagerFixture(t)
		managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
			CommandID: testCommand, InputDigest: testDigest("post-effect-account-sequence-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
		}))
		runtime.controllers[0].accountContexts = []string{nativeAccount, nativeAccount, "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"}
		model := "terra"
		outcome := manager.Configure(context.Background(), ConfigureRequest{CommandID: "cmd_configure_post_effect_drift", InputDigest: testDigest("post-effect-account-drift"), Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model}})
		stored, err := state.Get(context.Background(), managed.BindingID)
		if outcome.Terminal != "outcome_unknown" || outcome.Code != "context_mismatch" || runtime.controllers[0].updateCalls != 1 || err != nil || stored.EffectiveSettings.Model != nil || stored.ControllerState != "unknown" {
			t.Fatalf("post-effect drift=%+v stored=%+v err=%v updates=%d", outcome, stored, err, runtime.controllers[0].updateCalls)
		}
	})
}

func TestUncertainConfigureControllerRemainsOwnedUntilManagerClose(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("unknown-close-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	runtime.controllers[0].updateErr = &codex.ControllerError{Kind: codex.ErrorTransport, Method: "thread/settings/update", Message: "response lost", OutcomeUnknown: true}
	model := "terra"
	if outcome := manager.Configure(context.Background(), ConfigureRequest{CommandID: "cmd_configure_unknown_close", InputDigest: testDigest("configure-unknown-close"), Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, Model: &model}}); outcome.Terminal != "outcome_unknown" {
		t.Fatalf("unknown outcome=%+v", outcome)
	}
	if err := manager.CloseOwned(context.Background()); err != nil || runtime.controllers[0].closed != 1 {
		t.Fatalf("close err=%v calls=%d", err, runtime.controllers[0].closed)
	}
}

func TestConfigureRestartDispositionDoesNotReplayUpdate(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("restart-configure-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	model, effort := "terra", "medium"
	target := store.Settings{Model: &model, ReasoningEffort: &effort, Sandbox: managed.RequestedSettings.Sandbox, AccountContext: managed.RequestedSettings.AccountContext}
	_, _, _, err := state.Reserve(context.Background(), store.MutationRequest{
		CommandID: "cmd_configure_restart", InputDigest: testDigest("configure-restart"), BindingID: managed.BindingID,
		Operation: "worker.configure", ExpectedRevision: managed.Revision, TargetSettings: &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(context.Background(), "cmd_configure_restart", "reserved", "settings_update_requested"); err != nil {
		t.Fatal(err)
	}
	if err = manager.ReconcileRestart(context.Background()); err != nil {
		t.Fatal(err)
	}
	reconciled, err := state.Get(context.Background(), managed.BindingID)
	journal, found, journalErr := state.Journal(context.Background(), "cmd_configure_restart")
	if err != nil || journalErr != nil || !found || journal.Terminal != "outcome_unknown" || reconciled.ControllerState != "unknown" || reconciled.TurnState != "unknown" || reconciled.ControlOwner == nil || reconciled.ControlOwner.ControlMode != "managed" || reconciled.EffectiveSettings.Model != nil || reconciled.RequestedSettings.Model == nil || *reconciled.RequestedSettings.Model != "fixture-model" {
		t.Fatalf("reconciled=%+v journal=%+v found=%v err=%v journalErr=%v", reconciled, journal, found, err, journalErr)
	}
}
