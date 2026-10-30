package codex

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func callInstructionTool(t *testing.T, client *mcp.ClientSession, name string) *mcp.CallToolResult {
	t.Helper()
	arguments := map[string]any{}
	if name == "send" {
		arguments = map[string]any{"idempotency_key": "initial-send", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello"}
	}
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: arguments})
	if err != nil || result.IsError {
		t.Fatalf("%s failed: %v %+v", name, err, result)
	}
	return result
}

func instructionUpdates(t *testing.T, result *mcp.CallToolResult) []Instruction {
	t.Helper()
	if result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("result is not one text block: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatal("non-text result")
	}
	_, suffix, exists := strings.Cut(text.Text, "# Channel instruction updates\n")
	if !exists {
		return nil
	}
	line, _, _ := strings.Cut(suffix, "\n")
	var body []struct {
		ChannelID string `json:"channel_id"`
		Revision  int64  `json:"revision"`
		Text      string `json:"text"`
		State     string `json:"state"`
	}
	if err := json.Unmarshal([]byte(line), &body); err != nil {
		t.Fatal(err)
	}
	updates := make([]Instruction, 0, len(body))
	for _, value := range body {
		updates = append(updates, Instruction{ChannelID: value.ChannelID, Revision: value.Revision, Text: value.Text, Removed: value.State == "removed"})
	}
	return updates
}

func TestBYOCFirstResultPresentsInstructionsAfterSessionStart(t *testing.T) {
	initial := []Instruction{{ChannelID: "chn_00000000000000000000000000", Text: "Use exact evidence.", Revision: 3}}
	for _, first := range []string{"status", "send"} {
		t.Run(first, func(t *testing.T) {
			room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID, Instructions: initial}, updates: append([]Instruction(nil), initial...)}
			connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
			client := connectTestMCP(t, connector)
			// SessionStart's hook response must not consume ordinary-tool context.
			attached, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "attach", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}})
			if err != nil || attached.IsError {
				t.Fatalf("attach: %v %+v", err, attached)
			}
			if got := instructionUpdates(t, callInstructionTool(t, client, first)); !reflect.DeepEqual(got, initial) {
				t.Fatalf("first %s updates=%+v, want %+v", first, got, initial)
			}
			if got := instructionUpdates(t, callInstructionTool(t, client, "send")); len(got) != 0 {
				t.Fatalf("initial context repeated: %+v", got)
			}
			changed := []Instruction{{ChannelID: "chn_00000000000000000000000000", Text: "", Revision: 4}}
			room.mu.Lock()
			room.updates = changed
			room.mu.Unlock()
			if got := instructionUpdates(t, callInstructionTool(t, client, "send")); !reflect.DeepEqual(got, changed) {
				t.Fatalf("changed context lost: %+v", got)
			}
		})
	}
}

func TestFailedReadPreservesInstructionsForFirstSend(t *testing.T) {
	initial := []Instruction{{ChannelID: "chn_00000000000000000000000000", Text: "Keep context.", Revision: 1}}
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}, updates: initial, snapshotErr: errors.New("failed read")}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "room_snapshot", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{}})
	if err != nil || !result.IsError {
		t.Fatalf("snapshot did not fail: %v %+v", err, result)
	}
	if got := instructionUpdates(t, callInstructionTool(t, client, "send")); !reflect.DeepEqual(got, initial) {
		t.Fatalf("failed read consumed initial instructions: %+v", got)
	}
}

func TestManagedConnectorRetainsReadBeforeMutation(t *testing.T) {
	calls := 0
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
		calls++
		return &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}, nil
	})
	connector.managed = true
	client := connectTestMCP(t, connector)
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"idempotency_key": "send", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello"}})
	if err != nil || !result.IsError || calls != 0 {
		t.Fatalf("managed mutation bypassed existing gate: %v %+v calls=%d", err, result, calls)
	}
	callInstructionTool(t, client, "status")
	callInstructionTool(t, client, "send")
	if calls != 1 {
		t.Fatalf("managed calls=%d", calls)
	}
}

func TestClosedConnectorCannotRebindOnFirstMutation(t *testing.T) {
	calls := 0
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { calls++; return nil, errors.New("unexpected bind") })
	if err := connector.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"idempotency_key": "send", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello"}})
	if err != nil || !result.IsError || calls != 0 {
		t.Fatalf("closed connector rebound: %v %+v calls=%d", err, result, calls)
	}
}

func TestConcurrentBYOCToolResultsPresentOneInstructionBatch(t *testing.T) {
	initial := []Instruction{{ChannelID: "chn_00000000000000000000000000", Text: "One batch.", Revision: 1}}
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}, updates: initial}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)
	results := make(chan *mcp.CallToolResult, 2)
	errors := make(chan error, 2)
	start := make(chan struct{})
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"idempotency_key": "send", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello"}})
			results <- result
			errors <- err
		}()
	}
	close(start)
	group.Wait()
	close(results)
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	var batches int
	for result := range results {
		if result.IsError {
			t.Fatalf("acknowledge failed: %+v", result)
		}
		if updates := instructionUpdates(t, result); len(updates) != 0 {
			batches++
			if !reflect.DeepEqual(updates, initial) {
				t.Fatalf("updates=%+v", updates)
			}
		}
	}
	if batches != 1 {
		t.Fatalf("presented batches=%d, want 1", batches)
	}
}
