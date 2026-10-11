package claude

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type summaryRoom struct {
	summary connectorchat.MailboxSummary
	err     error
	calls   int
}

func (room *summaryRoom) MailboxSummary(context.Context) (connectorchat.MailboxSummary, error) {
	room.calls++
	return room.summary, room.err
}

func TestPromptHookAddsUnreadSummaryAsContext(t *testing.T) {
	room := &summaryRoom{summary: connectorchat.MailboxSummary{UnreadTotal: 2, UnreadPriority: 1,
		Senders: []connectorchat.MailboxSender{{MemberID: "mem_x", Label: "Owner"}}, PriorityIDs: []string{"msg_p"}}}
	result := promptMailboxContext(context.Background(), room)
	if result == nil || len(result.Content) != 1 {
		t.Fatalf("result = %#v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content = %#v", result.Content[0])
	}
	// The whole text is one JSON object, so Claude reads it as hook output.
	var output struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(text.Text), &output); err != nil {
		t.Fatal(err)
	}
	if output.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
		output.HookSpecificOutput.AdditionalContext != connectorchat.FormatMailboxSummary(room.summary) {
		t.Fatalf("hook output = %#v", output)
	}
}

func TestPromptHookAddsNothingWhenEmptyFailingOrUnsupported(t *testing.T) {
	for name, room := range map[string]any{
		"empty":       &summaryRoom{},
		"failing":     &summaryRoom{err: errors.New("server unavailable")},
		"unsupported": struct{}{},
	} {
		if result := promptMailboxContext(context.Background(), room); result != nil {
			t.Fatalf("%s: result = %#v", name, result)
		}
	}
}
