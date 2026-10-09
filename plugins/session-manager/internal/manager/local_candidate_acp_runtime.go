package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/grokacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/kimiacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/qwenacp"
)

var candidateACPDescriptors = map[string]CandidateACPDescriptor{
	config.GrokAdapterID: {
		AdapterID:        config.GrokAdapterID,
		SubjectNamespace: grokacp.SubjectNamespace, Label: "Grok Build",
		ConnectorName: "grok", DisplayName: "Grok Build",
	},
	config.KimiAdapterID: {
		AdapterID:        config.KimiAdapterID,
		SubjectNamespace: kimiacp.SubjectNamespace, Label: "Kimi Code",
		ConnectorName: "kimi", DisplayName: "Kimi Code",
	},
	config.QwenAdapterID: {
		AdapterID:        config.QwenAdapterID,
		SubjectNamespace: qwenacp.SubjectNamespace, Label: "Qwen Code",
		ConnectorName: "qwen", DisplayName: "Qwen Code",
	},
}

// LocalCandidateACPRuntime owns one candidate ACP child and one
// private Teamup MCP bridge per binding. It remains behind the explicit
// candidate constructor until the corresponding authenticated gate passes.
type LocalCandidateACPRuntime struct {
	descriptor  CandidateACPDescriptor
	environment []string
	closeGrace  time.Duration
}

func NewLocalCandidateACPRuntime(adapterID string, environment []string) (*LocalCandidateACPRuntime, error) {
	descriptor, ok := candidateACPDescriptors[adapterID]
	if !ok {
		return nil, errors.New("unrecognized candidate ACP adapter")
	}
	if environment == nil {
		environment = os.Environ()
	}
	return &LocalCandidateACPRuntime{
		descriptor: descriptor, environment: append([]string(nil), environment...), closeGrace: 2 * time.Second,
	}, nil
}

func (runtime *LocalCandidateACPRuntime) Descriptor() CandidateACPDescriptor {
	return runtime.descriptor
}

func (runtime *LocalCandidateACPRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	if profile.Adapter != runtime.descriptor.AdapterID {
		return config.Profile{}, errors.New("matching candidate ACP profile is required")
	}
	var binary *string
	var fallback string
	switch profile.Adapter {
	case config.GrokAdapterID:
		binary, fallback = &profile.GrokBinary, "grok"
	case config.KimiAdapterID:
		binary, fallback = &profile.KimiBinary, "kimi"
	case config.QwenAdapterID:
		binary, fallback = &profile.QwenBinary, "qwen"
	default:
		return config.Profile{}, errors.New("unrecognized candidate ACP profile")
	}
	resolved, err := resolveExecutable(*binary, fallback)
	if err != nil {
		return config.Profile{}, fmt.Errorf("resolve %s executable", runtime.descriptor.Label)
	}
	*binary = resolved
	profile.TeamupBinary, err = resolveTeamupExecutable(profile.TeamupBinary, profile.Workspace)
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	return profile, nil
}

func (runtime *LocalCandidateACPRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	return copilotbridge.Listen(ctx, copilotbridge.Options{
		TeamupExecutable: profile.TeamupBinary, Directory: profile.Workspace,
		Environment:   append([]string(nil), runtime.environment...),
		ConnectorName: runtime.descriptor.ConnectorName, DisplayName: runtime.descriptor.DisplayName,
	})
}

func (runtime *LocalCandidateACPRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CopilotController, error) {
	if err := authority.validate(runtime); err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	if profile.Adapter != runtime.descriptor.AdapterID ||
		profile.Model == "" || profile.ReasoningEffort == "" || profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		return nil, nativeprocess.WrapLaunchError(errors.New("complete full-access candidate ACP profile is required"), false, nativeprocess.Identity{})
	}
	var controller CopilotController
	var err error
	switch profile.Adapter {
	case config.GrokAdapterID:
		controller, err = grokacp.Launch(ctx, grokacp.LaunchOptions{
			Executable: profile.GrokBinary, Directory: profile.Workspace,
			Environment: append([]string(nil), runtime.environment...), Model: profile.Model,
			ReasoningEffort: profile.ReasoningEffort, CloseGrace: runtime.closeGrace,
		})
	case config.KimiAdapterID:
		controller, err = kimiacp.Launch(ctx, kimiacp.LaunchOptions{
			Executable: profile.KimiBinary, Directory: profile.Workspace,
			Environment: append([]string(nil), runtime.environment...), CloseGrace: runtime.closeGrace,
		})
	case config.QwenAdapterID:
		controller, err = qwenacp.Launch(ctx, qwenacp.LaunchOptions{
			Executable: profile.QwenBinary, Directory: profile.Workspace,
			Environment: append([]string(nil), runtime.environment...), Model: profile.Model, CloseGrace: runtime.closeGrace,
		})
	default:
		return nil, nativeprocess.WrapLaunchError(errors.New("unrecognized candidate ACP profile"), false, nativeprocess.Identity{})
	}
	if err != nil {
		return nil, err
	}
	return controller, nil
}

