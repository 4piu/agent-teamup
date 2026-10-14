package manager

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	teamupopencode "github.com/4piu/agent-teamup/opencodebootstrap"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
)

type spawnModel struct {
	Model            string   `json:"model"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
}

type spawnHarness struct {
	HarnessID              string       `json:"harness_id"`
	AvailabilityCode       string       `json:"availability_code"`
	Reason                 *string      `json:"reason"`
	ModelSelection         string       `json:"model_selection"`
	DefaultModel           *string      `json:"default_model"`
	DefaultReasoningEffort *string      `json:"default_reasoning_effort"`
	Models                 []spawnModel `json:"models"`
}

type spawnOptionsResult struct {
	ObservedAt string         `json:"observed_at"`
	Harnesses  []spawnHarness `json:"harnesses"`
}

func (manager *NativeManager) SpawnOptions(ctx context.Context, request SpawnOptionsRequest) service.Outcome {
	result := spawnOptionsResult{Harnesses: make([]spawnHarness, 0, 4)}
	for _, id := range []string{"codex", "claude", "copilot", "opencode"} {
		if request.Input.HarnessID != "" && request.Input.HarnessID != id {
			continue
		}
		entry := spawnHarness{
			HarnessID: id, AvailabilityCode: "unverified", ModelSelection: "unavailable",
			Models: make([]spawnModel, 0),
		}
		switch id {
		case "codex":
			manager.observeCodexSpawnOptions(ctx, &entry)
		case "claude", "copilot":
			entry.Reason = textPointer("native defaults will be requested; installation and authentication are checked at launch, and no validated model catalog is available")
		case "opencode":
			manager.observeOpenCodeSpawnOptions(ctx, &entry)
		}
		result.Harnesses = append(result.Harnesses, entry)
	}
	result.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maximumConfigurationResult {
		return failure("provider_unavailable", "the worker spawn catalog exceeds the supported result bound")
	}
	return service.Outcome{Terminal: "succeeded", Result: result}
}

// codexProbeProfile prepares a read-only catalog probe of the project
// workspace, or says why setup is required.
func (manager *NativeManager) codexProbeProfile() (config.Profile, string) {
	if manager.config.Workspace == "" {
		return config.Profile{}, "the project workspace is unavailable"
	}
	resolved, err := resolveExecutable("", "codex")
	if err != nil {
		return config.Profile{}, "Codex is not installed"
	}
	version, _ := exactCodexVersion(resolved)
	return config.Profile{Adapter: config.CodexAdapterID, SupportedVersion: version, Workspace: manager.config.Workspace, CodexBinary: resolved}, ""
}

// openCodeProbeProfile is codexProbeProfile for OpenCode.
func (manager *NativeManager) openCodeProbeProfile() (config.Profile, string) {
	if manager.openCodeRuntime == nil || manager.config.Workspace == "" {
		return config.Profile{}, "OpenCode runtime or project workspace is unavailable"
	}
	executable, err := exec.LookPath("opencode")
	if err != nil {
		return config.Profile{}, "OpenCode is not installed"
	}
	teamupExecutable, err := resolveTeamupExecutable("", manager.config.Workspace)
	if err != nil {
		return config.Profile{}, "Teamup project executable is unavailable"
	}
	if _, err := teamupopencode.PlanManagedBootstrap(manager.config.Workspace, teamupExecutable); err != nil {
		return config.Profile{}, "the owned OpenCode project connector cannot be prepared safely"
	}
	return config.Profile{Adapter: config.OpenCodeAdapterID, Workspace: manager.config.Workspace, OpenCodeBinary: executable}, ""
}

func (manager *NativeManager) observeCodexSpawnOptions(ctx context.Context, entry *spawnHarness) {
	prepared, setup := manager.codexProbeProfile()
	if setup != "" {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer(setup)
		return
	}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, finish, err := launchCatalogProbe(probeCtx, manager, prepared, manager.runtime.LaunchProbe)
	defer finish()
	if err != nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("the Codex App Server could not be started")
		return
	}
	models, err := controller.ListModels(probeCtx)
	if err != nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("Codex did not return a complete model catalog")
		return
	}
	var preflightModel *codex.ModelOption
	for index := range models {
		model := &models[index]
		if model.Hidden {
			continue
		}
		if preflightModel == nil {
			preflightModel = model
		}
		entry.Models = append(entry.Models, spawnModel{Model: model.Model, ReasoningEfforts: append(make([]string, 0, len(model.ReasoningEfforts)), model.ReasoningEfforts...)})
	}
	entry.ModelSelection = "catalog"
	if preflightModel == nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("Codex returned no selectable models")
		return
	}
	_, err = controller.Preflight(probeCtx, codex.PreflightOptions{
		CWD: prepared.Workspace, Model: preflightModel.Model, ReasoningEffort: preflightModel.DefaultReasoningEffort,
	})
	if err != nil {
		if preflight, known := codex.AsPreflightError(err); known {
			entry.AvailabilityCode = string(preflight.Code)
			entry.Reason = textPointer(preflight.Summary)
		} else {
			entry.AvailabilityCode = "provider_unavailable"
			entry.Reason = textPointer("Codex preflight could not be completed")
		}
		return
	}
	entry.AvailabilityCode = "ready"
	entry.Reason = textPointer("the native default model is not observable; select a model from the catalog")
}

func (manager *NativeManager) observeOpenCodeSpawnOptions(ctx context.Context, entry *spawnHarness) {
	profile, setup := manager.openCodeProbeProfile()
	if setup != "" {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer(setup)
		return
	}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, finish, err := launchCatalogProbe(probeCtx, manager, profile, manager.openCodeRuntime.LaunchProbe)
	defer finish()
	if err != nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("the OpenCode service could not be started")
		return
	}
	models, err := controller.ListModels(probeCtx)
	if err != nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("OpenCode did not return a complete model catalog")
		return
	}
	for _, model := range models {
		entry.Models = append(entry.Models, spawnModel{Model: model.Model, ReasoningEfforts: append(make([]string, 0, len(model.Variants)), model.Variants...)})
	}
	entry.ModelSelection = "catalog"
	if len(models) == 0 {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("OpenCode returned no enabled models")
		return
	}
	entry.AvailabilityCode = "ready"
	entry.Reason = textPointer("the native default model is not observable; select a model from the catalog")
}

func textPointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
