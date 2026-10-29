package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	testSessionID  = "123e4567-e89b-12d3-a456-426614174000"
	otherSessionID = "223e4567-e89b-12d3-a456-426614174000"
)

type fakeRoom struct {
	policy        *connectorchat.RoomInstructions
	pendingPolicy *connectorchat.PresentedRoomInstructions
	attachment    connectorchat.Attachment
	connected     bool
	updates       []connectorchat.Instruction

	mu          sync.Mutex
	ensureCalls int
	sendCalls   int
	lastSend    connectorchat.SendRequest
	closed      int
	statuses    []localroom.AgentStatus

	mailbox      connectorchat.MailboxPage
	acknowledged []string
	seen         []string

	adminCalls    []connectorchat.RoomAdminCall
	adminResponse map[string]any
	adminErr      error
}

func (room *fakeRoom) CurrentRoomInstructions() *connectorchat.RoomInstructions { return room.policy }
func (*fakeRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}
func (*fakeRoom) CommitReadySettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}
func (room *fakeRoom) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions {
	return room.pendingPolicy.Clone()
}
func (room *fakeRoom) ConsumePresentedRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	if shown != nil && room.pendingPolicy != nil && shown.SessionGeneration == room.pendingPolicy.SessionGeneration && shown.Instructions.Equal(room.pendingPolicy.Instructions) {
		room.pendingPolicy = nil
		return true
	}
	return false
}
func (room *fakeRoom) ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	if room.policy == nil {
		return nil, errors.New("no policy")
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone()}, nil
}

func (room *fakeRoom) RoomAdmin(_ context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.adminCalls = append(room.adminCalls, call)
	return connectorchat.RoomAdminResponse{Status: 201, Body: room.adminResponse}, room.adminErr
}

func (room *fakeRoom) MarkSeen(ctx context.Context, ids []string) (connectorchat.MailboxSeen, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if !connectorchat.IsPassive(ctx) {
		return connectorchat.MailboxSeen{}, errors.New("seen is not passive")
	}
	room.seen = append(room.seen, ids...)
	return connectorchat.MailboxSeen{}, nil
}

// fakeSnapshotMemberID is a valid member ID for snapshot projections; the
// fake attachments use readable IDs that the projection would reject.
var fakeSnapshotMemberID, _ = identity.Generate("mem")

func (room *fakeRoom) Attachment() connectorchat.Attachment { return room.attachment }

func (room *fakeRoom) EnsureConnected(context.Context) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.ensureCalls++
	return nil
}

func (room *fakeRoom) Connected() bool { return room.connected }

func (room *fakeRoom) Snapshot(context.Context) (map[string]any, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	status := "idle"
	if len(room.statuses) > 0 {
		status = room.statuses[len(room.statuses)-1].Status
	}
	return map[string]any{"through_sequence": 1, "members": []any{map[string]any{"id": fakeSnapshotMemberID, "status": status, "delivery_paused": false}}}, nil
}

func (room *fakeRoom) History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error) {
	return map[string]any{}, nil
}

func (room *fakeRoom) Send(_ context.Context, request connectorchat.SendRequest) (map[string]any, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.sendCalls++
	room.lastSend = request
	return map[string]any{}, nil
}

func (room *fakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.mailbox, nil
}

func (room *fakeRoom) Message(context.Context, string) (map[string]any, error) {
	return nil, errors.New("fake room has no messages")
}

func (room *fakeRoom) Instruction(context.Context, string) (*connectorchat.Instruction, error) {
	return nil, nil
}

func (room *fakeRoom) Notice(context.Context, string) (map[string]any, error) {
	return nil, errors.New("fake room has no notices")
}

func (room *fakeRoom) AcknowledgeEntries(_ context.Context, ids []string) (connectorchat.MailboxAcknowledgment, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.acknowledged = append(room.acknowledged, ids...)
	receipt := connectorchat.MailboxAcknowledgment{}
	for _, id := range ids {
		receipt.Items = append(receipt.Items, connectorchat.MailboxAcknowledgedItem{ID: id, State: "not_found"})
	}
	return receipt, nil
}

