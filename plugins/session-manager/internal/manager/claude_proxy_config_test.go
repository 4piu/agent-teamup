package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
)

func TestClaudeProxyConfigPinsIdentityLifecycleAndDriver(t *testing.T) {
	const sessionID = "123e4567-e89b-12d3-a456-426614174000"
	config, err := ClaudeProxyConfig(
		"/opt/teamup/teamup-session-manager", "/opt/teamup/teamup", "/work/project", testBinding,
		sessionID, "/run/user/1000/teamup/lifecycle.sock", "/run/user/1000/teamup/driver.sock",
	)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		`"mcpServers"`, `"teamup"`, `"type":"stdio"`, "teamup-session-manager", "proxy-claude",
		"--teamup-bin", "--session-id", sessionID, "--driver-socket", codexproxy.BindingEnvironment,
		codexproxy.LifecycleEnvironment,
	} {
		if !strings.Contains(config, wanted) {
			t.Errorf("config omits %q: %s", wanted, config)
		}
	}
}

func TestClaudeProxyConfigRejectsRelativeOrInvalidIdentity(t *testing.T) {
	valid := []string{"/manager", "/teamup", "/work", testBinding, "123e4567-e89b-12d3-a456-426614174000", "/tmp/lifecycle.sock", "/tmp/driver.sock"}
	for index := range valid {
		values := append([]string(nil), valid...)
		if index < 3 || index > 4 {
			values[index] = "relative"
		} else {
			values[index] = "invalid"
		}
		if _, err := ClaudeProxyConfig(values[0], values[1], values[2], values[3], values[4], values[5], values[6]); err == nil {
			t.Errorf("invalid field %d accepted", index)
		}
	}
}
