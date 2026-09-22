package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

// LocalClaudeRuntime owns only local executable resolution and construction of
// the pinned stream-JSON process. Adapter routing and the private Teamup
// delivery driver are added in later slices; this type is not yet advertised.
type LocalClaudeRuntime struct {
	environment []string
	closeGrace  time.Duration
}

func NewLocalClaudeRuntime(environment []string) *LocalClaudeRuntime {
	if environment == nil {
		environment = os.Environ()
	}
	return &LocalClaudeRuntime{environment: append([]string(nil), environment...), closeGrace: 2 * time.Second}
}

func (runtime *LocalClaudeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	if profile.Adapter != config.ClaudeAdapterID || profile.SupportedVersion != config.ClaudePinnedVersion {
		return config.Profile{}, errors.New("pinned Claude profile is required")
	}
	var err error
	profile.ClaudeBinary, err = resolveExecutable(profile.ClaudeBinary, "claude")
	if err != nil {
		return config.Profile{}, errors.New("resolve Claude executable")
	}
	profile.TeamupBinary, err = resolveExecutable(profile.TeamupBinary, "teamup")
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	return profile, nil
}

func (runtime *LocalClaudeRuntime) LaunchNew(ctx context.Context, profile config.Profile, sessionID, mcpConfig string) (*claude.Controller, error) {
	return runtime.launch(ctx, profile, sessionID, false, mcpConfig)
}

func (runtime *LocalClaudeRuntime) LaunchResume(ctx context.Context, profile config.Profile, sessionID, mcpConfig string) (*claude.Controller, error) {
	return runtime.launch(ctx, profile, sessionID, true, mcpConfig)
}

func (runtime *LocalClaudeRuntime) launch(ctx context.Context, profile config.Profile, sessionID string, resume bool, mcpConfig string) (*claude.Controller, error) {
	if profile.ClaudeBinary == "" {
		return nil, errors.New("prepared Claude executable is required")
	}
	arguments, err := claudeArguments(profile, sessionID, resume, mcpConfig)
	if err != nil {
		return nil, err
	}
	return claude.Launch(ctx, claude.LaunchOptions{
		Executable: profile.ClaudeBinary, Args: arguments, Directory: profile.Workspace,
		Environment: append([]string(nil), runtime.environment...), ExpectedSessionID: sessionID,
		ExpectedVersion: config.ClaudePinnedVersion, CloseGrace: runtime.closeGrace,
	})
}

func claudeArguments(profile config.Profile, sessionID string, resume bool, mcpConfig string) ([]string, error) {
	if profile.Adapter != config.ClaudeAdapterID || profile.SupportedVersion != config.ClaudePinnedVersion || profile.Model == "" || profile.ReasoningEffort == "" {
		return nil, errors.New("complete pinned Claude profile is required")
	}
	if profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		return nil, errors.New("Claude managed v1 requires the disclosed full-access profile")
	}
	if sessionID == "" || len(mcpConfig) == 0 || len(mcpConfig) > 64<<10 || !json.Valid([]byte(mcpConfig)) {
		return nil, errors.New("exact session identity and bounded MCP configuration are required")
	}
	arguments := []string{
		"--print", "--verbose",
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--replay-user-messages", "--model", profile.Model, "--effort", profile.ReasoningEffort,
		"--permission-mode", "bypassPermissions", "--allow-dangerously-skip-permissions",
		"--setting-sources", "", "--strict-mcp-config", "--mcp-config", mcpConfig,
		"--allowedTools", "mcp__teamup__attach",
		"--no-chrome",
	}
	if profile.BaseInstructions != "" {
		arguments = append(arguments, "--append-system-prompt", profile.BaseInstructions)
	}
	if resume {
		arguments = append(arguments, "--resume", sessionID)
	} else {
		arguments = append(arguments, "--session-id", sessionID)
	}
	return arguments, nil
}
