package manager

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

const maximumConfigurationResult = 128 << 10

func (manager *NativeManager) ConfigureOptions(ctx context.Context, request ConfigureOptionsRequest) service.Outcome {
	binding, err := manager.store.Get(ctx, request.Input.BindingID)
	if err != nil {
		return storeFailure(err)
	}
	if binding.AdapterID == managedopencode.AdapterID {
		return manager.configureOpenCodeOptions(ctx, binding)
	}
	if binding.AdapterID == claude.AdapterID {
		return manager.configureClaudeOptions(ctx, binding)
	}
	if binding.AdapterID != codex.AdapterID {
		return failure("unsupported_operation", "live model and effort discovery is not supported by this adapter")
	}
	if outcome := configurationStateFailure(binding); outcome != nil {
		return *outcome
	}
	control := manager.currentControl(binding.ID)
	if control == nil {
		return failure("controller_not_acquired", "the binding has no live manager-owned controller")
	}

	stepCtx, cancelStep := boundedContext(ctx, configurationStepTimeout)
	account, err := control.controller.AccountContext(stepCtx)
	cancelStep()
	if err != nil {
		return configurationReadFailure(err)
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	models, err := control.controller.ListModels(stepCtx)
	cancelStep()
	if err != nil {
		return configurationReadFailure(err)
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	thread, err := control.controller.Read(stepCtx, binding.NativeLocator, false)
	cancelStep()
	if err != nil {
		return configurationReadFailure(err)
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	accountAfterRead, err := control.controller.AccountContext(stepCtx)
	cancelStep()
	if err != nil {
		return configurationReadFailure(err)
	}
	if accountAfterRead != account {
		return failure("context_mismatch", "the provider account changed during configuration discovery")
	}
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	result := operations.ConfigurationOptionsResult{
		BindingID: binding.ID, Revision: binding.Revision, ObservedAt: observedAt,
		Requested: configurationPair(binding.RequestedSettings.Model, binding.RequestedSettings.ReasoningEffort),
		Effective: configurationPair(thread.Model, thread.ReasoningEffort),
		Models:    configurationModels(models),
	}

	// Fence the assembled observation against both durable revision changes and
	// replacement/death of the process-local control generation.
	manager.mu.Lock()
	if manager.controls[binding.ID] != control || controlDone(control) {
		manager.mu.Unlock()
		return failure("state_unknown", "the owned controller changed during configuration discovery")
	}
	current, readErr := manager.store.Get(ctx, binding.ID)
	if readErr != nil || current.Revision != binding.Revision || current.ActiveCommandID != "" || current.ControllerState != "ready" {
		manager.mu.Unlock()
		if readErr != nil {
			return storeFailure(readErr)
		}
		return failure("revision_conflict", "the binding changed during configuration discovery")
	}
	encoded, encodeErr := json.Marshal(result)
	manager.mu.Unlock()
	if encodeErr != nil || len(encoded) > maximumConfigurationResult {
		return failure("provider_unavailable", "the live configuration catalog exceeds the supported result bound")
	}
	return service.Outcome{Terminal: "succeeded", Result: result}
}

func (manager *NativeManager) configure(ctx context.Context, request ConfigureRequest) service.Outcome {
	if journal, found, err := manager.store.Journal(ctx, request.CommandID); err != nil {
		return failure("internal_error", "the operation journal could not be read")
	} else if found {
		return manager.replay(ctx, journal, request.InputDigest, "worker.configure", request.Input.BindingID)
	}
	current, err := manager.store.Get(ctx, request.Input.BindingID)
	if err != nil {
		return storeFailure(err)
	}
	if current.AdapterID == managedopencode.AdapterID {
		return manager.configureOpenCode(ctx, request, current)
	}
	if current.AdapterID == claude.AdapterID {
		return manager.configureClaude(ctx, request, current)
	}
	if current.AdapterID != codex.AdapterID {
		return failure("unsupported_operation", "live model and effort changes are not supported by this adapter")
	}
	control := manager.currentControl(current.ID)
	if control == nil {
		return failure("controller_not_acquired", "the binding has no live manager-owned controller")
	}
	readCtx, cancelRead := boundedContext(ctx, configurationStepTimeout)
	observed, err := control.controller.Read(readCtx, current.NativeLocator, false)
	cancelRead()
	if err != nil {
		return configurationReadFailure(err)
	}
	if observed.ID != current.NativeLocator {
		return failure("context_mismatch", "the current native read did not match the exact conversation")
	}
	// An omitted half of a Configure pair inherits a current native read,
	// never the old request or creation profile.
	base := cloneSettings(current.RequestedSettings)
	base.Model, base.ReasoningEffort = stringCopy(observed.Model), stringCopy(observed.ReasoningEffort)
	target, err := configureTarget(base, request.Input)
	if err != nil {
		return failure("context_mismatch", "the current native settings cannot supply the omitted Configure values")
	}
	binding, journal, replay, err := manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: "worker.configure", ExpectedRevision: request.Input.ExpectedRevision, TargetSettings: &target,
	})
	if err != nil {
		if errors.Is(err, store.ErrUnsafeState) {
			latest, readErr := manager.store.Get(ctx, request.Input.BindingID)
			if readErr == nil {
				if latest.ControllerState == "ready" && latest.TurnState == "working" {
					return failure("turn_active", "the worker has an active native turn")
				}
				if latest.ControllerState == "none" {
					return failure("controller_not_acquired", "the binding has no manager-owned controller")
				}
			}
		}
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, "worker.configure", request.Input.BindingID)
	}
	control = manager.currentControl(binding.ID)
	if control == nil {
		none, idle, unknown := "none", "idle", "unknown"
		return manager.finishFailurePatch(ctx, request.CommandID, "failed", "controller_not_acquired", "the manager-owned controller handle is absent", store.Patch{ControllerState: &none, TurnState: &idle, AttachmentState: &unknown})
	}

	stepCtx, cancelStep := boundedContext(ctx, configurationStepTimeout)
	account, err := control.controller.AccountContext(stepCtx)
	cancelStep()
	if err != nil {
		outcome := configurationReadFailure(err)
		return manager.finishFailure(ctx, request.CommandID, "failed", outcome.Code, outcome.Summary)
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	models, err := control.controller.ListModels(stepCtx)
	cancelStep()
	if err != nil {
		outcome := configurationReadFailure(err)
		return manager.finishFailure(ctx, request.CommandID, "failed", outcome.Code, outcome.Summary)
	}
	if !supportsConfiguration(models, *target.Model, *target.ReasoningEffort) {
		return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "the requested model and reasoning effort are not jointly supported")
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	thread, err := control.controller.Read(stepCtx, binding.NativeLocator, false)
	cancelStep()
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the exact native thread could not be read before configuration")
	}
	if thread.ID != binding.NativeLocator || (thread.Status.Type != "idle" && thread.Status.Type != "active") {
		return manager.finishFailure(ctx, request.CommandID, "failed", "state_unknown", "the exact native turn state could not be established")
	}
	if !manager.controlIsCurrent(binding.ID, control) {
		return manager.finishFailure(ctx, request.CommandID, "failed", "controller_not_acquired", "the manager-owned controller exited before configuration")
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	accountBeforeEffect, accountErr := control.controller.AccountContext(stepCtx)
	cancelStep()
	if accountErr != nil {
		outcome := configurationReadFailure(accountErr)
		return manager.finishFailure(ctx, request.CommandID, "failed", outcome.Code, outcome.Summary)
	}
	if accountBeforeEffect != account {
		return manager.finishFailure(ctx, request.CommandID, "failed", "context_mismatch", "the provider account changed during configuration")
	}

	if thread.Model == nil || thread.ReasoningEffort == nil || *thread.Model != *target.Model || *thread.ReasoningEffort != *target.ReasoningEffort {
		if err = manager.store.Advance(ctx, request.CommandID, "reserved", "settings_update_requested"); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native settings boundary could not be recorded")
		}
		stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
		manager.recordControl(ctx, binding.ID, turnlog.ControlModelChange, "requested")
		observation, updateErr := control.controller.UpdateSettings(stepCtx, binding.NativeLocator, *target.Model, *target.ReasoningEffort)
		cancelStep()
		if updateErr != nil {
			terminal, code, summary := classifyNativeEffect(updateErr)
			if terminal == "outcome_unknown" {
				return manager.finishFailurePatch(ctx, request.CommandID, terminal, code, summary, store.Patch{ClearEffectiveSettings: true})
			}
			return manager.finishFailure(ctx, request.CommandID, terminal, code, summary)
		}
		if observation.ThreadID != binding.NativeLocator || observation.Model != *target.Model || observation.ReasoningEffort != *target.ReasoningEffort {
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the native settings observation did not match the pinned thread", store.Patch{ClearEffectiveSettings: true})
		}
		stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
		accountAfterEffect, accountErr := control.controller.AccountContext(stepCtx)
		cancelStep()
		if accountErr != nil {
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the provider account could not be verified after configuration", store.Patch{ClearEffectiveSettings: true})
		}
		if accountAfterEffect != account {
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "context_mismatch", "the provider account changed during configuration", store.Patch{ClearEffectiveSettings: true})
		}
	}

	effective := effectiveConfiguration(target, account)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{RequestedSettings: &target, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func configurationStateFailure(binding store.Binding) *service.Outcome {
	if binding.ControllerState == "none" {
		outcome := failure("controller_not_acquired", "the binding has no manager-owned controller")
		return &outcome
	}
	if binding.BindingState != "managed" || binding.ConversationState != "available" || binding.ControllerState != "ready" || (binding.TurnState != "idle" && binding.TurnState != "working") {
		outcome := failure("state_unknown", "the binding state does not permit live configuration")
		return &outcome
	}
	return nil
}

func (manager *NativeManager) currentControl(bindingID string) *managedControl {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	control := manager.controls[bindingID]
	if control == nil || controlDone(control) {
		return nil
	}
	return control
}

func (manager *NativeManager) controlIsCurrent(bindingID string, control *managedControl) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.controls[bindingID] == control && !controlDone(control)
}

