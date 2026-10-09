package claude

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	testSessionID  = "123e4567-e89b-12d3-a456-426614174000"
	otherSessionID = "223e4567-e89b-12d3-a456-426614174000"
)

type fakeRoom struct {
	attachment connectorchat.Attachment
	connected  bool
	updates    []connectorchat.Instruction

	mu          sync.Mutex
	ensureCalls int
	sendCalls   int
	closed      int
	statuses    []localroom.AgentStatus
}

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
	return map[string]any{"members": []any{map[string]any{"id": room.attachment.MemberID, "status": status, "delivery_paused": false}}}, nil
}

func (room *fakeRoom) History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error) {
	return map[string]any{}, nil
}

func (room *fakeRoom) Send(context.Context, connectorchat.SendRequest) (map[string]any, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.sendCalls++
	return map[string]any{}, nil
}

func (room *fakeRoom) Acknowledge(context.Context, int64) (map[string]any, error) {
	return map[string]any{}, nil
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
			ChannelIDs:    []string{"chn_global"},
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
	if listErr != nil || len(listed.Tools) != 10 {
		t.Fatalf("tools=%+v err=%v", listed, listErr)
	}
	connectortest.AssertToolSurface(t, listed.Tools, "attach", "session_check", "session_event")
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
	body, ok := status.StructuredContent.(map[string]any)
	if status.IsError || !ok || body["attached"] != true || body["native_subject"] != testSessionID || body["delivery_method"] != nil || factoryCalls != 1 {
		t.Fatalf("status = %+v body = %#v factory calls = %d", status, status.StructuredContent, factoryCalls)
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
	if len(statuses) != 5 || statuses[0].Status != "busy" || statuses[1].Status != "unavailable" ||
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
			ChannelIDs:    []string{"chn_global"},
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
	if listErr != nil || len(listed.Tools) != 8 {
		t.Fatalf("tools=%+v err=%v", listed, listErr)
	}
	connectortest.AssertToolSurface(t, listed.Tools, "attach")
	for _, tool := range listed.Tools {
		if tool.Name == "reply" {
			t.Fatal("retired reply tool advertised")
		}
	}

	status := callTool(t, client, "status", map[string]any{})
	if status.IsError || factoryCalls != 0 {
		t.Fatalf("unattached status = %+v, factory calls = %d", status, factoryCalls)
	}
	statusBody, ok := status.StructuredContent.(map[string]any)
	if !ok || statusBody["attached"] != false {
		t.Fatalf("unattached status body = %#v", status.StructuredContent)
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
	statusBody, ok = status.StructuredContent.(map[string]any)
	if status.IsError || !ok || statusBody["attached"] != true || statusBody["delivery_method"] != nil {
		t.Fatalf("attached status = %+v body = %#v", status, status.StructuredContent)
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

func TestManagedDriverStartsOnlyAfterExactAttachment(t *testing.T) {
	store := deliveryFixture()
	store.finishDone = make(chan struct{}, 1)
	driver := &fakeNativeDriver{response: DriverResponse{
		Version: driverProtocolVersion, InputID: testInputID,
		CommandUUID: "e643265a-95d9-53e8-8454-5f03168e2125", NativeSessionID: testSessionID,
		Outcome: "succeeded", ReceiptState: "queued",
	}}
	room := &deliveryRoom{
		fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, connected: true},
		store:    store,
	}
	connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	select {
	case <-store.finishDone:
		t.Fatal("delivery ran before attachment")
	default:
	}
	attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID})
	if attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	select {
	case <-store.finishDone:
	case <-time.After(time.Second):
		t.Fatal("delivery pump did not finish the pending delivery")
	}
	status := callTool(t, client, "status", map[string]any{})
	body, ok := status.StructuredContent.(map[string]any)
	if status.IsError || !ok || body["member"] == nil {
		t.Fatalf("status = %+v body = %#v", status, status.StructuredContent)
	}
}

func TestBYOCCompatibilityDeliveryRequiresExactRootPromptHook(t *testing.T) {
	store := deliveryFixture()
	store.finishDone = make(chan struct{}, 1)
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := &deliveryRoom{
		fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, connected: true},
		store:    store,
	}
	connector, err := NewBYOCConnectorWithCompatibility(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	// A lifecycle hook can be Claude's first Teamup interaction. It must start
	// compatibility delivery without requiring a preceding explicit tool call.
	idle := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "stop",
	})
	if idle.IsError {
		t.Fatalf("idle hook = %+v", idle)
	}
	var prompt string
	select {
	case prompt = <-submitter.prompts:
	case <-time.After(time.Second):
		t.Fatal("compatibility delivery did not reach the terminal submitter")
	}
	ignored := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "user_prompt_submit", "agent_id": "subagent", "prompt": prompt,
	})
	if ignored.IsError {
		t.Fatalf("subagent hook = %+v", ignored)
	}
	select {
	case <-store.finishDone:
		t.Fatal("subagent hook incorrectly completed root delivery")
	case <-time.After(20 * time.Millisecond):
	}
	receipt := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "user_prompt_submit", "prompt": prompt,
	})
	if receipt.IsError {
		t.Fatalf("root hook = %+v", receipt)
	}
	select {
	case <-store.finishDone:
	case <-time.After(time.Second):
		t.Fatal("exact root hook did not complete compatibility delivery")
	}
	store.mu.Lock()
	outcome := store.finish[0]
	store.mu.Unlock()
	if outcome.Outcome != "succeeded" || outcome.Boundary != "accepted" {
		t.Fatalf("outcome = %+v", outcome)
	}
	status := callTool(t, client, "status", map[string]any{})
	body, ok := status.StructuredContent.(map[string]any)
	if status.IsError || !ok || body["member"] == nil {
		t.Fatalf("status = %+v body=%#v", status, status.StructuredContent)
	}
}

