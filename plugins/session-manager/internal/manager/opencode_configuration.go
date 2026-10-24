package manager

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

func (manager *NativeManager) configureOpenCodeOptions(ctx context.Context, binding store.Binding) service.Outcome {
	if outcome := configurationStateFailure(binding); outcome != nil {
		return *outcome
	}
	control := manager.currentOpenCodeControl(binding.ID)
	if control == nil {
		return failure("controller_not_acquired", "the binding has no live manager-owned OpenCode service")
	}
	stepCtx, cancelStep := boundedContext(ctx, configurationStepTimeout)
	models, err := control.controller.ListModels(stepCtx)
	cancelStep()
	if err != nil {
		return failure("provider_unavailable", "the live OpenCode model catalog could not be read")
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	session, err := control.controller.GetSession(stepCtx, binding.NativeLocator)
	cancelStep()
	if err != nil {
		return failure("state_unknown", "the exact OpenCode session could not be read")
	}
	var effectiveModel, effectiveVariant *string
	if session.Model != nil {
		model := session.Model.ProviderID + "/" + session.Model.ID
		effectiveModel = &model
		if session.Model.Variant != "" {
			effectiveVariant = stringCopy(&session.Model.Variant)
		}
	}
	result := operations.ConfigurationOptionsResult{
		BindingID: binding.ID, Revision: binding.Revision, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Requested: configurationPair(binding.RequestedSettings.Model, binding.RequestedSettings.ReasoningEffort),
		Effective: configurationPair(effectiveModel, effectiveVariant),
		Models:    openCodeConfigurationModels(models),
	}

	manager.mu.Lock()
	if manager.openCodeControls[binding.ID] != control || openCodeControlDone(control) {
		manager.mu.Unlock()
		return failure("state_unknown", "the owned OpenCode service changed during configuration discovery")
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
		return failure("provider_unavailable", "the live OpenCode model catalog exceeds the supported result bound")
	}
	return service.Outcome{Terminal: "succeeded", Result: result}
}

func (manager *NativeManager) configureOpenCode(ctx context.Context, request ConfigureRequest, current store.Binding) service.Outcome {
	if outcome := configurationStateFailure(current); outcome != nil {
		return *outcome
	}
	control := manager.currentOpenCodeControl(current.ID)
	if control == nil {
		return failure("controller_not_acquired", "the binding has no live manager-owned OpenCode service")
	}
	stepCtx, cancelStep := boundedContext(ctx, configurationStepTimeout)
	models, err := control.controller.ListModels(stepCtx)
	cancelStep()
	if err != nil {
		return failure("provider_unavailable", "the live OpenCode model catalog could not be read")
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	session, err := control.controller.GetSession(stepCtx, current.NativeLocator)
	cancelStep()
	if err != nil || session.ID != current.NativeLocator {
		return failure("state_unknown", "the exact OpenCode session could not be established")
	}
	if current.RequestedSettings.Sandbox == nil {
		return failure("state_unknown", "the worker's non-model policy could not be established")
	}
	base := effectiveOpenCodeSettings(session, config.Profile{Sandbox: *current.RequestedSettings.Sandbox})
	target, targetRef, targetErr := openCodeConfigureTarget(base, request.Input, models)
	if targetErr != nil {
		return failure("unsupported_configuration", targetErr.Error())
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
	if !manager.openCodeControlIsCurrent(binding.ID, control) {
		return manager.finishFailure(ctx, request.CommandID, "failed", "controller_not_acquired", "the manager-owned OpenCode service exited before configuration")
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	active, activeErr := control.controller.SessionActive(stepCtx, binding.NativeLocator)
	cancelStep()
	if activeErr != nil {
		return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "the OpenCode session activity could not be established")
	}
	if active {
		return manager.finishFailure(ctx, request.CommandID, "failed", "turn_active", "the worker has an active native turn")
	}

	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	observed, err := control.controller.GetSession(stepCtx, binding.NativeLocator)
	cancelStep()
	if err != nil || observed.ID != binding.NativeLocator {
		return manager.finishFailure(ctx, request.CommandID, "failed", "state_unknown", "the exact OpenCode session could not be confirmed before configuration")
	}
	if !sameOpenCodeModel(observed.Model, &targetRef) {
		if err = manager.store.Advance(ctx, request.CommandID, "reserved", "settings_update_requested"); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native settings boundary could not be recorded")
		}
		if !manager.openCodeControlIsCurrent(binding.ID, control) {
			return manager.finishFailure(ctx, request.CommandID, "failed", "controller_not_acquired", "the manager-owned OpenCode service exited before configuration")
		}
		stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
		manager.recordControl(ctx, binding.ID, turnlog.ControlModelChange, "requested")
		observed, err = control.controller.SwitchModel(stepCtx, binding.NativeLocator, targetRef)
		cancelStep()
		if err != nil {
			var switchFailure *managedopencode.ModelSwitchError
			if errors.As(err, &switchFailure) && switchFailure.DefiniteNoEffect {
				return manager.finishFailure(ctx, request.CommandID, "failed", "provider_unavailable", "OpenCode rejected the model switch before applying it")
			}
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode model switch could not be verified", store.Patch{ClearEffectiveSettings: true})
		}
	}
	if observed.ID != binding.NativeLocator || observed.Model == nil || !sameOpenCodeModel(observed.Model, &targetRef) {
		return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the OpenCode model observation did not match the pinned session", store.Patch{ClearEffectiveSettings: true})
	}
	effective := effectiveOpenCodeConfiguration(target, *observed.Model)
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{RequestedSettings: &target, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

func (manager *NativeManager) currentOpenCodeControl(bindingID string) *managedOpenCodeControl {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	control := manager.openCodeControls[bindingID]
	if control == nil || openCodeControlDone(control) {
		return nil
	}
	return control
}

func (manager *NativeManager) openCodeControlIsCurrent(bindingID string, control *managedOpenCodeControl) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.openCodeControls[bindingID] == control && !openCodeControlDone(control)
}

func openCodeControlDone(control *managedOpenCodeControl) bool {
	select {
	case <-control.controller.Done():
		return true
	default:
		return false
	}
}

func openCodeConfigurationModels(models []managedopencode.ModelOption) []operations.ConfigurationModel {
	result := make([]operations.ConfigurationModel, 0, len(models))
	for _, model := range models {
		result = append(result, operations.ConfigurationModel{
			Model: model.Model, DisplayName: model.DisplayName, Hidden: false,
			DefaultReasoningEffort: nil, ReasoningEfforts: append([]string(nil), model.Variants...),
		})
	}
	return result
}

func openCodeConfigureTarget(current store.Settings, input operations.ConfigureInput, models []managedopencode.ModelOption) (store.Settings, managedopencode.ModelRef, error) {
	if (current.Model == nil && input.Model == nil) || current.Sandbox == nil {
		return store.Settings{}, managedopencode.ModelRef{}, errors.New("the current native settings cannot supply the omitted Configure values")
	}
	target := cloneSettings(current)
	modelChanged := input.Model != nil && (current.Model == nil || *input.Model != *current.Model)
	if input.Model != nil {
		target.Model = stringCopy(input.Model)
	}
	option := findOpenCodeModel(models, *target.Model)
	if option == nil {
		return store.Settings{}, managedopencode.ModelRef{}, errors.New("the requested OpenCode model is not enabled in this workspace")
	}
	// Default (no variant) is valid for every model: the model reference is sent without a variant and OpenCode uses the
	// model's own default. A named level is checked against the model's own levels only when one is given. A model change
	// that keeps the current effort falls back to Default when the target model does not list that level.
	if input.ReasoningEffort != nil {
		target.ReasoningEffort = stringCopy(input.ReasoningEffort)
	} else if modelChanged && target.ReasoningEffort != nil && !containsString(option.Variants, *target.ReasoningEffort) {
		target.ReasoningEffort = nil
	}
	if target.ReasoningEffort != nil && *target.ReasoningEffort == "" {
		target.ReasoningEffort = nil
	}
	if target.ReasoningEffort != nil && !containsString(option.Variants, *target.ReasoningEffort) {
		if len(option.Variants) == 0 {
			return store.Settings{}, managedopencode.ModelRef{}, errors.New("the requested OpenCode model exposes no named native variant")
		}
		return store.Settings{}, managedopencode.ModelRef{}, errors.New("the requested OpenCode model and native variant are not jointly supported")
	}
	provider, modelID, found := strings.Cut(*target.Model, "/")
	if !found || provider == "" || modelID == "" {
		return store.Settings{}, managedopencode.ModelRef{}, errors.New("the requested OpenCode model reference is invalid")
	}
	variant := ""
	if target.ReasoningEffort != nil {
		variant = *target.ReasoningEffort
	}
	target.ObservedAt = nil
	return target, managedopencode.ModelRef{ProviderID: provider, ID: modelID, Variant: variant}, nil
}

func findOpenCodeModel(models []managedopencode.ModelOption, target string) *managedopencode.ModelOption {
	for index := range models {
		if models[index].Model == target {
			return &models[index]
		}
	}
	return nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func effectiveOpenCodeConfiguration(target store.Settings, model managedopencode.ModelRef) store.Settings {
	modelName := model.ProviderID + "/" + model.ID
	var variant *string
	if canonical := canonicalOpenCodeVariant(model.Variant); canonical != "" {
		variant = &canonical
	}
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	return store.Settings{
		Model: &modelName, ReasoningEffort: variant, Sandbox: stringCopy(target.Sandbox),
		AccountContext: stringCopy(target.AccountContext), ObservedAt: &observed,
	}
}
