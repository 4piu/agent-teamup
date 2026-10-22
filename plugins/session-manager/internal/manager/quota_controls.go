package manager

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/google/uuid"
)

func (manager *NativeManager) quotaBusy(ctx context.Context, binding store.Binding) service.Outcome {
	name := binding.ProfileID
	manager.mu.Lock()
	members := manager.members
	manager.mu.Unlock()
	if members != nil {
		if value, err := members.MemberDisplayName(ctx, binding.MemberID); err == nil && value != "" {
			name = value
		}
	}
	return failure("worker_busy", fmt.Sprintf("%s is in the middle of a turn. Try again when it's idle.", name))
}

func (manager *NativeManager) quotaControl(ctx context.Context, request MutationRequest) service.Outcome {
	lock := manager.dispatchLock(request.Input.BindingID)
	lock.Lock()
	defer lock.Unlock()
	before, err := manager.store.Get(ctx, request.Input.BindingID)
	if err != nil {
		return storeFailure(err)
	}
	if journal, found, err := manager.store.Journal(ctx, request.CommandID); err != nil {
		return storeFailure(err)
	} else if found {
		return manager.replayBinding(before, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	if before.ActiveCommandID != "" && before.ActiveCommandID != request.CommandID || before.TurnState != "idle" || (before.ControllerState != "ready" && before.ControllerState != "none") {
		return manager.quotaBusy(ctx, before)
	}
	if request.Operation == "worker.compact" && before.ControllerState == "none" {
		app := "This app"
		switch before.AdapterID {
		case claude.AdapterID:
			app = "Claude"
		case codex.AdapterID:
			app = "Codex"
		case acp.AdapterID:
			app = "Copilot"
		case managedopencode.AdapterID:
			app = "OpenCode"
		}
		return failure("unsupported_configuration", fmt.Sprintf("%s can't compact a conversation. Use Clear instead.", app))
	}
	binding, journal, replay, err := manager.reserveMutation(ctx, request)
	if err != nil {
		if err == store.ErrReserved {
			return manager.quotaBusy(ctx, before)
		}
		return storeFailure(err)
	}
	if replay || journal.Terminal != "" {
		return manager.replayBinding(binding, journal, request.InputDigest, request.Operation, request.Input.BindingID)
	}
	if request.Operation == "worker.compact" {
		return manager.compactConversation(ctx, request, binding)
	}
	running := before.ControllerState == "ready"
	if running {
		if outcome := manager.closeForClear(ctx, request, binding); outcome != nil {
			return *outcome
		}
	}
	binding, err = manager.store.ClearConversation(ctx, request.CommandID, running)
	if err != nil {
		return manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the new conversation boundary could not be recorded: "+err.Error())
	}
	if !running {
		done, err := manager.store.Complete(ctx, request.CommandID, "succeeded", store.Patch{})
		if err != nil {
			return terminalPersistenceFailure(err)
		}
		return service.Outcome{Terminal: "succeeded", Result: done.Projection()}
	}
	request.continueClear = true
	return manager.startCleared(ctx, request, binding)
}

func (manager *NativeManager) startCleared(ctx context.Context, request MutationRequest, binding store.Binding) service.Outcome {
	switch binding.AdapterID {
	case claude.AdapterID:
		return manager.acquireClaude(ctx, request)
	case codex.AdapterID:
		return manager.acquire(ctx, request)
	case acp.AdapterID:
		return manager.acquireCopilot(ctx, request)
	case managedopencode.AdapterID:
		return manager.acquireOpenCode(ctx, request)
	default:
		return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", "this app cannot clear a conversation")
	}
}

func (manager *NativeManager) compactConversation(ctx context.Context, request MutationRequest, binding store.Binding) service.Outcome {
	app := "This app"
	var err error
	switch binding.AdapterID {
	case claude.AdapterID:
		app = "Claude"
		manager.mu.Lock()
		control := manager.claudeControls[binding.ID]
		manager.mu.Unlock()
		if control != nil {
			if !control.controller.Idle() {
				busy := manager.quotaBusy(ctx, binding)
				return manager.finishFailure(ctx, request.CommandID, "failed", busy.Code, busy.Summary)
			}
			if err := manager.store.Advance(ctx, request.CommandID, "reserved", "compact_requested"); err != nil {
				return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native compaction boundary could not be recorded")
			}
			receipt, submitErr := control.controller.Submit(ctx, uuid.NewSHA1(claudeOnboardingNamespace, []byte("compact:"+request.CommandID)).String(), "/compact")
			if submitErr != nil {
				err = submitErr
			} else {
				result, waitErr := control.controller.WaitResult(ctx, receipt.MessageID)
				if waitErr == nil {
					_, e := manager.store.Complete(ctx, request.CommandID, "succeeded", store.Patch{Result: quotaJSON(result)})
					if e != nil {
						return terminalPersistenceFailure(e)
					}
					return service.Outcome{Terminal: "succeeded", Result: result}
				}
				err = waitErr
			}
		}
	case codex.AdapterID:
		app = "Codex"
		manager.mu.Lock()
		control := manager.controls[binding.ID]
		manager.mu.Unlock()
		if control != nil {
			if compact, ok := control.controller.(interface {
				Compact(context.Context, string) (any, error)
			}); ok {
				thread, readErr := control.controller.Read(ctx, binding.NativeLocator, false)
				if readErr != nil {
					err = readErr
				} else if thread.Status.Type != "idle" {
					busy := manager.quotaBusy(ctx, binding)
					return manager.finishFailure(ctx, request.CommandID, "failed", busy.Code, busy.Summary)
				} else {
					if err := manager.store.Advance(ctx, request.CommandID, "reserved", "compact_requested"); err != nil {
						return manager.finishFailure(ctx, request.CommandID, "failed", "internal_error", "the native compaction boundary could not be recorded")
					}
					result, compactErr := compact.Compact(ctx, binding.NativeLocator)
					if compactErr == nil {
						_, e := manager.store.Complete(ctx, request.CommandID, "succeeded", store.Patch{Result: quotaJSON(result)})
						if e != nil {
							return terminalPersistenceFailure(e)
						}
						return service.Outcome{Terminal: "succeeded", Result: result}
					}
					err = compactErr
				}
			}
		}
	case acp.AdapterID:
		app = "Copilot"
	case managedopencode.AdapterID:
		app = "OpenCode"
	}
	if err != nil {
		terminal := "failed"
		if native, ok := codex.AsControllerError(err); ok {
			if native.Code == -32601 {
				return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", fmt.Sprintf("%s can't compact a conversation. Use Clear instead.", app))
			}
			if native.Kind == codex.ErrorBusy {
				busy := manager.quotaBusy(ctx, binding)
				return manager.finishFailure(ctx, request.CommandID, "failed", busy.Code, busy.Summary)
			}
			if native.OutcomeUnknown {
				terminal = "outcome_unknown"
			}
		}
		if native, ok := claude.AsControllerError(err); ok && native.OutcomeUnknown {
			terminal = "outcome_unknown"
		}
		return manager.finishFailure(ctx, request.CommandID, terminal, "native_error", err.Error())
	}
	return manager.finishFailure(ctx, request.CommandID, "failed", "unsupported_configuration", fmt.Sprintf("%s can't compact a conversation. Use Clear instead.", app))
}

func quotaJSON(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }

func clearedProfile(profile config.Profile, binding store.Binding) config.Profile {
	if binding.EffectiveSettings.Model != nil {
		profile.Model = *binding.EffectiveSettings.Model
	} else if binding.RequestedSettings.Model != nil {
		profile.Model = *binding.RequestedSettings.Model
	}
	if binding.EffectiveSettings.ReasoningEffort != nil {
		profile.ReasoningEffort = *binding.EffectiveSettings.ReasoningEffort
	} else if binding.RequestedSettings.ReasoningEffort != nil {
		profile.ReasoningEffort = *binding.RequestedSettings.ReasoningEffort
	}
	if binding.EffectiveSettings.Sandbox != nil {
		profile.Sandbox = *binding.EffectiveSettings.Sandbox
	}
	return profile
}

func (manager *NativeManager) recordFreshIdentity(ctx context.Context, commandID, namespace, locator string) error {
	if err := manager.store.Advance(ctx, commandID, "reserved", "thread_start_requested"); err != nil {
		return err
	}
	if err := manager.store.SetNativeIdentity(ctx, commandID, namespace, locator); err != nil {
		return err
	}
	return manager.store.Advance(ctx, commandID, "native_identity_recorded", "reserved")
}

func (manager *NativeManager) closeForClear(ctx context.Context, request MutationRequest, binding store.Binding) *service.Outcome {
	fail := func(err error) *service.Outcome {
		out := manager.finishFailure(ctx, request.CommandID, "outcome_unknown", "state_unknown", "the old conversation could not be released: "+err.Error())
		return &out
	}
	busy := func() *service.Outcome {
		out := manager.quotaBusy(ctx, binding)
		out = manager.finishFailure(ctx, request.CommandID, "failed", out.Code, out.Summary)
		return &out
	}
	step, cancel := boundedContext(ctx, releaseStepTimeout)
	defer cancel()
	manager.mu.Lock()
	codexControl := manager.controls[binding.ID]
	claudeControl := manager.claudeControls[binding.ID]
	copilotControl := manager.copilotControls[binding.ID]
	openControl := manager.openCodeControls[binding.ID]
	manager.mu.Unlock()
	switch binding.AdapterID {
	case codex.AdapterID:
		if codexControl == nil {
			return fail(fmt.Errorf("controller is unavailable"))
		}
		thread, err := codexControl.controller.Read(step, binding.NativeLocator, false)
		if err != nil {
			return fail(err)
		}
		if thread.Status.Type != "idle" {
			return busy()
		}
		drained, err := codexControl.plane.Lifecycle().Drain(step)
		if err != nil {
			return fail(err)
		}
		if !drained.Graceful {
			return fail(fmt.Errorf("connector did not drain"))
		}
		thread, err = waitForIdleAfterDrain(step, codexControl.controller, binding.NativeLocator)
		if err != nil {
			return fail(err)
		}
		if thread.Status.Type != "idle" {
			return busy()
		}
		if err := manager.closeCapturedNative(step, codexControl.controller, codexControl.owner, codexControl.exit); err != nil {
			return fail(err)
		}
		if err := codexControl.plane.Close(); err != nil {
			return fail(err)
		}
		manager.mu.Lock()
		delete(manager.controls, binding.ID)
		manager.mu.Unlock()
	case claude.AdapterID:
		if claudeControl == nil {
			return fail(fmt.Errorf("controller is unavailable"))
		}
		if !claudeControl.controller.Idle() {
			return busy()
		}
		drained, err := claudeControl.plane.Lifecycle().Drain(step)
		if err != nil {
			return fail(err)
		}
		if !drained.Graceful {
			return fail(fmt.Errorf("connector did not drain"))
		}
		if err := claudeControl.controller.WaitIdle(step); err != nil {
			return fail(err)
		}
		if err := manager.closeCapturedNative(step, claudeControl.controller, claudeControl.owner, claudeControl.exit); err != nil {
			return fail(err)
		}
		if err := claudeControl.plane.Close(); err != nil {
			return fail(err)
		}
		manager.mu.Lock()
		delete(manager.claudeControls, binding.ID)
		manager.mu.Unlock()
	case acp.AdapterID:
		if copilotControl == nil {
			return fail(fmt.Errorf("controller is unavailable"))
		}
		if !copilotControl.controller.Idle() {
			return busy()
		}
		if err := copilotControl.bridge.Drain(step); err != nil {
			return fail(err)
		}
		if err := copilotControl.controller.WaitIdle(step); err != nil {
			return fail(err)
		}
		if err := copilotControl.bridge.Close(step); err != nil {
			return fail(err)
		}
		if err := manager.closeCapturedNative(step, copilotControl.controller, copilotControl.owner, copilotControl.exit); err != nil {
			return fail(err)
		}
		manager.mu.Lock()
		delete(manager.copilotControls, binding.ID)
		manager.mu.Unlock()
	case managedopencode.AdapterID:
		if openControl == nil {
			return fail(fmt.Errorf("controller is unavailable"))
		}
		active, err := openControl.controller.SessionActive(step, binding.NativeLocator)
		if err != nil {
			return fail(err)
		}
		if active {
			return busy()
		}
		if err := openControl.controller.DrainManaged(step, binding.NativeLocator); err != nil {
			return fail(err)
		}
		if err := openControl.controller.WaitIdle(step, binding.NativeLocator); err != nil {
			return fail(err)
		}
		if err := manager.closeCapturedNative(step, openControl.controller, openControl.owner, openControl.exit); err != nil {
			return fail(err)
		}
		manager.mu.Lock()
		delete(manager.openCodeControls, binding.ID)
		manager.mu.Unlock()
	default:
		return fail(fmt.Errorf("unsupported app"))
	}
	return nil
}
