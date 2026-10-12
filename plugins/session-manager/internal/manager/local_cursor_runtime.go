package manager

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/cursoracp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// LocalCursorRuntime owns one exact-version Cursor ACP child and one private
// Teamup MCP bridge per binding. Cursor authentication and persisted
// conversations remain in Cursor's user-owned store.
type LocalCursorRuntime struct {
	environment []string
	closeGrace  time.Duration
}

func NewLocalCursorRuntime(environment []string) *LocalCursorRuntime {
	if environment == nil {
		environment = os.Environ()
	}
	return &LocalCursorRuntime{environment: append([]string(nil), environment...), closeGrace: 2 * time.Second}
}

func (runtime *LocalCursorRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	if profile.Adapter != config.CursorAdapterID {
		return config.Profile{}, errors.New("Cursor profile is required")
	}
	var err error
	if profile.CursorBinary == "" {
		profile.CursorBinary, err = resolveExecutable("", "agent")
		if err != nil {
			profile.CursorBinary, err = resolveExecutable("", "cursor-agent")
		}
	} else {
		profile.CursorBinary, err = resolveExecutable(profile.CursorBinary, "agent")
	}
	if err != nil {
		return config.Profile{}, errors.New("resolve Cursor executable")
	}
	profile.TeamupBinary, err = resolveTeamupExecutable(profile.TeamupBinary, profile.Workspace)
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	return profile, nil
}

func (runtime *LocalCursorRuntime) OpenBridge(ctx context.Context, profile config.Profile) (CopilotBridge, error) {
	return copilotbridge.Listen(ctx, copilotbridge.Options{
		TeamupExecutable: profile.TeamupBinary,
		Directory:        profile.Workspace,
		Environment:      append([]string(nil), runtime.environment...),
		ConnectorName:    "cursor",
		DisplayName:      "Cursor",
	})
}

func (runtime *LocalCursorRuntime) Launch(ctx context.Context, authority RegisteredBinding, profile config.Profile) (CursorController, error) {
	if err := authority.validate(runtime); err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	arguments, err := cursorArguments(profile)
	if err != nil {
		return nil, nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
	}
	controller, err := cursoracp.Launch(ctx, cursoracp.LaunchOptions{
		Executable: profile.CursorBinary, ArgumentPrefix: arguments, Directory: profile.Workspace,
		Environment: append([]string(nil), runtime.environment...), CloseGrace: runtime.closeGrace,
	})
	if err != nil {
		return nil, err
	}
	return controller, nil
}

func cursorArguments(profile config.Profile) ([]string, error) {
	if profile.Adapter != config.CursorAdapterID || profile.Model == "" || profile.ReasoningEffort == "" {
		return nil, errors.New("complete Cursor profile is required")
	}
	if profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		return nil, errors.New("Cursor managed v1 requires the disclosed full-access profile")
	}
	// Teamup never grants a tool permission (the ACP controller refuses any
	// permission callback), so these root flags carry Cursor's own explicit
	// full-access profile for terminal/MCP execution; model and effort are
	// applied and observed through session-scoped ACP operations after
	// creation or load.
	return []string{"--force", "--sandbox", "disabled", "--approve-mcps"}, nil
}

var _ CursorRuntime = (*LocalCursorRuntime)(nil)
