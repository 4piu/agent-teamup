//go:build linux

package main

import (
	"bytes"
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const antigravityTestConversation = "5c0ffee5-1111-4222-8333-444455556666"

// The person-run Antigravity connector (spec AT-348) as a real process against
// a real core: its pinned tool list, the no-conversation refusal, an
// unjoined refusal and an explicit join that enrolls the member.
func TestAntigravityPersonRunConnectorBlackBox(t *testing.T) {
	harness := newRuntimeHarness(t)
	root := harness.newProject(t, "antigravity-byoc")
	harness.deferDown(t, root)
	harness.mustRun(t, root, "server", "up", "-d")
	selected, err := project.Discover(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	// The hook command answers {} and exits 0 for anything it cannot answer.
	hook := harness.command(root, nil, "connector", "antigravity", "hook")
	hook.Stdin = strings.NewReader(`{"hookEventName":"Stop","conversationId":"` + antigravityTestConversation + `","cwd":"` + root + `","fullyIdle":true,"executionNum":0}`)
	var hookOut bytes.Buffer
	hook.Stdout = &hookOut
	if err := hook.Run(); err != nil || strings.TrimSpace(hookOut.String()) != "{}" {
		t.Fatalf("hook = %q, %v", hookOut.String(), err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	command := harness.command(root, []string{
		"TEAMUP_ANTIGRAVITY_CONNECTOR=byoc-v1", "TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "antigravity", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "teamup-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	want := "archive_channel create_channel history hosts inbox join leave message question_batch_submit question_batch_withdraw question_batches react_add react_remove reactions read_instructions room_snapshot send set_channel_agents set_instruction set_room_instructions status update_channel worker_command worker_create worker_history"
	if strings.Join(names, " ") != want {
		t.Fatalf("Teamup MCP tools = %v, want %s", names, want)
	}

	callText := func(meta mcp.Meta, tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: meta})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		var text strings.Builder
		for _, content := range result.Content {
			if c, ok := content.(*mcp.TextContent); ok {
				text.WriteString(c.Text)
			}
		}
		return text.String(), result.IsError
	}
	meta := mcp.Meta{"antigravity.google/conversation_id": antigravityTestConversation}
	if text, failed := callText(nil, "status", map[string]any{}); !failed || !strings.Contains(text, "Antigravity didn't say which conversation this call comes from.") {
		t.Fatalf("no conversation: %q", text)
	}
	if text, failed := callText(meta, "status", map[string]any{}); !failed || !strings.Contains(text, "has not joined") {
		t.Fatalf("unjoined: %q", text)
	}
	if _, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, root, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, root, "chat", "channels", "--json")), false); err != nil {
		t.Fatalf("an unjoined call enrolled a member: %v", err)
	}
	if text, failed := callText(meta, "join", map[string]any{"idempotency_key": "antigravity-join"}); failed || !strings.Contains(text, "joined_ready") {
		t.Fatalf("join: %q", text)
	}
	if _, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, root, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, root, "chat", "channels", "--json")), true); err != nil {
		t.Fatalf("join did not enroll the member: %v", err)
	}
	if text, failed := callText(meta, "status", map[string]any{}); failed || !strings.Contains(text, `"attached"`) {
		t.Fatalf("status after join: %q", text)
	}
}
