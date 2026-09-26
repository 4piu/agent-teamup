package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
)

func TestCodexProxyConfigIsBindingScopedAndContainsNoNativeIdentity(t *testing.T) {
	config, err := CodexProxyConfig(
		"/opt/teamup/teamup-session-manager", "/opt/teamup/teamup", "/opt/codex/codex",
		"/work/project", testBinding, "/run/user/1000/teamup/evidence.sock", "/run/user/1000/teamup/driver.sock", "0.154.0",
	)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for _, wanted := range []string{"mcp_servers", "teamup-session-manager", codexproxy.BindingEnvironment, codexproxy.EvidenceEnvironment, testBinding, "--teamup-bin", "--codex-bin", "--driver-socket", "--adapter-version", "0.154.0"} {
		if !strings.Contains(text, wanted) {
			t.Fatalf("proxy config omits %q: %s", wanted, text)
		}
	}
	if strings.Contains(text, "threadId") || strings.Contains(text, "native_subject") {
		t.Fatalf("provisional config contains native identity: %s", text)
	}
}

func TestCodexProxyConfigRejectsRelativePathAndBinding(t *testing.T) {
	if _, err := CodexProxyConfig("manager", "/teamup", "/codex", "/work", testBinding, "/tmp/e.sock", "/tmp/d.sock", "0.154.0"); err == nil {
		t.Fatal("relative executable accepted")
	}
	if _, err := CodexProxyConfig("/manager", "/teamup", "/codex", "/work", "binding", "/tmp/e.sock", "/tmp/d.sock", "0.154.0"); err == nil {
		t.Fatal("invalid binding accepted")
	}
	if _, err := CodexProxyConfig("/manager", "/teamup", "/codex", "/work", testBinding, "/tmp/e.sock", "/tmp/d.sock", "0.999.0"); err == nil {
		t.Fatal("unsupported Codex adapter version accepted")
	}
}