func (room *fakeRoom) PendingInstructionUpdates() []connectorchat.Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	return append([]connectorchat.Instruction(nil), room.updates...)
}

func (room *fakeRoom) ConsumePresentedInstructions(shown []connectorchat.Instruction) int {
	room.mu.Lock()
	defer room.mu.Unlock()
	kept, consumed := room.updates[:0], 0
	for _, update := range room.updates {
		presented := false
		for _, value := range shown {
			presented = presented || value.ChannelID == update.ChannelID && value.Removed == update.Removed && value.Revision >= update.Revision
		}
		if presented {
			consumed++
		} else {
			kept = append(kept, update)
		}
	}
	room.updates = kept
	return consumed
}

func (room *fakeRoom) TakeInstructionUpdates() []connectorchat.Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	updates := append([]connectorchat.Instruction(nil), room.updates...)
	room.updates = nil
	return updates
}

func (room *fakeRoom) Close(context.Context) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.closed++
	return nil
}

func (room *fakeRoom) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.statuses = append(room.statuses, status)
	return nil
}

func TestNewManagedConnectorRequiresFencedCanonicalSession(t *testing.T) {
	factory := func(context.Context, string) (Room, error) {
		return nil, errors.New("unused")
	}
	for name, sessionID := range map[string]string{
		"empty":        "",
		"not a UUID":   "claude-session",
		"noncanonical": "123E4567-E89B-12D3-A456-426614174000",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewManagedConnector(context.Background(), sessionID, factory); err == nil {
				t.Fatal("constructor unexpectedly accepted invalid session")
			}
		})
	}
	if _, err := NewManagedConnector(context.Background(), testSessionID, nil); err == nil {
		t.Fatal("constructor unexpectedly accepted nil factory")
	}
	if _, err := NewManagedConnector(context.Background(), testSessionID, factory); err != nil {
		t.Fatalf("valid constructor: %v", err)
	}
}

func TestBYOCConnectorUsesFencedIdentityWithoutReadGate(t *testing.T) {
	room := &fakeRoom{
		attachment: connectorchat.Attachment{
			MemberID:      "mem_claude_byoc",
			NativeSubject: testSessionID,
			ChannelIDs:    []string{"chn_00000000000000000000000040"},
		},
		connected: true,
	}
	factoryCalls := 0
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(_ context.Context, subject string) (Room, error) {
		factoryCalls++
		if subject != testSessionID {
			t.Fatalf("factory subject = %q", subject)
		}
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	listed, listErr := client.ListTools(context.Background(), nil)
	if listErr != nil || len(listed.Tools) != 30 {
		t.Fatalf("tools=%+v err=%v", listed, listErr)
	}
	connectortest.AssertToolSurface(t, listed.Tools, "attach", "session_check", "session_event", "read_instructions", "message")
	for _, tool := range listed.Tools {
		if tool.Name == "reply" {
			t.Fatal("retired reply tool advertised")
		}
	}

	// There is no read-before-mutate gate: a first send attaches and succeeds.
	connector.earlyWG.Wait()
	if mutation := callTool(t, client, "send", sendArguments("before any read")); mutation.IsError || factoryCalls != 1 {
		t.Fatalf("first send without a prior read = %+v, factory calls = %d", mutation, factoryCalls)
	}
	status := callTool(t, client, "status", map[string]any{})
	body, _ := textResult(t, status)
	if body["attached"] != true || body["native_subject"] != testSessionID || body["delivery_method"] != nil || factoryCalls != 1 {
		t.Fatalf("status = %+v body = %#v factory calls = %d", status, body, factoryCalls)
	}
	if sent := callTool(t, client, "send", sendArguments("after status")); sent.IsError {
		t.Fatalf("send after status = %+v", sent)
	}
	if attached := callTool(t, client, "attach", map[string]any{}); attached.IsError || factoryCalls != 1 {
		t.Fatalf("implicit attach = %+v, factory calls = %d", attached, factoryCalls)
	}
	if wrong := callTool(t, client, "attach", map[string]any{"native_subject": otherSessionID}); !wrong.IsError {
		t.Fatalf("mismatched attach unexpectedly succeeded: %+v", wrong)
	}
}

func TestBYOCReadToolCanPerformSafeFirstAttachment(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude_byoc", NativeSubject: testSessionID}}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if snapshot := callTool(t, client, "room_snapshot", map[string]any{}); snapshot.IsError {
		t.Fatalf("lazy snapshot = %+v", snapshot)
	}
	if sent := callTool(t, client, "send", sendArguments("onboarded")); sent.IsError {
		t.Fatalf("send after lazy snapshot = %+v", sent)
	}
}

