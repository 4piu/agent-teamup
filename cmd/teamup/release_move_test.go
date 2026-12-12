package main

import (
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestProjectMoveCandidates(t *testing.T) {
	for _, excluded := range []string{"stop", "status", "check", "config", "backup"} {
		if moveBeforeCommand(excluded) {
			t.Errorf("%s would move the project", excluded)
		}
	}
	if !moveBeforeCommand("start") || !moveBeforeCommand("members") {
		t.Fatal("room commands should move a stopped project")
	}
	doc := toolchain.Document{
		Core: toolchain.Core{Version: "0.2.2", Source: "release"},
		Plugins: map[string]toolchain.Plugin{
			"teamup.session-manager": {Version: "dev", Source: "dir"},
			"teamup.webui":           {Version: "0.2.1", Source: "release"},
			"other.plugin":           {Version: "0.2.2", Source: "local"},
		},
	}
	parts := projectMoveParts(doc, "0.2.3")
	if len(parts) != 2 || parts[0].label != "core" || parts[1].label != "teamup.webui" {
		t.Fatalf("move parts: %+v", parts)
	}
	if parts := projectMoveParts(doc, "dev"); len(parts) != 0 {
		t.Fatalf("source launcher move parts: %+v", parts)
	}
	doc.Core.Source = "dir"
	if parts := projectMoveParts(doc, "0.2.3"); len(parts) != 0 {
		t.Fatalf("source core move parts: %+v", parts)
	}
}
