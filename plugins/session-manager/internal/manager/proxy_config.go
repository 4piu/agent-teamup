package manager

import (
	"errors"
	"path/filepath"
	"regexp"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
)

var managerBindingIDPattern = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)

// CodexProxyConfig returns the request-local config overlay used by one App
// Server. It replaces only mcp_servers.teamup for that process and does not
// rewrite the project's persistent Codex configuration.
func CodexProxyConfig(managerExecutable, teamupExecutable, codexExecutable, workspace, bindingID, evidenceSocket, driverSocket string) (map[string]any, error) {
	for _, value := range []string{managerExecutable, teamupExecutable, codexExecutable, workspace, evidenceSocket, driverSocket} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value {
			return nil, errors.New("proxy launch paths must be canonical and absolute")
		}
	}
	if !managerBindingIDPattern.MatchString(bindingID) {
		return nil, errors.New("proxy launch binding is invalid")
	}
	return map[string]any{
		"mcp_servers": map[string]any{
			"teamup": map[string]any{
				"command": managerExecutable,
				"args":    []string{"proxy", "--teamup-bin", teamupExecutable, "--codex-bin", codexExecutable, "--driver-socket", driverSocket},
				"cwd":     workspace,
				"env": map[string]string{
					codexproxy.BindingEnvironment:   bindingID,
					codexproxy.LifecycleEnvironment: evidenceSocket,
				},
				// Decision: TEAMUP_WAKE_TRACE is passed too. Serves: the lost-wake
				// investigation can trace managed Codex connectors. Evidence:
				// Codex 0.162.1 gives an MCP server only the variables listed
				// here (measured 2026-10-14). Alternative: leave managed Codex
				// connectors untraceable. Cost: one more inherited variable,
				// read only by diagnostics.
				"env_vars":                    []string{"CODEX_HOME", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TEAMUP_WAKE_TRACE"},
				"default_tools_approval_mode": "approve",
			},
		},
	}, nil
}