func TestBYOCSessionMessageDeliveryRunsDuringActiveTurn(t *testing.T) {
	store := deliveryFixture()
	store.finishDone = make(chan struct{}, 1)
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := &deliveryRoom{
		fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, connected: true},
		store:    store,
	}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	working := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "user_prompt_submit", "prompt": "human turn already active",
	})
	if working.IsError {
		t.Fatalf("working hook = %+v", working)
	}
	var prompt string
	select {
	case prompt = <-submitter.prompts:
	case <-time.After(time.Second):
		t.Fatal("native session message incorrectly waited for idle")
	}
	receipt := callTool(t, client, "session_event", map[string]any{
		"native_subject": testSessionID, "event": "user_prompt_submit", "prompt": prompt,
	})
	if receipt.IsError {
		t.Fatalf("native message receipt = %+v", receipt)
	}
	select {
	case <-store.finishDone:
	case <-time.After(time.Second):
		t.Fatal("native session message did not complete")
	}
	store.mu.Lock()
	outcome := store.finish[0]
	store.mu.Unlock()
	if outcome.Outcome != "succeeded" || outcome.Boundary != "native_queue" {
		t.Fatalf("outcome = %+v", outcome)
	}
	status := callTool(t, client, "status", map[string]any{})
	body, ok := status.StructuredContent.(map[string]any)
	if status.IsError || !ok || body["member"] == nil {
		t.Fatalf("status = %+v body=%#v", status, status.StructuredContent)
	}
}

func TestManagedDriverRequiresDeliveryCapableRoom(t *testing.T) {
	connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) {
			return &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, nil
		}, &fakeNativeDriver{})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	result := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID})
	if !result.IsError {
		t.Fatalf("attach unexpectedly succeeded: %+v", result)
	}
}

type deliveryRoom struct {
	fakeRoom
	store *fakeDeliveryStore
}

func (room *deliveryRoom) PendingDeliveries(ctx context.Context, memberID string, limit int) ([]connectorchat.DeliveryDocument, error) {
	return room.store.PendingDeliveries(ctx, memberID, limit)
}

func (room *deliveryRoom) InputTransport() connectorchat.InputTransport { return room.store }

func sendArguments(key string) map[string]any {
	return map[string]any{
		"idempotency_key":      key,
		"channel_id":           "chn_global",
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
// cancelled context probes the gate without timing: closed, Execute returns a
// no-effect wait error; open, it submits.
func TestBYOCCompatibilityPreToolUseClosesIdleGate(t *testing.T) {
	submitter := &fakeTerminalSubmitter{}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	// No pending deliveries: only this test's probes can reach the submitter.
	room := &deliveryRoom{
		fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, connected: true},
		store:    &fakeDeliveryStore{},
	}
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
	_, err = driver.Execute(cancelled, testInputID, "Held while working.")
	var effect *DriverError
	if !errors.As(err, &effect) || effect.Operation != "wait-idle" || !effect.DefiniteNoEffect || submitted() != 0 {
		t.Fatalf("closed gate: err=%v submitted=%d", err, submitted())
	}

	// Control: the next Stop reopens the gate and the same probe submits.
	event("stop")
	_, _ = driver.Execute(cancelled, testInputID, "Submitted at the boundary.")
	if submitted() != 1 {
		t.Fatalf("open gate did not submit; submitted=%d", submitted())
	}
}
