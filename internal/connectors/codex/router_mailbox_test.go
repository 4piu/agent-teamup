package codex

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (room *routerTestRoom) Instruction(_ context.Context, id string) (*Instruction, error) {
	for _, instruction := range room.Attachment().Instructions {
		if instruction.ChannelID == id {
			return &instruction, nil
		}
	}
	return nil, nil
}

func (room *routerTestRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	value, err := room.fakeRoom.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	cohorts := []any{}
	for _, instruction := range room.Attachment().Instructions {
		cohorts = append(cohorts, map[string]any{"channel_id": instruction.ChannelID, "member_ids": []string{room.Attachment().MemberID}})
	}
	value["cohorts"], value["instructions"] = cohorts, room.Attachment().Instructions
	return value, nil
}

func TestRouterMailboxWireReadsWithoutAcknowledgingAndAcksExplicitIDs(t *testing.T) {
	wire := newCodexWire()
	wire.Set("room", "GET", "/v1/snapshot", codexMailboxReply(t, codexMailboxSnapshot()))
	path := "/v1/members/" + codexFixtureMember + "/inbox"
	wire.Set("room", "GET", path, codexMailboxReply(t, connectorchat.MailboxPage{Messages: []map[string]any{codexMailboxDocument("read me")}, UnreadTotal: 1, NextAfterSequence: 7}))
	wire.Set("room", "POST", path+":acknowledge", codexMailboxReply(t, connectorchat.MailboxAcknowledgment{Items: []connectorchat.MailboxAcknowledgedItem{{ID: codexMailboxMessage, State: "acknowledged"}}}))
	room := testSharedCodexRoom(t, wire, nil)
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return room, nil }, nil)
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	read := callCodexMailboxTool(t, client, "inbox", map[string]any{})
	if text := codexMailboxText(t, read); !strings.Contains(text, "read me") || strings.Contains(text, `"access"`) {
		t.Fatal(text)
	}
	if wire.Count("room", "POST", path+":acknowledge") != 0 {
		t.Fatal("read acknowledged mail")
	}
	if wire.Count("room", "POST", path+":seen") != 1 {
		t.Fatal("selected read did not report seen")
	}
	ack := callCodexMailboxTool(t, client, "acknowledge", map[string]any{"ids": []string{codexMailboxMessage}})
	if !strings.Contains(codexMailboxText(t, ack), `"state":"acknowledged"`) {
		t.Fatal(ack)
	}
	foreground, passivePost := false, false
	for _, request := range wire.Requests() {
		if request.Path == path+":seen" && (request.Intent != connectorchat.IntentPassive || request.Body != `{"ids":["`+codexMailboxMessage+`"]}`) {
			t.Fatalf("seen report=%+v", request)
		}
		if request.Path == "/v1/project" && request.Intent == connectorchat.IntentUse {
			foreground = true
		}
		if request.Path == path+":acknowledge" && request.Intent == connectorchat.IntentPassive && request.Body == `{"ids":["`+codexMailboxMessage+`"]}` {
			passivePost = true
		}
		if strings.Contains(request.Path, "inbox-cursor") {
			t.Fatal("retired cursor route")
		}
	}
	if !foreground || !passivePost {
		t.Fatalf("foreground=%v passive ack=%v", foreground, passivePost)
	}
}