func TestBYOCSessionTransitionMismatchFailsClosed(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude_byoc", NativeSubject: testSessionID}}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if status := callTool(t, client, "status", map[string]any{}); status.IsError {
		t.Fatalf("initial status = %+v", status)
	}
	if check := callTool(t, client, "session_check", map[string]any{"native_subject": testSessionID}); check.IsError {
		t.Fatalf("matching check = %+v", check)
	}
	if mismatch := callTool(t, client, "session_check", map[string]any{"native_subject": otherSessionID}); !mismatch.IsError {
		t.Fatalf("mismatched transition unexpectedly succeeded: %+v", mismatch)
	}
	room.mu.Lock()
	closed := room.closed
	room.mu.Unlock()
	if closed != 1 {
		t.Fatalf("mismatch closed room %d times", closed)
	}
	if status := callTool(t, client, "status", map[string]any{}); !status.IsError {
		t.Fatalf("stale status unexpectedly succeeded: %+v", status)
	}
	if snapshot := callTool(t, client, "room_snapshot", map[string]any{}); !snapshot.IsError {
		t.Fatalf("stale snapshot unexpectedly succeeded: %+v", snapshot)
	}
}

func TestBYOCRootSessionEventsPublishStructuredStatus(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude_byoc", NativeSubject: testSessionID}}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	for _, event := range []map[string]any{
		{"native_subject": testSessionID, "event": "user_prompt_submit"},
		{"native_subject": testSessionID, "event": "permission_request"},
		{"native_subject": testSessionID, "event": "post_tool_use"},
		{"native_subject": testSessionID, "event": "stop"},
		{"native_subject": testSessionID, "event": "stop_failure", "error": "rate_limit"},
	} {
		result := callTool(t, client, "session_event", event)
		if result.IsError {
			t.Fatalf("event %#v = %+v", event, result)
		}
	}
	room.mu.Lock()
	statuses := append([]localroom.AgentStatus(nil), room.statuses...)
	room.mu.Unlock()
	if len(statuses) != 5 || statuses[0].Status != "busy" || statuses[1].Status != "busy" ||
		statuses[1].Reason == nil || statuses[1].Reason.Code != "waiting_for_user" || statuses[1].Reason.Summary != "Waiting in its own app." ||
		statuses[3].Status != "idle" || statuses[4].Status != "unavailable" || statuses[4].Reason.Code != "rate_limited" {
		t.Fatalf("statuses = %#v", statuses)
	}
	ignored := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "post_tool_use", "agent_id": "agent-sub",
	})
	body, ok := ignored.StructuredContent.(map[string]any)
	if ignored.IsError || !ok || body["observed"] != false || body["root"] != false {
		t.Fatalf("ignored subagent event = %+v body=%#v", ignored, ignored.StructuredContent)
	}
	room.mu.Lock()
	count := len(room.statuses)
	room.mu.Unlock()
	if count != 5 {
		t.Fatalf("subagent event published status; count = %d", count)
	}
}