func (runtime *LocalCandidateACPRuntime) Authenticate(ctx context.Context, controller CopilotController, capabilities acp.Capabilities, profile config.Profile) error {
	switch profile.Adapter {
	case config.GrokAdapterID:
		typed, ok := controller.(*grokacp.Controller)
		if !ok || len(capabilities.AuthMethods) != 1 || capabilities.AuthMethods[0] != "grok.com" {
			return errors.New("Grok authentication contract mismatch")
		}
		return typed.Authenticate(ctx)
	case config.KimiAdapterID:
		typed, ok := controller.(*kimiacp.Controller)
		if !ok || len(capabilities.AuthMethods) != 1 || capabilities.AuthMethods[0] != "login" {
			return errors.New("Kimi authentication contract mismatch")
		}
		return typed.Authenticate(ctx)
	case config.QwenAdapterID:
		typed, ok := controller.(*qwenacp.Controller)
		if !ok || !containsExact(capabilities.AuthMethods, profile.AuthenticationMethod) {
			return errors.New("configured Qwen authentication method was not advertised")
		}
		return typed.Authenticate(ctx, profile.AuthenticationMethod)
	default:
		return errors.New("unrecognized candidate ACP profile")
	}
}

func (runtime *LocalCandidateACPRuntime) Configure(ctx context.Context, controller CopilotController, bridge CopilotBridge, profile config.Profile, session acp.Session) (acp.Session, error) {
	if session.ID == "" {
		return acp.Session{}, errors.New("candidate ACP returned an empty native conversation identity")
	}
	switch profile.Adapter {
	case config.GrokAdapterID:
		typed, ok := controller.(*grokacp.Controller)
		if !ok {
			return acp.Session{}, errors.New("Grok controller type mismatch")
		}
		if err := typed.SetModel(ctx, session.ID, profile.Model); err != nil {
			return acp.Session{}, err
		}
		if err := typed.SetReasoningEffort(ctx, session.ID, profile.ReasoningEffort); err != nil {
			return acp.Session{}, err
		}
	case config.KimiAdapterID:
		typed, ok := controller.(*kimiacp.Controller)
		if !ok {
			return acp.Session{}, errors.New("Kimi controller type mismatch")
		}
		if err := typed.SetMode(ctx, session.ID, "default"); err != nil {
			return acp.Session{}, err
		}
		if err := typed.SetModel(ctx, session.ID, profile.Model); err != nil {
			return acp.Session{}, err
		}
		if err := typed.SetThinking(ctx, session.ID, profile.ReasoningEffort); err != nil {
			return acp.Session{}, err
		}
	case config.QwenAdapterID:
		typed, ok := controller.(*qwenacp.Controller)
		if !ok {
			return acp.Session{}, errors.New("Qwen controller type mismatch")
		}
		if err := typed.SetMode(ctx, session.ID, "yolo"); err != nil {
			return acp.Session{}, err
		}
		if err := typed.SetModel(ctx, session.ID, profile.Model); err != nil {
			return acp.Session{}, err
		}
		if err := typed.SetReasoningEffort(ctx, session.ID, profile.ReasoningEffort); err != nil {
			return acp.Session{}, err
		}
	default:
		return acp.Session{}, errors.New("unrecognized candidate ACP profile")
	}
	observed, err := controller.LoadSession(ctx, profile.Workspace, session.ID, []acp.MCPServer{bridge.MCPServer()})
	if err != nil {
		return acp.Session{}, err
	}
	if observed.ID != session.ID || !candidateSettingsMatch(profile, observed) {
		return acp.Session{}, errors.New("candidate ACP did not confirm the requested session settings")
	}
	return observed, nil
}

func candidateSettingsMatch(profile config.Profile, session acp.Session) bool {
	want := map[string]string{"model": profile.Model}
	switch profile.Adapter {
	case config.GrokAdapterID:
		want["reasoning_effort"] = profile.ReasoningEffort
	case config.KimiAdapterID:
		want["thinking"] = profile.ReasoningEffort
		want["mode"] = "default"
	case config.QwenAdapterID:
		want["reasoning_effort"] = profile.ReasoningEffort
		want["mode"] = "yolo"
	default:
		return false
	}
	for _, option := range session.ConfigOptions {
		id, _ := option["id"].(string)
		expected, needed := want[id]
		if !needed {
			continue
		}
		if candidateConfigValue(option["currentValue"]) == expected {
			delete(want, id)
		}
	}
	return len(want) == 0
}

func candidateConfigValue(value any) string {
	if scalar, ok := value.(string); ok {
		return scalar
	}
	if choice, ok := value.(map[string]any); ok {
		scalar, _ := choice["value"].(string)
		return scalar
	}
	return ""
}

func containsExact(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

var _ CandidateACPRuntime = (*LocalCandidateACPRuntime)(nil)
