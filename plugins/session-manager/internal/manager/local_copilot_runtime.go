package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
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
	if profile.Adapter != config.CopilotAdapterID {
		return config.Profile{}, errors.New("Copilot profile is required")
	}
	var err error
	profile.CopilotBinary, err = resolveExecutable(profile.CopilotBinary, "copilot")
	if err != nil {
		return config.Profile{}, fmt.Errorf("resolve Copilot executable: %w", err)
	}
	profile.TeamupBinary, err = resolveTeamupExecutable(profile.TeamupBinary, profile.Workspace)
	if err != nil {
		return config.Profile{}, fmt.Errorf("resolve Teamup executable: %w", err)
	}
	return profile, nil
}

func (runtime *LocalCopilotRuntime) PrepareContext(ctx context.Context, profile config.Profile) (config.Profile, error) {
	prepared, err := runtime.Prepare(profile)
	if err != nil {
		return config.Profile{}, err
	}
	if version, versionErr := observedHarnessVersion(ctx, prepared.CopilotBinary); versionErr == nil {
		prepared.SupportedVersion = version
	}
	return prepared, nil
}

func (runtime *LocalCopilotRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	return copilotbridge.Listen(ctx, copilotbridge.Options{
		TeamupExecutable: profile.TeamupBinary,
		Directory:        profile.Workspace,
		Environment:      runtime.launchEnvironment(""),
	})
}

func (runtime *LocalCopilotRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CopilotController, error) {
	if err := authority.validate(runtime); err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	arguments, err := copilotArguments(profile)
	if err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	if runtime.logDirectory != "" {
		if !filepath.IsAbs(runtime.logDirectory) || filepath.Clean(runtime.logDirectory) != runtime.logDirectory {
			return nil, nativeprocess.WrapLaunchError(errors.New("canonical Copilot log directory is required"), false, nativeprocess.Identity{})
		}
		arguments = append(arguments, "--log-level", "debug", "--log-dir", runtime.logDirectory)
	}
	controller, err := acp.Launch(ctx, acp.LaunchOptions{
		Executable: profile.CopilotBinary, Args: arguments, Directory: profile.Workspace,
		Environment: runtime.launchEnvironment(authority.bindingID), CloseGrace: runtime.closeGrace,
	})
	if err != nil {
		return nil, err
	}
	return controller, nil
}

func (runtime *LocalCopilotRuntime) launchEnvironment(bindingID string) []string {
	return bindingEnvironment(runtime.environment, bindingID)
}

// LaunchProbe starts Copilot ACP to read its session list: no binding,
// model or bridge, and no session is created or loaded.
func (runtime *LocalCopilotRuntime) LaunchProbe(ctx context.Context, profile config.Profile) (CopilotCatalogProbe, error) {
	profile.Model, profile.ReasoningEffort = "", ""
	arguments, err := copilotArguments(profile)
	if err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	controller, err := acp.Launch(ctx, acp.LaunchOptions{
		Executable: profile.CopilotBinary, Args: arguments, Directory: profile.Workspace,
		Environment: runtime.launchEnvironment(""), CloseGrace: runtime.closeGrace,
	})
	if controller == nil {
		return nil, err
	}
	return &copilotCatalogProbe{controller}, err
}

func copilotArguments(profile config.Profile) ([]string, error) {
	if err := profile.ValidateCopilotLaunch(); err != nil {
		return nil, err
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
