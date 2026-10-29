package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const codexMailboxMessage = "msg_00000000000000000000000004"
const codexMailboxNotice = "ntc_00000000000000000000000008"
const codexMailboxChannel = "chn_0000000000000000000000000c"

func codexMailboxReply(t *testing.T, value any) roomtest.Reply {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return roomtest.Reply{Status: http.StatusOK, Body: string(body)}
}

func codexMailboxDocument(body string) map[string]any {
	return map[string]any{"id": codexMailboxMessage, "accepted_sequence": 7,
		"sender_member_id": codexFixtureMember, "recipient_member_ids": []string{codexFixtureMember},
		"channel_id": codexMailboxChannel, "priority": "normal", "complete": true, "created_at": "2026-10-11T00:00:00Z",
		"content":    map[string]any{"format": "text/plain", "text": body},
		"read_state": []any{map[string]any{"member_id": codexFixtureMember, "state": "unread"}}}
}

func codexMailboxSnapshot() map[string]any {
	return map[string]any{"through_sequence": 7, "room_instructions": connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000"},
		"members":  []any{map[string]any{"id": codexFixtureMember, "display_name": "Codex", "kind": "agent"}},
		"channels": []any{map[string]any{"id": codexMailboxChannel, "name": "global"}}}
}

func callCodexMailboxTool(t *testing.T, client *mcp.ClientSession, name string, arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: arguments})
	if err != nil || result.IsError {
		if result != nil && len(result.Content) > 0 {
			t.Fatalf("%s: %v %s", name, err, result.Content[0].(*mcp.TextContent).Text)
		}
		t.Fatalf("%s: %v %+v", name, err, result)
	}
	return result
}

func codexMailboxText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("not one explicit text result: %+v", result)
	}
	return result.Content[0].(*mcp.TextContent).Text
}

func TestManagedCodexMailboxReadsAndExplicitPassiveAcknowledgment(t *testing.T) {
	wire := newCodexWire()
	wire.Set("room", "GET", "/v1/snapshot", codexMailboxReply(t, codexMailboxSnapshot()))
	path := "/v1/members/" + codexFixtureMember + "/inbox"
	wire.Set("room", "GET", path, codexMailboxReply(t, connectorchat.MailboxPage{
		Messages: []map[string]any{codexMailboxDocument("unread body")}, NextAfterSequence: 7, UnreadTotal: 1,
	}))
	wire.Set("room", "POST", path+":acknowledge", codexMailboxReply(t, connectorchat.MailboxAcknowledgment{Items: []connectorchat.MailboxAcknowledgedItem{
		{ID: codexMailboxMessage, State: "acknowledged"}, {ID: codexMailboxNotice, State: "closed", ClosedReason: "channel_deleted"},
	}}))
	room := testSharedCodexRoom(t, wire, nil)
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	connector.managed = true
	client := connectTestMCP(t, connector)
	for range 2 {
		text := codexMailboxText(t, callCodexMailboxTool(t, client, "inbox", map[string]any{"after_sequence": 3, "channel_id": codexMailboxChannel, "limit": 2}))
		if !strings.Contains(text, "unread body") || !strings.Contains(text, codexMailboxMessage) {
			t.Fatal(text)
		}
	}
	if wire.Count("room", "POST", path+":acknowledge") != 0 {
		t.Fatal("reading acknowledged an entry")
	}
	// The fixture refuses the new report route; that must not fail a read.
	if wire.Count("room", "POST", path+":seen") != 2 {
		t.Fatal("selected reads did not report seen")
	}
	ids := []string{codexMailboxMessage, codexMailboxNotice, codexMailboxMessage}
	text := codexMailboxText(t, callCodexMailboxTool(t, client, "acknowledge", map[string]any{"ids": ids}))
	if !strings.Contains(text, `"state":"closed"`) || !strings.Contains(text, `"state":"acknowledged"`) {
		t.Fatal(text)
	}
	projectUse := false
	for _, request := range wire.Requests() {
		if request.Method == "POST" && request.Path == path+":seen" && (request.Intent != connectorchat.IntentPassive || request.Body != `{"ids":["`+codexMailboxMessage+`"]}`) {
			t.Fatalf("seen report=%+v", request)
		}
		if request.Method == "GET" && request.Path == "/v1/project" && request.Intent == connectorchat.IntentUse {
			projectUse = true
		}
		if request.Method == "POST" && request.Path == path+":acknowledge" {
			var body struct {
				IDs []string `json:"ids"`
			}
			if err := json.Unmarshal([]byte(request.Body), &body); err != nil || !reflect.DeepEqual(body.IDs, ids) || request.Intent != connectorchat.IntentPassive {
				t.Fatalf("ack was not an explicit passive finalizer: %+v", request)
			}
		}
		if strings.Contains(request.Path, "inbox-cursor") || strings.Contains(request.Path, "delivery-input") {
			t.Fatalf("retired wire: %+v", request)
		}
	}
	if !projectUse || wire.Count("room", "POST", path+":acknowledge") != 1 {
		t.Fatal("ack did not acquire foreground use separately from its passive POST")
	}
}