func TestRouterWithheldInstructionsSurviveReplacementAndExplicitWholeRead(t *testing.T) {
	a1, a2, b := newRouterTestRoom(testThreadID), newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	initial := Instruction{ChannelID: codexMailboxChannel, Revision: 4, Text: strings.Repeat("<>&", 3000)}
	a1.attachment.Instructions, a2.attachment.Instructions = []Instruction{initial}, []Instruction{initial}
	a1.updates, a2.updates = []Instruction{initial}, []Instruction{initial}
	calls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == secondRouterThread {
			return b, nil
		}
		calls++
		if calls == 1 {
			return a1, nil
		}
		return a2, nil
	}, nil)
	router.settings = func(context.Context) (settings.Settings, error) {
		policy := settings.Defaults()
		policy.MaxMessageBytes, policy.MaxToolResultBytes, policy.MaxMessageAttachments = 1024, 8192, 1
		policy.LandMessageBytes = 512
		return policy, nil
	}
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	status := callCodexMailboxTool(t, client, "status", map[string]any{})
	encoded, err := json.Marshal(status)
	if err != nil || len(encoded) > 8192 || len(instructionUpdates(t, status)) != 0 {
		t.Fatalf("unbounded status: %d %v", len(encoded), err)
	}
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	status = callCodexMailboxTool(t, client, "status", map[string]any{})
	if len(instructionUpdates(t, status)) != 0 {
		t.Fatal("oversized instruction unexpectedly fit")
	}
	router.mu.Lock()
	slot := router.slots[testThreadID]
	router.mu.Unlock()
	slot.cache.mu.Lock()
	pending := slot.cache.pending[codexMailboxChannel]
	slot.cache.mu.Unlock()
	if pending != initial {
		t.Fatal("unpresented instruction lost across replacement")
	}
	whole := callCodexMailboxTool(t, client, "read_instructions", map[string]any{"channel_id": codexMailboxChannel, "revision": initial.Revision})
	text := codexMailboxText(t, whole)
	if !strings.Contains(text, "oversized result") || !strings.Contains(text, initial.Text) || strings.Contains(text, "# Channel instruction updates") {
		t.Fatalf("whole instruction: oversized=%v body=%v duplicate=%v prefix=%q", strings.Contains(text, "oversized result"), strings.Contains(text, initial.Text), strings.Contains(text, "# Channel instruction updates"), text[:min(250, len(text))])
	}
	status = callCodexMailboxTool(t, client, "status", map[string]any{})
	if updates := instructionUpdates(t, status); len(updates) != 0 {
		t.Fatalf("explicit read repeated: %+v", updates)
	}
	if calls != 2 {
		t.Fatalf("unexpected reattachments %d", calls)
	}
}

func TestRouterMailboxInvalidArgumentsCannotSelectAThread(t *testing.T) {
	factories := 0
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
		factories++
		return nil, errors.New("unexpected")
	}, nil)
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	for _, test := range []struct {
		name string
		args map[string]any
	}{
		{"inbox", map[string]any{"at_or_before_sequence": 5}},
		{"acknowledge", map[string]any{"through_sequence": 5}},
		{"message", map[string]any{"id": "msg_invalid"}},
	} {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: test.name, Meta: mcp.Meta{threadIDMetaKey: testThreadID}, Arguments: test.args})
		if err == nil && !result.IsError {
			t.Fatalf("invalid %s accepted", test.name)
		}
	}
	router.mu.Lock()
	defer router.mu.Unlock()
	if factories != 0 || len(router.slots) != 0 || router.nextCall != 0 {
		t.Fatal("invalid input selected or attached a thread")
	}
}

func TestRouterReadDoesNotSpendAPendingCleanupFailure(t *testing.T) {
	room := newRouterTestRoom(testThreadID)
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return room, nil }, nil)
	routerTestCleanup(t, router)
	done := make(chan struct{})
	close(done)
	router.retirements = []*codexRetirement{{done: done, err: errors.New("pending cleanup failure")}}
	client := connectRouterMCP(t, router)
	callCodexMailboxTool(t, client, "inbox", map[string]any{})
	status := callCodexMailboxTool(t, client, "status", map[string]any{})
	if got := routerReceipt(t, status)["attachment_cleanup"]; got == nil || !strings.Contains(got.(string), "pending cleanup failure") {
		t.Fatalf("read consumed cleanup: %+v", got)
	}
	status = callCodexMailboxTool(t, client, "status", map[string]any{})
	if routerReceipt(t, status)["attachment_cleanup"] != nil {
		t.Fatal("ordinary receipt repeated cleanup")
	}
}

func TestRouterExplicitNewerInstructionDoesNotReappearOnItsEvent(t *testing.T) {
	cache := instructionCache{}
	room := newRouterTestRoom(testThreadID)
	old := Instruction{ChannelID: codexMailboxChannel, Revision: 1, Text: "old"}
	newer := Instruction{ChannelID: codexMailboxChannel, Revision: 2, Text: "new"}
	room.attachment.Instructions, room.updates = []Instruction{old}, []Instruction{old}
	cache.capture(room)
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: connectorchat.MailboxMCPTextSizer(nil, codexMCPImplementation())}
	_, _, err := cache.present(connectorchat.RenderedMailbox{Text: "explicit new read", PresentedInstructions: []Instruction{newer}}, p)
	if err != nil {
		t.Fatal(err)
	}
	room.attachment.Instructions, room.updates = []Instruction{newer}, []Instruction{newer}
	cache.capture(room)
	if !reflect.DeepEqual(cache.known[codexMailboxChannel], newer) || len(cache.pending) != 0 {
		t.Fatalf("event repeated a newer explicit read: %+v", cache.pending)
	}
}
