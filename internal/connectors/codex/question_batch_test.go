package codex

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func questionBatchCalls() map[string]map[string]any {
	return map[string]map[string]any{
		connectorchat.ToolQuestionBatchSubmit: {"message_id": "msg_00000000000000000000000000",
			"answers": []any{map[string]any{"question_id": "q1", "choice_ids": []string{"a"}}}, "idempotency_key": "answer"},
		connectorchat.ToolQuestionBatchWithdraw: {"message_id": "msg_00000000000000000000000000", "idempotency_key": "withdraw"},
		connectorchat.ToolQuestionBatches:       {"state": "open"},
	}
}

func askingSend() map[string]any {
	return map[string]any{"idempotency_key": "asking", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello",
		"question_batch": map[string]any{"answerer_member_id": "mem_other", "questions": []any{
			map[string]any{"id": "q1", "prompt": "Which?", "choices": []any{map[string]any{"id": "a", "label": "A"}}}}}}
}

// The Codex connector's MCP schema accepts send's question_batch and the
// Q&A tools.
func TestCodexMCPAcceptsQuestionBatchSendAndTools(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID, ChannelIDs: []string{"chn_global"}}}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)
	call := func(name string, arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if attached := call("attach", map[string]any{"native_subject": testThreadID, "source": "startup"}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	if result := call("send", askingSend()); result.IsError {
		t.Fatalf("send with a batch = %+v", result)
	}
	room.mu.Lock()
	calls := room.sendCalls
	room.mu.Unlock()
	if calls != 1 {
		t.Fatalf("send calls = %d", calls)
	}
	for tool, arguments := range questionBatchCalls() {
		if result := call(tool, arguments); result.IsError {
			t.Fatalf("%s = %+v", tool, result)
		}
	}
}

// The Codex BYOC router accepts them too.
func TestCodexRouterAcceptsQuestionBatchSendAndTools(t *testing.T) {
	room := newRouterTestRoom(testThreadID)
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
		return room, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: room.attachment.MemberID, EnrollmentRevision: 1, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	call := func(name string, arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{threadIDMetaKey: testThreadID}, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if joined := call("join", map[string]any{"idempotency_key": "join"}); joined.IsError {
		t.Fatalf("join = %+v", joined)
	}
	if result := call("send", askingSend()); result.IsError {
		t.Fatalf("send with a batch = %+v", result)
	}
	for tool, arguments := range questionBatchCalls() {
		if result := call(tool, arguments); result.IsError {
			t.Fatalf("%s = %+v", tool, result)
		}
	}
}