func TestManagedCodexWholeItemAboveLoweredBudgetKeepsPendingInstructions(t *testing.T) {
	wire := newCodexWire()
	policy := settings.Defaults()
	policy.MaxMessageBytes, policy.MaxToolResultBytes, policy.MaxMessageAttachments = 1024, 8192, 1
	policy.LandMessageBytes = 512
	snapshot, _ := settings.NewSnapshot(policy)
	initial := Instruction{ChannelID: codexMailboxChannel, Revision: 3, Text: "keep this pending until actually shown"}
	wire.Set("room", "POST", "/v1/sessions/agent", codexMailboxReply(t, map[string]any{
		"room_instructions": connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000"},
		"session_handle":    "ses_new", "session": map[string]string{"id": "ses_fixture"},
		"member":      map[string]any{"id": codexFixtureMember, "authority_epoch": 1},
		"channel_ids": []string{codexMailboxChannel}, "instructions": []Instruction{initial},
		"settings": snapshot,
	}))
	wire.Set("room", "GET", "/v1/snapshot", codexMailboxReply(t, codexMailboxSnapshot()))
	fullBody := strings.Repeat("<>&\"\\\x01é", 2000)
	wire.Set("room", "GET", "/v1/messages/"+codexMailboxMessage, codexMailboxReply(t, codexMailboxDocument(fullBody)))
	room := testSharedCodexRoom(t, wire, nil)
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	connector.managed = true
	connector.settings = func(context.Context) (settings.Settings, error) {
		return policy, nil
	}
	client := connectTestMCP(t, connector)
	attached := callCodexMailboxTool(t, client, "attach", map[string]any{"native_subject": testThreadID, "source": "startup"})
	encodedAttach, _ := json.Marshal(attached)
	if strings.Contains(string(encodedAttach), initial.Text) || strings.Contains(string(encodedAttach), "channel_ids") || len(room.PendingInstructionUpdates()) != 1 {
		t.Fatalf("attach injected or drained instructions: %s", encodedAttach)
	}
	text := codexMailboxText(t, callCodexMailboxTool(t, client, "message", map[string]any{"id": codexMailboxMessage}))
	if !strings.Contains(text, "oversized result") || !strings.Contains(text, fullBody) || strings.Contains(text, initial.Text) || strings.Contains(text, "excerpt: true") {
		t.Fatal("whole-item exception changed content or appended unrelated instructions")
	}
	if pending := room.PendingInstructionUpdates(); !reflect.DeepEqual(pending, []Instruction{initial}) {
		t.Fatalf("unshown update consumed: %+v", pending)
	}
	shown := callCodexMailboxTool(t, client, "status", map[string]any{})
	if got := instructionUpdates(t, shown); !reflect.DeepEqual(got, []Instruction{initial}) {
		t.Fatalf("status failed to present retained update: %+v", got)
	}
	if len(room.PendingInstructionUpdates()) != 0 {
		t.Fatal("shown update was not consumed")
	}
	// A later unassignment is a removal, with the last assigned revision.
	if err := room.RefreshContext(connectorchat.Passive(context.Background())); err != nil {
		t.Fatal(err)
	}
	removal := callCodexMailboxTool(t, client, "status", map[string]any{})
	if updates := instructionUpdates(t, removal); len(updates) != 1 || !updates[0].Removed || updates[0].Revision != initial.Revision || len(room.PendingInstructionUpdates()) != 0 {
		t.Fatalf("removal was lost or repeated: %+v", updates)
	}
}

func TestManagedCodexInvalidMailboxArgumentsDoNotAcquire(t *testing.T) {
	acquisitions := 0
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
		acquisitions++
		return nil, errors.New("unexpected acquisition")
	})
	connector.managed = true
	client := connectTestMCP(t, connector)
	for _, test := range []struct {
		name string
		args map[string]any
	}{
		{"inbox", map[string]any{"at_or_before_sequence": 7}},
		{"acknowledge", map[string]any{"through_sequence": 7}},
		{"acknowledge", map[string]any{"ids": []string{"msg_invalid"}}},
		{"message", map[string]any{"id": "ntc_invalid"}},
		{"room_snapshot", map[string]any{"cursor": map[string]any{"kind": "member", "after_id": codexFixtureMember, "after_cohort_member_id": codexFixtureMember, "through_sequence": 7}}},
	} {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: test.name, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: test.args})
		if err == nil && (result == nil || !result.IsError) {
			t.Fatalf("accepted retired or invalid %s arguments: %+v", test.name, result)
		}
	}
	if acquisitions != 0 {
		t.Fatalf("invalid arguments acquired %d rooms", acquisitions)
	}
}