func TestBYOCSessionEventRejectsIdentityAndVocabularyDrift(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude_byoc", NativeSubject: testSessionID}}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	for _, input := range []map[string]any{
		{"native_subject": testSessionID, "event": "invented"},
		{"native_subject": testSessionID, "event": "stop_failure", "error": "invented"},
		{"native_subject": testSessionID, "event": "stop", "error": "rate_limit"},
	} {
		if result := callTool(t, client, "session_event", input); !result.IsError {
			t.Fatalf("invalid event unexpectedly accepted: %#v", input)
		}
	}
	if result := callTool(t, client, "session_event", map[string]any{"native_subject": otherSessionID, "event": "stop"}); !result.IsError {
		t.Fatal("mismatched event identity unexpectedly accepted")
	}
	if result := callTool(t, client, "status", map[string]any{}); !result.IsError {
		t.Fatal("identity mismatch did not stale connector")
	}
}

func TestRunBYOCMCPRejectsMissingHarnessIdentityBeforeServing(t *testing.T) {
	t.Setenv(expectedRoomEnvironment, "prj_00000000000000000000000000")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CLAUDE_PROJECT_DIR", t.TempDir())
	if err := RunBYOCMCP(context.Background(), bytes.NewReader(nil), &bytes.Buffer{}); err == nil {
		t.Fatal("missing Claude-owned identity unexpectedly accepted")
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", testSessionID)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "invalid-native-session")
	if err := RunBYOCMCP(context.Background(), bytes.NewReader(nil), &bytes.Buffer{}); err == nil {
		t.Fatal("invalid native session unexpectedly accepted")
	}
}

func TestManagedConnectorRequiresExactAttachBeforeRoomTools(t *testing.T) {
	room := &fakeRoom{
		attachment: connectorchat.Attachment{
			MemberID:      "mem_claude",
			NativeSubject: testSessionID,
			ChannelIDs:    []string{"chn_00000000000000000000000040"},
		},
		connected: true,
	}
	factoryCalls := 0
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(_ context.Context, subject string) (Room, error) {
		factoryCalls++
		if subject != testSessionID {
			t.Fatalf("factory subject = %q", subject)
		}
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	listed, listErr := client.ListTools(context.Background(), nil)
	if listErr != nil || len(listed.Tools) != 28 {
		t.Fatalf("tools=%+v err=%v", listed, listErr)
	}
	connectortest.AssertToolSurface(t, listed.Tools, "attach", "read_instructions", "message")
	for _, tool := range listed.Tools {
		if tool.Name == "reply" {
			t.Fatal("retired reply tool advertised")
		}
	}

	status := callTool(t, client, "status", map[string]any{})
	if status.IsError || factoryCalls != 0 {
		t.Fatalf("unattached status = %+v, factory calls = %d", status, factoryCalls)
	}
	if statusBody, _ := textResult(t, status); statusBody["attached"] != false {
		t.Fatalf("unattached status body = %#v", statusBody)
	}

	preAttach := callTool(t, client, "send", sendArguments("pre-attach"))
	if !preAttach.IsError || factoryCalls != 0 || room.sendCalls != 0 {
		t.Fatalf("pre-attach send = %+v, factory calls = %d, sends = %d", preAttach, factoryCalls, room.sendCalls)
	}

	for _, subject := range []string{otherSessionID, "123E4567-E89B-12D3-A456-426614174000"} {
		result := callTool(t, client, "attach", map[string]any{"native_subject": subject})
		if !result.IsError || factoryCalls != 0 {
			t.Fatalf("attach %q = %+v, factory calls = %d", subject, result, factoryCalls)
		}
	}

	attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID})
	if attached.IsError || factoryCalls != 1 {
		t.Fatalf("attach = %+v, factory calls = %d", attached, factoryCalls)
	}
	repeated := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID})
	if repeated.IsError || factoryCalls != 1 {
		t.Fatalf("repeated attach = %+v, factory calls = %d", repeated, factoryCalls)
	}

	status = callTool(t, client, "status", map[string]any{})
	if statusBody, _ := textResult(t, status); statusBody["attached"] != true || statusBody["delivery_method"] != nil {
		t.Fatalf("attached status = %+v body = %#v", status, statusBody)
	}

	sent := callTool(t, client, "send", sendArguments("after-attach"))
	room.mu.Lock()
	sendCalls := room.sendCalls
	ensureCalls := room.ensureCalls
	room.mu.Unlock()
	if sent.IsError || sendCalls != 1 || ensureCalls != 1 {
		t.Fatalf("send = %+v, sends = %d, ensures = %d", sent, sendCalls, ensureCalls)
	}
}

