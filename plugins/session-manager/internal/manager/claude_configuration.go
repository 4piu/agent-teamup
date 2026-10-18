package manager

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// claudeConfigurationController is the native model switch a managed Claude
// controller may offer. It is optional: a controller without it keeps the
// existing unsupported-operation answer.
//
// Decision: switch the model of the running native session (set_model),
// model only, while idle. Serves: moving a managed Claude worker to another
// model (Sonnet) in the same process and conversation. Evidence: recorded
// Claude Code 2.1.288 sessions switch with set_model, list models with
// list_models and report the applied model with get_settings; the owner
// accepted the in-session switch and its native validation call. Alternatives: a restart
// or resume with another --model changes a working process; an effort
// setter would need a second mutation with partial outcomes. Cost: each
// switch makes one native validation call to the new model, and an uncertain
// switch is never repeated automatically.
type claudeConfigurationController interface {
	ListModels(context.Context) ([]claude.ModelOption, error)
	GetAppliedSettings(context.Context) (claude.AppliedSettings, error)
	SetModel(context.Context, string) (claude.AppliedSettings, error)
}

func (manager *NativeManager) configureClaudeOptions(ctx context.Context, binding store.Binding) service.Outcome {
	if outcome := configurationStateFailure(binding); outcome != nil {
		return *outcome
	}
	control, configurator := manager.currentClaudeConfigurator(binding.ID)
	if control == nil {
		return failure("controller_not_acquired", "the binding has no live manager-owned Claude controller")
	}
	if configurator == nil {
		return failure("unsupported_operation", "live model changes are not supported by this Claude controller")
	}
	stepCtx, cancelStep := boundedContext(ctx, configurationStepTimeout)
	options, err := configurator.ListModels(stepCtx)
	cancelStep()
	if err != nil {
		return failure("provider_unavailable", "the live Claude model list could not be read")
	}
	models, err := claudeConfigurationModels(options)
	if err != nil {
		return failure("provider_unavailable", err.Error())
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	applied, err := configurator.GetAppliedSettings(stepCtx)
	cancelStep()
	if err != nil {
		return failure("provider_unavailable", "the live Claude settings could not be read")
	}
	if applied.SessionID != binding.NativeLocator {
		return failure("context_mismatch", "the live Claude settings did not come from the exact conversation")
	}
	result := operations.ConfigurationOptionsResult{
		BindingID: binding.ID, Revision: binding.Revision, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Requested: configurationPair(binding.RequestedSettings.Model, binding.RequestedSettings.ReasoningEffort),
		Effective: configurationPair(applied.Model, applied.Effort),
		Models:    models,
	}

	manager.mu.Lock()
	if manager.claudeControls[binding.ID] != control || claudeControlDone(control) {
		manager.mu.Unlock()
		return failure("state_unknown", "the owned Claude controller changed during configuration discovery")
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
		return failure("provider_unavailable", "the live Claude model list exceeds the supported result bound")
	}
	return service.Outcome{Terminal: "succeeded", Result: result}
}

func (manager *NativeManager) configureClaude(ctx context.Context, request ConfigureRequest, current store.Binding) service.Outcome {
	if request.Input.ReasoningEffort != nil {
		return failure("unsupported_configuration", "Claude model changes do not set reasoning effort")
	}
	if request.Input.Model == nil {
		return failure("unsupported_configuration", "a Claude model change needs a model")
	}
	if outcome := configurationStateFailure(current); outcome != nil {
		return *outcome
	}
	if current.RequestedSettings.Sandbox == nil {
		return failure("state_unknown", "the worker's non-model policy could not be established")
	}
	control, configurator := manager.currentClaudeConfigurator(current.ID)
	if control == nil {
		return failure("controller_not_acquired", "the binding has no live manager-owned Claude controller")
	}
	if configurator == nil {
		return failure("unsupported_operation", "live model changes are not supported by this Claude controller")
	}
	stepCtx, cancelStep := boundedContext(ctx, configurationStepTimeout)
	options, err := configurator.ListModels(stepCtx)
	cancelStep()
	if err != nil {
		return failure("provider_unavailable", "the live Claude model list could not be read")
	}
	if _, err = claudeConfigurationModels(options); err != nil {
		return failure("provider_unavailable", err.Error())
	}
	stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
	before, err := configurator.GetAppliedSettings(stepCtx)
	cancelStep()
	if err != nil {
		return failure("provider_unavailable", "the live Claude settings could not be read")
	}
	if before.SessionID != current.NativeLocator {
		return failure("context_mismatch", "the live Claude settings did not come from the exact conversation")
	}
	model, err := claudeTargetModel(options, *request.Input.Model)
	if err != nil {
		return failure("unsupported_configuration", err.Error())
	}
	// The requested effort and non-model policy stay as requested; only the
	// model changes.
	target := cloneSettings(current.RequestedSettings)
	target.Model = &model
	target.ObservedAt = nil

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
	if !manager.claudeControlIsCurrent(binding.ID, control) {
		return manager.finishFailure(ctx, request.CommandID, "failed", "controller_not_acquired", "the manager-owned Claude controller exited before configuration")
	}

	applied := before
	if before.Model == nil || *before.Model != model {
		if err = manager.store.Advance(ctx, request.CommandID, "reserved", "settings_update_requested"); err != nil {
			return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native settings boundary could not be recorded")
		}
		stepCtx, cancelStep = boundedContext(ctx, configurationStepTimeout)
		manager.recordControl(ctx, binding.ID, turnlog.ControlModelChange, "requested")
		applied, err = configurator.SetModel(stepCtx, model)
		cancelStep()
		// A controller replaced or ended once set_model may have been written
		// leaves the outcome unknown, whatever the switch reported.
		if native, ok := claude.AsControllerError(err); err != nil && !(ok && native.DefiniteNoEffect) && !manager.claudeControlIsCurrent(binding.ID, control) {
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the manager-owned Claude controller changed during configuration", store.Patch{ClearEffectiveSettings: true})
		}
		if err != nil {
			return manager.finishClaudeSwitchFailure(ctx, request.CommandID, binding.NativeLocator, before, err)
		}
		if !manager.claudeControlIsCurrent(binding.ID, control) {
			return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the manager-owned Claude controller changed during configuration", store.Patch{ClearEffectiveSettings: true})
		}
	}
	if applied.SessionID != binding.NativeLocator || applied.Model == nil || *applied.Model != model || !storableEffective(applied) {
		return manager.finishFailurePatch(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the Claude settings read after the switch did not show the requested model", store.Patch{ClearEffectiveSettings: true})
	}
	observed := applied.ObservedAt.UTC().Format(time.RFC3339Nano)
	effective := store.Settings{
		Model: stringCopy(applied.Model), ReasoningEffort: stringCopy(applied.Effort),
		Sandbox: stringCopy(target.Sandbox), AccountContext: stringCopy(target.AccountContext), ObservedAt: &observed,
	}
	persistCtx, cancelPersist := persistenceContext(ctx)
	done, err := manager.store.Complete(persistCtx, request.CommandID, "succeeded", store.Patch{RequestedSettings: &target, EffectiveSettings: &effective})
	cancelPersist()
	if err != nil {
		return terminalPersistenceFailure(err)
	}
	return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
}

// finishClaudeSwitchFailure classifies a SetModel error. Before the write
// it is a definite failure. Claude's catalog_unknown refusal is definite
// only when the settings read after it show the model from before; any
// other error after the write is unknown, and nothing repeats the switch.
func (manager *NativeManager) finishClaudeSwitchFailure(ctx context.Context, commandID, locator string, before claude.AppliedSettings, err error) service.Outcome {
	native, ok := claude.AsControllerError(err)
	if ok && native.DefiniteNoEffect {
		if errors.Is(err, claude.ErrNotIdle) {
			return manager.finishFailure(ctx, commandID, "failed", "turn_active", "the worker has an active native turn")
		}
		return manager.finishFailure(ctx, commandID, "failed", "state_unknown", "the Claude session could not take a model change")
	}
	var refusal *claude.ModelRefusal
	if errors.As(err, &refusal) && refusal.Code == "catalog_unknown" && refusal.Applied != nil &&
		refusal.Applied.SessionID == locator && sameOptionalText(refusal.Applied.Model, before.Model) {
		return manager.finishFailure(ctx, commandID, "failed", "unsupported_configuration", "Claude did not accept the requested model; the model is unchanged")
	}
	return manager.finishFailurePatch(ctx, commandID, "outcome_unknown", "state_unknown", "the Claude model switch could not be verified", store.Patch{ClearEffectiveSettings: true})
}

// claudeConfigurationModels maps the session's model list to the existing
// configuration rows: one row per resolved model ID, in native order. When
// several aliases resolve to one ID, a non-"default" alias names the row.
// Effort is not offered, because this slice changes the model only.
func claudeConfigurationModels(options []claude.ModelOption) ([]operations.ConfigurationModel, error) {
	rows := make([]operations.ConfigurationModel, 0, len(options))
	index := map[string]int{}
	defaultLabel := map[string]bool{}
	for _, option := range options {
		if !configurationText(option.ResolvedModel, 128) || !configurationText(option.DisplayName, 256) || !configurationText(option.Value, 128) {
			return nil, errors.New("the live Claude model list is malformed")
		}
		if at, seen := index[option.ResolvedModel]; seen {
			if defaultLabel[option.ResolvedModel] && option.Value != "default" {
				rows[at].DisplayName = option.DisplayName
				defaultLabel[option.ResolvedModel] = false
			}
			continue
		}
		index[option.ResolvedModel] = len(rows)
		defaultLabel[option.ResolvedModel] = option.Value == "default"
		rows = append(rows, operations.ConfigurationModel{
			Model: option.ResolvedModel, DisplayName: option.DisplayName, Hidden: false,
			DefaultReasoningEffort: nil, ReasoningEfforts: []string{},
		})
	}
	return rows, nil
}

// claudeTargetModel resolves an alias the session offers to its model ID.
// Any other name is sent as given: Claude's own validation decides, and the
// readback must show exactly it.
func claudeTargetModel(options []claude.ModelOption, input string) (string, error) {
	resolved := ""
	for _, option := range options {
		if option.Value != input {
			continue
		}
		if resolved != "" && resolved != option.ResolvedModel {
			return "", errors.New("the model alias is ambiguous in the live Claude model list")
		}
		resolved = option.ResolvedModel
	}
	if resolved == "" {
		resolved = input
	}
	if !configurationText(resolved, 128) {
		return "", errors.New("the requested Claude model name is invalid")
	}
	return resolved, nil
}

// storableEffective reports whether the readback fits the stored effective
// settings bounds.
func storableEffective(applied claude.AppliedSettings) bool {
	return (applied.Model == nil || len(*applied.Model) <= 256) && (applied.Effort == nil || len(*applied.Effort) <= 128)
}

func configurationText(value string, limit int) bool {
	if value == "" || len(value) > limit || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r == 0 {
			return false
		}
	}
	return true
}

func sameOptionalText(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// currentClaudeConfigurator returns the live Claude control and, when its
// controller offers it, the model switch.
func (manager *NativeManager) currentClaudeConfigurator(bindingID string) (*managedClaudeControl, claudeConfigurationController) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	control := manager.claudeControls[bindingID]
	if control == nil || claudeControlDone(control) {
		return nil, nil
	}
	configurator, _ := control.controller.(claudeConfigurationController)
	return control, configurator
}

func (manager *NativeManager) claudeControlIsCurrent(bindingID string, control *managedClaudeControl) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.claudeControls[bindingID] == control && !claudeControlDone(control)
}

func claudeControlDone(control *managedClaudeControl) bool {
	select {
	case <-control.controller.Done():
		return true
	default:
		return false
	}
}
