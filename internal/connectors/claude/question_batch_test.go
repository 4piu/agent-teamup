package claude

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The Claude MCP schema accepts send's question_batch and the Q&A tools, and
// still refuses an unknown field inside the batch.
func TestClaudeMCPAcceptsQuestionBatchSendAndTools(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID,
		ChannelIDs: []string{"chn_00000000000000000000000040"}}, connected: true}
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	send := map[string]any{"idempotency_key": "plain", "channel_id": "chn_00000000000000000000000040",
		"recipient_member_ids": []string{"mem_other"}, "text": "hello"}
	if result := callTool(t, client, "send", send); result.IsError {
		t.Fatalf("plain send = %+v", result)
	}
	send["idempotency_key"] = "asking"
	send["question_batch"] = map[string]any{"answerer_member_id": "mem_other", "questions": []any{
		map[string]any{"id": "q1", "prompt": "Which?", "choices": []any{map[string]any{"id": "a", "label": "A", "recommended": true}}}}}
	if result := callTool(t, client, "send", send); result.IsError {
		t.Fatalf("send with a batch = %+v", result)
	}
	room.mu.Lock()
	calls := room.sendCalls
	room.mu.Unlock()
	if calls != 2 {
		t.Fatalf("send calls = %d", calls)
	}
	send["idempotency_key"] = "unknown"
	send["question_batch"] = map[string]any{"answerer_member_id": "mem_other", "questions": []any{map[string]any{"id": "q1", "prompt": "p", "due": "now"}}}
	if result := callTool(t, client, "send", send); !result.IsError {
		t.Fatal("an unknown batch field was accepted")
	}
	for tool, arguments := range map[string]map[string]any{
		connectorchat.ToolQuestionBatchSubmit: {"message_id": "msg_00000000000000000000000000",
			"answers": []any{map[string]any{"question_id": "q1", "choice_ids": []string{"a"}}}, "idempotency_key": "answer"},
		connectorchat.ToolQuestionBatchWithdraw: {"message_id": "msg_00000000000000000000000000", "idempotency_key": "withdraw"},
		connectorchat.ToolQuestionBatches:       {"state": "open"},
	} {
		if result := callTool(t, client, tool, arguments); result.IsError {
			t.Fatalf("%s = %+v", tool, result)
		}
	}
}

// The BYOC router's session-scoped inputs carry send's question_batch and
// the Q&A tools to the named conversation.
func TestClaudeRouterAcceptsQuestionBatchSendAndTools(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = router.NewServer().Run(ctx, serverTransport) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(name string, arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		arguments["session_id"] = testSessionID
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := call("send", map[string]any{"idempotency_key": "k", "channel_id": "chn", "recipient_member_ids": []string{"mem"}, "text": "x",
		"question_batch": map[string]any{"answerer_member_id": "mem", "questions": []any{map[string]any{"id": "q1", "prompt": "Which?"}}}}); result.IsError {
		t.Fatalf("send with a batch = %+v", result)
	}
	if _, rooms := fixture.state(testSessionID); len(rooms) != 1 || rooms[0].sendCalls != 1 {
		t.Fatal("send with a batch did not reach the conversation's room")
	}
	for tool, arguments := range map[string]map[string]any{
		connectorchat.ToolQuestionBatchSubmit: {"message_id": "msg_00000000000000000000000000",
			"answers": []any{map[string]any{"question_id": "q1", "text": "yes"}}, "idempotency_key": "answer"},
		connectorchat.ToolQuestionBatchWithdraw: {"message_id": "msg_00000000000000000000000000", "idempotency_key": "withdraw"},
		connectorchat.ToolQuestionBatches:       {},
	} {
		if result := call(tool, arguments); result.IsError {
			t.Fatalf("%s = %+v", tool, result)
		}
	}
}