func controlDone(control *managedControl) bool {
	select {
	case <-control.controller.Done():
		return true
	default:
		return false
	}
}

func configurationReadFailure(err error) service.Outcome {
	if preflight, ok := codex.AsPreflightError(err); ok {
		return failure(string(preflight.Code), preflight.Summary)
	}
	return failure("provider_unavailable", "the live worker configuration could not be read")
}

func configureTarget(current store.Settings, input operations.ConfigureInput) (store.Settings, error) {
	if current.Sandbox == nil {
		return store.Settings{}, errors.New("incomplete requested settings")
	}
	result := cloneSettings(current)
	if input.Model != nil {
		result.Model = stringCopy(input.Model)
	}
	if input.ReasoningEffort != nil {
		result.ReasoningEffort = stringCopy(input.ReasoningEffort)
	}
	if result.Model == nil || result.ReasoningEffort == nil {
		return store.Settings{}, errors.New("incomplete native settings")
	}
	result.ObservedAt = nil
	return result, nil
}

func cloneSettings(settings store.Settings) store.Settings {
	return store.Settings{
		Model: stringCopy(settings.Model), ReasoningEffort: stringCopy(settings.ReasoningEffort),
		Sandbox: stringCopy(settings.Sandbox), AccountContext: stringCopy(settings.AccountContext),
	}
}