func TestMismatchedRoomIdentityIsClosedAndCanRetry(t *testing.T) {
	wrong := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_wrong", NativeSubject: otherSessionID}}
	right := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_right", NativeSubject: testSessionID}}
	factoryCalls := 0
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		factoryCalls++
		if factoryCalls == 1 {
			return wrong, nil
		}
		return right, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	arguments := map[string]any{"native_subject": testSessionID}

	first := callTool(t, client, "attach", arguments)
	wrong.mu.Lock()
	wrongClosed := wrong.closed
	wrong.mu.Unlock()
	if !first.IsError || factoryCalls != 1 || wrongClosed != 1 {
		t.Fatalf("first attach = %+v, calls = %d, wrong closed = %d", first, factoryCalls, wrongClosed)
	}
	second := callTool(t, client, "attach", arguments)
	if second.IsError || factoryCalls != 2 {
		t.Fatalf("retry attach = %+v, calls = %d", second, factoryCalls)
	}
}

func TestNilRoomDoesNotBind(t *testing.T) {
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	result := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID})
	if !result.IsError {
		t.Fatalf("nil-room attach unexpectedly succeeded: %+v", result)
	}
}

func sendArguments(key string) map[string]any {
	return map[string]any{
		"idempotency_key":      key,
		"channel_id":           "chn_00000000000000000000000040",
		"recipient_member_ids": []string{"mem_other"},
		"text":                 "hello",
	}
}

func callTool(t *testing.T, client *mcp.ClientSession, name string, arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return result
}

func connectTestMCP(t *testing.T, connector *Connector) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	go func() { serverDone <- connector.NewServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-profile-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		cancel()
		<-serverDone
		_ = connector.Close(context.Background())
	})
	return session
}

// A Stop that another hook blocks continues the turn. PreToolUse is the first
// native signal of that continuation, so it must republish busy after idle.
func TestBYOCPreToolUseRepublishesBusyAfterStop(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude_byoc", NativeSubject: testSessionID}}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	for _, event := range []string{"stop", "pre_tool_use"} {
		if result := callTool(t, client, "session_event", map[string]any{"native_subject": testSessionID, "event": event}); result.IsError {
			t.Fatalf("%s = %+v", event, result)
		}
	}
	if failed := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "pre_tool_use", "error": "rate_limit",
	}); !failed.IsError {
		t.Fatalf("pre_tool_use accepted an error type: %+v", failed)
	}
	room.mu.Lock()
	statuses := append([]localroom.AgentStatus(nil), room.statuses...)
	room.mu.Unlock()
	if len(statuses) != 2 || statuses[0].Status != "idle" || statuses[1].Status != "busy" {
		t.Fatalf("statuses = %#v", statuses)
	}
}

