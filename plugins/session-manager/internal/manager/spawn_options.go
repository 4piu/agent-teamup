package manager

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	teamupopencode "github.com/4piu/agent-teamup/internal/connectors/opencode"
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

func (manager *NativeManager) observeCodexSpawnOptions(ctx context.Context, entry *spawnHarness) {
	if manager.config.Workspace == "" {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("the project workspace is unavailable")
		return
	}
	resolved, err := resolveExecutable("", "codex")
	if err != nil {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("Codex is not installed")
		return
	}
	version, err := exactCodexVersion(resolved)
	if err != nil {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("the installed Codex version is not one of the exact managed versions")
		return
	}
	prepared := config.Profile{Adapter: config.CodexAdapterID, SupportedVersion: version, Workspace: manager.config.Workspace, CodexBinary: resolved}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, err := manager.runtime.Launch(probeCtx, prepared)
	if err != nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("the pinned Codex App Server could not be started")
		return
	}
	defer controller.Close(context.Background())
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
	if manager.openCodeRuntime == nil || manager.config.Workspace == "" {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("OpenCode runtime or project workspace is unavailable")
		return
	}
	executable, err := exec.LookPath("opencode")
	if err != nil {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("OpenCode is not installed")
		return
	}
	versionCtx, cancelVersion := context.WithTimeout(ctx, 5*time.Second)
	versionOutput, versionErr := exec.CommandContext(versionCtx, executable, "--version").Output()
	cancelVersion()
	if versionErr != nil || len(versionOutput) > 4096 || !hasExactVersionToken(string(versionOutput), config.OpenCodePinnedVersion) {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("the installed OpenCode version is not the exact managed version")
		return
	}
	teamupExecutable, err := resolveExecutable("", "teamup")
	if err != nil {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("Teamup project executable is unavailable")
		return
	}
	if _, err := teamupopencode.PlanBootstrap(manager.config.Workspace, teamupExecutable); err != nil {
		entry.AvailabilityCode = "setup_required"
		entry.Reason = textPointer("the owned OpenCode project connector cannot be prepared safely")
		return
	}
	profile := config.Profile{Adapter: config.OpenCodeAdapterID, SupportedVersion: config.OpenCodePinnedVersion, Workspace: manager.config.Workspace, OpenCodeBinary: executable}
	probeCtx, cancel := boundedContext(ctx, controllerStartupTimeout)
	defer cancel()
	controller, err := manager.openCodeRuntime.Launch(probeCtx, profile)
	if err != nil {
		entry.AvailabilityCode = "provider_unavailable"
		entry.Reason = textPointer("the OpenCode service could not be started")
		return
	}
	defer controller.Close(context.Background())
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

func hasExactVersionToken(output, version string) bool {
	for _, field := range strings.Fields(output) {
		if field == version || field == "v"+version {
			return true
		}
	}
	return false
}

func textPointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
