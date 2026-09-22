package manager

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
)

var claudeSessionIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ClaudeProxyConfig returns one strict request-local MCP configuration. The
// session manager proxy observes attach evidence and launches the independently
// shipped Teamup connector; the private driver socket carries native effects.
func ClaudeProxyConfig(managerExecutable, teamupExecutable, workspace, bindingID, sessionID, lifecycleSocket, driverSocket string) (string, error) {
	for _, value := range []string{managerExecutable, teamupExecutable, workspace, lifecycleSocket, driverSocket} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value {
			return "", errors.New("Claude proxy launch paths must be canonical and absolute")
		}
	}
	if !managerBindingIDPattern.MatchString(bindingID) || !claudeSessionIDPattern.MatchString(sessionID) {
		return "", errors.New("Claude proxy binding and native session are invalid")
	}
	document := map[string]any{"mcpServers": map[string]any{
		"teamup": map[string]any{
			"type":    "stdio",
			"command": managerExecutable,
			"args": []string{
				"proxy-claude", "--teamup-bin", teamupExecutable,
				"--session-id", sessionID, "--driver-socket", driverSocket,
			},
			"env": map[string]string{
				codexproxy.BindingEnvironment:   bindingID,
				codexproxy.LifecycleEnvironment: lifecycleSocket,
			},
		},
	}}
	encoded, err := json.Marshal(document)
	if err != nil {
		return "", errors.New("encode Claude MCP proxy configuration")
	}
	return string(encoded), nil
}