// Compatibility input is held outside the terminal while Claude works. After a
// blocked Stop reported idle, PreToolUse must close that gate again. A
// cancelled context probes the gate without timing: closed, Wake returns a
// no-effect wait error; open, it submits.
func TestBYOCCompatibilityPreToolUseClosesIdleGate(t *testing.T) {
	submitter := &fakeTerminalSubmitter{}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	// No wake-ups arrive: only this test's probes can reach the submitter.
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	connector, err := NewBYOCConnectorWithCompatibility(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	event := func(name string) {
		t.Helper()
		if result := callTool(t, client, "session_event", map[string]any{"native_subject": testSessionID, "event": name}); result.IsError {
			t.Fatalf("%s = %+v", name, result.Content[0])
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	submitted := func() int {
		submitter.mu.Lock()
		defer submitter.mu.Unlock()
		return len(submitter.submitted)
	}

	event("stop")
	event("pre_tool_use")
	err = driver.Wake(cancelled, "Held while working.")
	var effect *DriverError
	if !errors.As(err, &effect) || effect.Operation != "wait-idle" || !effect.DefiniteNoEffect || submitted() != 0 {
		t.Fatalf("closed gate: err=%v submitted=%d", err, submitted())
	}

	// Control: the next Stop reopens the gate and the same probe submits.
	event("stop")
	_ = driver.Wake(cancelled, "Submitted at the boundary.")
	if submitted() != 1 {
		t.Fatalf("open gate did not submit; submitted=%d", submitted())
	}
}

func TestRoomAdminToolsCallTheCoreAndReturnCompactReceipts(t *testing.T) {
	room := &fakeRoom{
		attachment:    connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID},
		connected:     true,
		adminResponse: map[string]any{"id": "chn_new", "revision": json.Number("1"), "name": "ops", "description": "Live room"},
	}
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	// Arguments are checked before any room is acquired or request made.
	if invalid := callTool(t, client, "create_channel", map[string]any{"idempotency_key": "k1", "name": "global"}); !invalid.IsError || len(room.adminCalls) != 0 {
		t.Fatalf("invalid create = %+v, calls = %d", invalid, len(room.adminCalls))
	}
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	created := callTool(t, client, "create_channel", map[string]any{"idempotency_key": "k1", "name": "ops", "description": "Live room"})
	body, _ := textResult(t, created)
	if body["channel_id"] != "chn_new" || body["result"] != "created" || body["description"] != nil || len(room.adminCalls) != 1 ||
		room.adminCalls[0].Path != "/v1/channels" || room.adminCalls[0].IdempotencyKey != "k1" {
		t.Fatalf("create receipt = %#v, calls = %+v", body, room.adminCalls)
	}
	room.adminErr = errors.New("Teamup API returned HTTP 403 (forbidden): operation is not authorized")
	if refused := callTool(t, client, "archive_channel", map[string]any{"channel_id": "chn_new", "expected_revision": 1}); !refused.IsError {
		t.Fatalf("a refusal must be an error result: %+v", refused)
	}
}

func TestRoomAdminUsesTheRoomSnapshotInsteadOfProjectFallback(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, connected: true,
		adminResponse: map[string]any{"id": "chn_new", "revision": json.Number("1")}}
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	connector.settings = func(context.Context) (settings.Settings, error) {
		return settings.Settings{}, errors.New("settings unreadable")
	}
	// A successful room-dependent result never consults the project fallback;
	// its attached room owns the serving snapshot.
	if result := callTool(t, client, "create_channel", map[string]any{"idempotency_key": "k1", "name": "ops"}); result.IsError || len(room.adminCalls) != 1 {
		t.Fatalf("result = %+v, writes = %d", result, len(room.adminCalls))
	}
}

func (room *fakeRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *fakeRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *fakeRoom) SubmitQuestionBatch(_ context.Context, messageID string, _ []connectorchat.QuestionAnswerInput, _ string) (map[string]any, error) {
	return map[string]any{"message_id": messageID, "state": "answered", "sequence": 9, "reply_status": "sent", "reply_message_id": "msg_reply"}, nil
}

func (room *fakeRoom) WithdrawQuestionBatch(_ context.Context, messageID, _ string) (map[string]any, error) {
	return map[string]any{"message_id": messageID, "state": "withdrawn", "sequence": 9}, nil
}

func (room *fakeRoom) QuestionBatches(context.Context, connectorchat.QuestionBatchesRequest) (map[string]any, error) {
	return map[string]any{"items": []any{}, "next_after_sequence": 0, "has_more": false, "total": 0}, nil
}

func (room *fakeRoom) ReportWholeMessages(ctx context.Context, items []connectorchat.ReadAheadItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err := room.MarkSeen(ctx, ids)
	return err
}

func (room *fakeRoom) OwnMember() connectorchat.Member {
	return connectorchat.Member{ID: room.attachment.MemberID, Membership: "active"}
}
