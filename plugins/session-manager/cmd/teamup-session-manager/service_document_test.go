package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func TestServiceDocumentUsesTheBootstrapSectionsAndIgnoresTheOldFile(t *testing.T) {
	project := t.TempDir()
	active := filepath.Join(project, ".teamup", "plugin-config", "teamup.session-manager", "active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(active, "session-manager.json"), []byte(`{"format_version":1,"profiles":{"old":{"adapter":"codex-app-server"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	document, err := serviceDocument(teamup.Bootstrap{ConfigPath: active})
	if err != nil || len(document.Profiles) != 0 {
		t.Fatalf("no sections: %+v %v", document, err)
	}
	document, err = serviceDocument(teamup.Bootstrap{ConfigPath: active, Config: &teamup.PluginConfig{Revision: "aaaaaaaaaaaa", Sections: map[string]json.RawMessage{
		"templates": json.RawMessage(`{"fast":{"adapter":"codex-app-server","model":"gpt-x","reasoning_effort":"low"}}`),
		"plugin":    json.RawMessage(`{"codex_binary":"/opt/codex"}`),
	}}})
	fast := document.Profiles["fast"]
	if err != nil || len(document.Profiles) != 1 || fast.Model != "gpt-x" || fast.CodexBinary != "/opt/codex" || document.Workspace != project {
		t.Fatalf("with sections: %+v %v", document, err)
	}
	if _, err := serviceDocument(teamup.Bootstrap{ConfigPath: active, Config: &teamup.PluginConfig{Revision: "b", Sections: map[string]json.RawMessage{"templates": json.RawMessage(`{"x":{"adapter":"vim"}}`)}}}); err == nil {
		t.Fatal("an unusable template set started the service")
	}
}
