package copilot

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-4, Copilot bridge: the parameter schemas the generated
// extension registers carry the same bounds as the managed MCP server. The
// extension runs under node against a fake SDK that writes the tools it is
// given and exits.
func TestInputCheckCopilotBridgeSchemas(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	out := filepath.Join(root, "tools.json")
	fakeTeamup := filepath.Join(root, "teamup")
	if err := os.WriteFile(fakeTeamup, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte("{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		`import fs from "node:fs";`,
		`export async function joinSession(options) {`,
		`  fs.writeFileSync(process.env.TEAMUP_TEST_TOOLS, JSON.stringify(options.tools.map((tool) => ({ name: tool.name, parameters: tool.parameters }))));`,
		`  process.exit(0);`,
		`}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(node, filepath.Join(root, extensionRelativePath))
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_TEST_TOOLS="+out)
	done := make(chan error, 1)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- command.Wait() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		_ = command.Process.Kill()
		t.Fatal("the generated extension did not reach joinSession")
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the extension registered no tools: %v", err)
	}
	var tools []struct {
		Name       string         `json:"name"`
		Parameters map[string]any `json:"parameters"`
	}
	if err := json.Unmarshal(raw, &tools); err != nil || len(tools) == 0 {
		t.Fatalf("decode registered tools: %v %s", err, raw)
	}
	schemas := map[string]map[string]any{}
	for _, tool := range tools {
		schemas[strings.TrimPrefix(tool.Name, "teamup_")] = tool.Parameters
	}
	connectortest.AssertSchemaMap(t, schemas)
}
