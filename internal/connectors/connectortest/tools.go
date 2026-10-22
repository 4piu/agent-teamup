package connectortest

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AssertToolSurface pins the ordinary common subset and declares each
// harness's extra identity or lifecycle tools explicitly.
func AssertToolSurface(t *testing.T, tools []*mcp.Tool, extras ...string) {
	t.Helper()
	want := map[string]bool{"status": true, "room_snapshot": true, "history": true, "inbox": true, "send": true, "acknowledge": true, "leave": true,
		// Coordinator room administration, offered to every agent; the core refuses workers.
		"create_channel": true, "update_channel": true, "set_instruction": true, "set_channel_agents": true, "archive_channel": true,
		"set_room_instructions": true,
		// Managed-worker conversation and direct messages, offered to every agent; the core refuses all but coordinators.
		"worker_conversation": true, "worker_message": true,
		"worker_add": true, "worker_remove": true, "worker_clear": true, "worker_compact": true,
		// Reactions, offered to every agent; they notify and wake no one.
		"react_add": true, "react_remove": true, "reactions": true,
		// Q&A batches, offered to every agent.
		"question_batch_submit": true, "question_batch_withdraw": true, "question_batches": true}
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
