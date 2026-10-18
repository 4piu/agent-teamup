package manager

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
)

const directProfileID = "direct"

// The managed adapter version is Teamup's connector protocol version, not a
// native harness release. Native release observations never gate admission.
const managedAdapterVersion = "1"

var errUnobservedDefaultModel = errors.New("the native default model cannot be verified; select an explicit model from worker.spawn-options")

func adapterForHarness(harness string) (string, string, bool) {
	switch harness {
	case "codex":
		return config.CodexAdapterID, "", true
	case "claude":
		return config.ClaudeAdapterID, "", true
	case "copilot":
		return config.CopilotAdapterID, "", true
	case "opencode":
		return config.OpenCodeAdapterID, "", true
	case "cursor": // Candidate adapter exercised only through package fixtures.
		return config.CursorAdapterID, "", true
	default:
		return "", "", false
	}
}

func (manager *NativeManager) selectedProfile(harnessID, profileID string, model, effort *string, enrollment bool) (config.Profile, string, error) {
	adapter, version, supported := adapterForHarness(harnessID)
	if harnessID == "candidate" && profileID != "" {
		if candidate, found := manager.config.Profiles[profileID]; found {
			switch candidate.Adapter {
			case config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID:
				adapter, version, supported = candidate.Adapter, "", true
			}
		}
	}
	if !supported {
		return config.Profile{}, "", errors.New("unsupported harness")
	}
	fromPreset := profileID != ""
	if !enrollment && !fromPreset && model == nil && (adapter == config.CodexAdapterID || adapter == config.OpenCodeAdapterID) {
		// Their model catalogs do not identify a default. Selecting the first
		// catalog entry would silently turn an omitted choice into a guess.
		return config.Profile{}, "", errUnobservedDefaultModel
	}
	var profile config.Profile
	if profileID != "" {
		var found bool
		profile, found = manager.config.Profiles[profileID]
		if !found {
			return config.Profile{}, "", errors.New("named worker profile is unavailable in the loaded settings; after editing session-manager.json, restart the server or disable and re-enable teamup.session-manager")
		}
		if profile.Adapter != adapter {
			return config.Profile{}, "", errors.New("worker profile harness differs from the request")
		}
		if manager.config.Workspace != "" {
			profile.Workspace = manager.config.Workspace
		}
		// A preset's recorded release is not proof of the executable selected
		// for this run. Preserve an empty diagnostic until observed.
		profile.SupportedVersion = ""
	} else {
		if manager.config.Workspace == "" {
			return config.Profile{}, "", errors.New("project workspace is unavailable for a direct worker")
		}
		profileID = directProfileID
		profile = config.Profile{
			Adapter: adapter, SupportedVersion: version, Workspace: manager.config.Workspace,
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}
		if adapter == config.CodexAdapterID {
			binary, err := resolveExecutable("", "codex")
			if err != nil {
				return config.Profile{}, "", errors.New("Codex executable is unavailable")
			}
			profile.CodexBinary = binary
			profile.SupportedVersion, _ = exactCodexVersion(binary)
		}
	}
	if model != nil {
		if (adapter == config.ClaudeAdapterID || adapter == config.CopilotAdapterID) && (!fromPreset || *model != profile.Model) {
			return config.Profile{}, "", errors.New("this harness cannot validate an explicit model before native creation")
		}
		profile.Model = *model
	}
	if effort != nil {
		if (adapter == config.ClaudeAdapterID || adapter == config.CopilotAdapterID) && (!fromPreset || *effort != profile.ReasoningEffort) {
			return config.Profile{}, "", errors.New("this harness cannot validate an explicit reasoning effort before native creation")
		}
		profile.ReasoningEffort = *effort
	}
	if (adapter == config.ClaudeAdapterID || adapter == config.CopilotAdapterID) && profile.Model == "" && profile.ReasoningEffort == "" {
		// No model/effort flags: the harness selects its own defaults. The
		// requested pair remains unobserved (null) on the binding.
		return profile, profileID, nil
	}
	if enrollment {
		// Exact native resolution supplies the conversation's settings before
		// any binding or resume effect. Request selections, if present, are
		// checked against that observation in the adapter's enrollment path.
		return profile, profileID, nil
	}
	if profile.Model == "" || profile.Adapter != config.OpenCodeAdapterID && profile.Adapter != config.CodexAdapterID && profile.ReasoningEffort == "" {
		return config.Profile{}, "", errors.New("model and reasoning effort must be selected or provided by a named preset")
	}
	if !fromPreset && adapter == config.CodexAdapterID && profile.ReasoningEffort == "" {
		// The native catalog's model-specific default is resolved before
		// thread creation by Spawn. No default is guessed here.
		return profile, profileID, nil
	}
	if err := (config.Document{FormatVersion: config.FormatVersion, StatePath: manager.config.StatePath, Profiles: map[string]config.Profile{profileID: profile}}).Validate(); err != nil {
		return config.Profile{}, "", err
	}
	return profile, profileID, nil
}

func observedHarnessVersion(binary string) (string, error) {
	output, err := HarnessVersion(context.Background(), binary)
	if err != nil || len(output) > 4096 {
		return "", errors.New("harness version diagnostic is unavailable")
	}
	for _, field := range strings.Fields(output) {
		candidate := strings.TrimLeft(field, "vV")
		candidate = strings.TrimRight(candidate, ".,;:)")
		if len(candidate) <= 128 && candidate != "" && candidate[0] >= '0' && candidate[0] <= '9' {
			return candidate, nil
		}
	}
	return "", errors.New("harness version diagnostic is unavailable")
}

func exactCodexVersion(binary string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "--version").Output()
	if err != nil || len(output) > 4096 {
		return "", errors.New("Codex version diagnostic is unavailable")
	}
	for _, field := range strings.Fields(string(output)) {
		if len(field) <= 128 && field != "" && field[0] >= '0' && field[0] <= '9' {
			return field, nil
		}
	}
	return "", errors.New("Codex version diagnostic is unavailable")
}

func (manager *NativeManager) selectedSpawn(input operations.SpawnInput) (config.Profile, operations.SpawnInput, error) {
	profile, profileID, err := manager.selectedProfile(input.HarnessID, input.ProfileID, input.Model, input.ReasoningEffort, false)
	input.ProfileID = profileID
	return profile, input, err
}

func (manager *NativeManager) selectedEnroll(input operations.EnrollInput) (config.Profile, operations.EnrollInput, error) {
	profile, profileID, err := manager.selectedProfile(input.HarnessID, input.ProfileID, input.Model, input.ReasoningEffort, true)
	input.ProfileID = profileID
	return profile, input, err
}
