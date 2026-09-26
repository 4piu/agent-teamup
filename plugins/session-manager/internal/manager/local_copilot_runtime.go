package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
)

// LocalCopilotRuntime owns one isolated ACP process and one credentialed
// loopback MCP bridge per managed binding. Copilot conversation storage and
// authentication remain in Copilot's normal user-owned home.
type LocalCopilotRuntime struct {
	environment  []string
	closeGrace   time.Duration
	logDirectory string
}

func NewLocalCopilotRuntime(environment []string) *LocalCopilotRuntime {
	if environment == nil {
		environment = os.Environ()
	}
	return &LocalCopilotRuntime{environment: append([]string(nil), environment...), closeGrace: 2 * time.Second}
}

func (runtime *LocalCopilotRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	if profile.Adapter != config.CopilotAdapterID || profile.SupportedVersion != config.CopilotPinnedVersion {
		return config.Profile{}, errors.New("pinned Copilot profile is required")
	}
	var err error
	profile.CopilotBinary, err = resolveExecutable(profile.CopilotBinary, "copilot")
	if err != nil {
		return config.Profile{}, errors.New("resolve Copilot executable")
	}
	profile.TeamupBinary, err = resolveExecutable(profile.TeamupBinary, "teamup")
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	return profile, nil
}

func (runtime *LocalCopilotRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	return copilotbridge.Listen(ctx, copilotbridge.Options{
		TeamupExecutable: profile.TeamupBinary,
		Directory:        profile.Workspace,
		Environment:      append([]string(nil), runtime.environment...),
	})
}

func (runtime *LocalCopilotRuntime) Launch(ctx context.Context, profile config.Profile) (CopilotController, error) {
	arguments, err := copilotArguments(profile)
	if err != nil {
		return nil, err
	}
	if runtime.logDirectory != "" {
		if !filepath.IsAbs(runtime.logDirectory) || filepath.Clean(runtime.logDirectory) != runtime.logDirectory {
			return nil, errors.New("canonical Copilot log directory is required")
		}
		arguments = append(arguments, "--log-level", "debug", "--log-dir", runtime.logDirectory)
	}
	return copilotacp.Launch(ctx, copilotacp.LaunchOptions{
		Executable: profile.CopilotBinary, Args: arguments, Directory: profile.Workspace,
		Environment: append([]string(nil), runtime.environment...), CloseGrace: runtime.closeGrace,
	})
}

func copilotArguments(profile config.Profile) ([]string, error) {
	if profile.Adapter != config.CopilotAdapterID || profile.SupportedVersion != config.CopilotPinnedVersion || (profile.Model == "") != (profile.ReasoningEffort == "") {
		return nil, errors.New("complete pinned Copilot profile is required")
	}
	if profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		return nil, errors.New("Copilot managed v1 requires the disclosed full-access profile")
	}
	arguments := []string{
		"--acp", "--allow-all",
		"--disable-builtin-mcps", "--no-experimental", "--no-custom-instructions", "--no-auto-update", "--no-color", "-C", profile.Workspace,
	}
	if profile.Model != "" {
		arguments = append(arguments, "--model", profile.Model, "--reasoning-effort", profile.ReasoningEffort)
	}
	return arguments, nil
}

var _ CopilotRuntime = (*LocalCopilotRuntime)(nil)
