package opencodebootstrap

import (
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// INPUTCHECK A-4, OpenCode bridge: the input schemas the generated plugin
// registers for the model carry the same bounds as the managed MCP server.
func TestInputCheckOpenCodeBridgeSchemas(t *testing.T) {
	result := runRuntimeFixture(t, `await finish({ schemas: Object.fromEntries([...tools].map(([name, tool]) => [name, tool.input])) });`)
	raw, err := json.Marshal(result["schemas"])
	if err != nil {
		t.Fatal(err)
	}
	var schemas map[string]map[string]any
	if err := json.Unmarshal(raw, &schemas); err != nil || len(schemas) == 0 {
		t.Fatalf("plugin registered no tool schemas: %v %s", err, raw)
	}
	connectortest.AssertSchemaMap(t, schemas)
}
