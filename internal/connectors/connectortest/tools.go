package connectortest

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AssertToolSurface pins the ordinary common subset and declares each
// harness's extra identity or lifecycle tools explicitly.
func AssertToolSurface(t *testing.T, tools []*mcp.Tool, extras ...string) {
	t.Helper()
	want := map[string]bool{"status": true, "room_snapshot": true, "history": true, "inbox": true, "send": true, "acknowledge": true, "leave": true}
	for _, extra := range extras {
		want[extra] = true
	}
	for _, tool := range tools {
		if !want[tool.Name] {
			t.Fatalf("undeclared or duplicate Teamup tool %q", tool.Name)
		}
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing Teamup tools: %v", want)
	}
}