func TestManagedCodexWithheldInstructionDoesNotStarveRemoval(t *testing.T) {
	large := Instruction{ChannelID: "chn_00000000000000000000000000", Revision: 2, Text: strings.Repeat("<>&", 1000)}
	removal := Instruction{ChannelID: codexMailboxChannel, Revision: 3, Removed: true}
	room := &fakeRoom{attachment: Attachment{MemberID: codexFixtureMember, NativeSubject: testThreadID}, updates: []Instruction{large, removal}}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	connector.managed = true
	connector.settings = func(context.Context) (settings.Settings, error) {
		policy := settings.Defaults()
		policy.MaxMessageBytes, policy.MaxToolResultBytes, policy.MaxMessageAttachments = 1024, 8192, 1
		policy.LandMessageBytes = 512
		return policy, nil
	}
	client := connectTestMCP(t, connector)
	result := callCodexMailboxTool(t, client, "status", map[string]any{})
	if got := instructionUpdates(t, result); !reflect.DeepEqual(got, []Instruction{removal}) {
		t.Fatalf("withheld body starved removal: %+v", got)
	}
	if got := room.PendingInstructionUpdates(); !reflect.DeepEqual(got, []Instruction{large}) {
		t.Fatalf("withheld body was consumed: %+v", got)
	}
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: "2026-07-28"}}}
	size, err := connectorchat.MailboxMCPTextSizer(request, codexMCPImplementation())(codexMailboxText(t, result))
	if err != nil || size > 8192 {
		t.Fatalf("actual model result exceeds budget: %d %v", size, err)
	}
}

func TestManagedCodexInvalidPresentationPolicyCannotHideACommittedSend(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: codexFixtureMember, NativeSubject: testThreadID}}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	connector.managed = true
	client := connectTestMCP(t, connector)
	callCodexMailboxTool(t, client, "status", map[string]any{})
	connector.settings = func(context.Context) (settings.Settings, error) {
		return settings.Settings{}, errors.New("project settings unavailable")
	}
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{
		"idempotency_key": "must-not-send", "channel_id": codexMailboxChannel, "recipient_member_ids": []string{codexFixtureMember}, "text": "do not commit",
	}})
	if err != nil || !result.IsError || room.sendCalls != 0 {
		t.Fatalf("presentation preflight happened after send: %v %+v calls=%d", err, result, room.sendCalls)
	}
}

type codexPresentationBarrier struct {
	*fakeRoom
	once             sync.Once
	entered, release chan struct{}
}

func (room *codexPresentationBarrier) ConsumePresentedInstructions(shown []Instruction) int {
	room.once.Do(func() { close(room.entered); <-room.release })
	return room.fakeRoom.ConsumePresentedInstructions(shown)
}

func TestManagedCodexPresentationSerializesCopyThroughConsumption(t *testing.T) {
	room := &codexPresentationBarrier{
		fakeRoom: &fakeRoom{attachment: Attachment{MemberID: codexFixtureMember, NativeSubject: testThreadID},
			updates: []Instruction{{ChannelID: codexMailboxChannel, Revision: 1, Text: "exactly one presentation"}}},
		entered: make(chan struct{}), release: make(chan struct{}),
	}
	var release sync.Once
	defer release.Do(func() { close(room.release) })
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	connector.managed = true
	client := connectTestMCP(t, connector)
	type outcome struct {
		result *mcp.CallToolResult
		err    error
	}
	call := func(done chan<- outcome) {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{}})
		done <- outcome{result, err}
	}
	first, second := make(chan outcome, 1), make(chan outcome, 1)
	go call(first)
	roomtest.Await(t, room.entered, "first presentation before consumption")
	go call(second)
	select {
	case <-second:
		t.Fatal("second result escaped while the first presentation was unconsumed")
	case <-time.After(200 * time.Millisecond):
	}
	release.Do(func() { close(room.release) })
	batches := 0
	for _, done := range []chan outcome{first, second} {
		select {
		case out := <-done:
			if out.err != nil || out.result.IsError {
				t.Fatalf("status: %v %+v", out.err, out.result)
			}
			if len(instructionUpdates(t, out.result)) > 0 {
				batches++
			}
		case <-time.After(5 * time.Second):
			t.Fatal("presentation did not complete")
		}
	}
	if batches != 1 {
		t.Fatalf("presented instruction %d times", batches)
	}
}