func stringCopy(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func supportsConfiguration(models []codex.ModelOption, model, effort string) bool {
	for _, option := range models {
		if option.Model != model {
			continue
		}
		for _, supported := range option.ReasoningEfforts {
			if supported == effort {
				return true
			}
		}
	}
	return false
}

func configurationModels(models []codex.ModelOption) []operations.ConfigurationModel {
	result := make([]operations.ConfigurationModel, 0, len(models))
	for _, model := range models {
		result = append(result, operations.ConfigurationModel{
			Model: model.Model, DisplayName: model.DisplayName, Hidden: model.Hidden,
			DefaultReasoningEffort: stringCopy(&model.DefaultReasoningEffort),
			ReasoningEfforts:       append([]string(nil), model.ReasoningEfforts...),
		})
	}
	return result
}

func configurationPair(model, effort *string) operations.ConfigurationPair {
	return operations.ConfigurationPair{Model: stringCopy(model), ReasoningEffort: stringCopy(effort)}
}

func effectiveConfiguration(target store.Settings, account string) store.Settings {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return store.Settings{
		Model: stringCopy(target.Model), ReasoningEffort: stringCopy(target.ReasoningEffort),
		Sandbox: stringCopy(target.Sandbox), AccountContext: stringCopy(&account), ObservedAt: &now,
	}
}
