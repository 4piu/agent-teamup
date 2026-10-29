package codex

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testThreadID = "123e4567-e89b-12d3-a456-426614174000"

func TestManagedBootstrapProfileSharesNativeIdentityWithBYOC(t *testing.T) {
	profile := managedBootstrapProfile()
	if profile.AdapterID != ManagedAdapterID || profile.AdapterVersion != AdapterVersion ||
		profile.SubjectNamespace != SubjectNamespace || profile.AdapterID == AdapterID {
		t.Fatalf("managed profile = %+v", profile)
	}
}

type fakeRoom struct {
	attachment      Attachment
	snapshotStarted chan struct{}
	snapshotRelease chan struct{}
	snapshotErr     error
	mu              sync.Mutex
	closed          int
	sendCalls       int
	lastSend        sendRequest
	updates         []Instruction
	seen            []string
	seenAfterClose  bool
	seenError       error
	adminCalls      []connectorchat.RoomAdminCall
	admin           func(connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error)
}

func (room *fakeRoom) MarkSeen(ctx context.Context, ids []string) (connectorchat.MailboxSeen, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if !connectorchat.IsPassive(ctx) {
		return connectorchat.MailboxSeen{}, errors.New("seen is not passive")
	}
	room.seen = append(room.seen, ids...)
	room.seenAfterClose = room.seenAfterClose || room.closed > 0
	return connectorchat.MailboxSeen{}, room.seenError
}

func (room *fakeRoom) Attachment() Attachment                { return room.attachment }
func (room *fakeRoom) ensureConnected(context.Context) error { return nil }
func (room *fakeRoom) isConnected() bool                     { return true }
func (room *fakeRoom) attachmentAndAcknowledgeInstructions() Attachment {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.updates = nil
	return room.attachment
}
func (room *fakeRoom) takeInstructionUpdates() []Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	updates := append([]Instruction(nil), room.updates...)
	room.updates = nil
	return updates
}
func (room *fakeRoom) snapshot(ctx context.Context) (map[string]any, error) {
	if room.snapshotStarted != nil {
		close(room.snapshotStarted)
	}
	if room.snapshotRelease != nil {
		select {
		case <-room.snapshotRelease:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if room.snapshotErr != nil {
		return nil, room.snapshotErr
	}
	return map[string]any{"through_sequence": 0, "members": []any{}, "channels": []any{}}, nil
}

func (room *fakeRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	return room.snapshot(ctx)
}
func (room *fakeRoom) History(ctx context.Context, input historyRequest, inbox bool) (map[string]any, error) {
	return room.history(ctx, input, inbox)
}
func (room *fakeRoom) Instruction(context.Context, string) (*Instruction, error) { return nil, nil }
func (room *fakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	return connectorchat.MailboxPage{}, nil
}
func (room *fakeRoom) Message(context.Context, string) (map[string]any, error) {
	return nil, errors.New("not found")
}
func (room *fakeRoom) Notice(context.Context, string) (map[string]any, error) {
	return nil, errors.New("not found")
}
func (room *fakeRoom) AcknowledgeEntries(_ context.Context, ids []string) (connectorchat.MailboxAcknowledgment, error) {
	result := connectorchat.MailboxAcknowledgment{}
	for _, id := range ids {
		result.Items = append(result.Items, connectorchat.MailboxAcknowledgedItem{ID: id, State: "acknowledged"})
	}
	return result, nil
}
func (room *fakeRoom) PendingInstructionUpdates() []Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	return append([]Instruction(nil), room.updates...)
}
func (room *fakeRoom) ConsumePresentedInstructions(presented []Instruction) int {
	room.mu.Lock()
	defer room.mu.Unlock()
	kept := room.updates[:0]
	consumed := 0
	for _, pending := range room.updates {
		matched := false
		for _, shown := range presented {
			if shown.ChannelID == pending.ChannelID && shown.Removed == pending.Removed &&
				(shown.Revision > pending.Revision || shown.Revision == pending.Revision && shown.Text == pending.Text) {
				matched = true
				break
			}
		}
		if matched {
			consumed++
		} else {
			kept = append(kept, pending)
		}
	}
	room.updates = kept
	return consumed
}
func (room *fakeRoom) history(context.Context, historyRequest, bool) (map[string]any, error) {
	return map[string]any{}, nil
}
func (room *fakeRoom) send(_ context.Context, request sendRequest) (map[string]any, error) {
	room.mu.Lock()
	room.sendCalls++
	room.lastSend = request
	room.mu.Unlock()
	return map[string]any{}, nil
}
func (room *fakeRoom) acknowledge(context.Context, int64) (map[string]any, error) {
	return map[string]any{}, nil
}
func (room *fakeRoom) Close(context.Context) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.closed++
	return nil
}

func TestEveryChatToolRequiresTheBoundTrustedThread(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)
	listed, listErr := client.ListTools(context.Background(), nil)
	if listErr != nil || len(listed.Tools) != 28 {
		t.Fatalf("tools=%+v err=%v", listed, listErr)
	}
	names := make(map[string]bool)
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	for _, name := range append([]string{"attach", "status", "room_snapshot", "read_instructions", "history", "inbox", "message", "send", "acknowledge", "leave"}, slices.Concat(connectorchat.RoomAdminTools, connectorchat.ReactionTools)...) {
		if !names[name] {
			t.Fatalf("missing mailbox tool %s", name)
		}
	}
	for _, tool := range listed.Tools {
		if tool.Name == "reply" {
			t.Fatal("retired reply tool advertised")
		}
	}
	attached, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"},
	})
	if err != nil || attached.IsError {
		t.Fatalf("attach failed: %v %+v", err, attached)
	}
	arguments := map[string]map[string]any{
		"room_snapshot": {},
		"history":       {},
		"inbox":         {},
		"send":          {"idempotency_key": "test-send", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello", "reply_to_message_id": "msg_test"},
		"acknowledge":   {"ids": []string{"msg_00000000000000000000000000"}},
		// Room administration needs the same bound thread as every chat tool.
		"create_channel":  {"idempotency_key": "test-create", "name": "ops"},
		"archive_channel": {"channel_id": "chn_ops", "expected_revision": 1},
		// The worker tools need it too.
		"worker_conversation":   {"binding_id": "bnd_test"},
		"worker_message":        {"binding_id": "bnd_test", "text": "hello", "idempotency_key": "test-worker"},
		"worker_add":            {"harness_id": "claude", "idempotency_key": "test-worker-add"},
		"worker_remove":         {"binding_id": "bnd_test", "expected_revision": 1, "conversation": "keep", "idempotency_key": "test-worker-remove"},
		"worker_clear":          {"binding_id": "bnd_test", "expected_revision": 1, "idempotency_key": "test-worker-clear"},
		"worker_compact":        {"binding_id": "bnd_test", "expected_revision": 1, "idempotency_key": "test-worker-compact"},
		"set_room_instructions": {"expected_revision": 1, "text": "Policy"},
	}
	for tool, values := range arguments {
		for _, meta := range []mcp.Meta{nil, {"threadId": "223e4567-e89b-12d3-a456-426614174000"}} {
			result, callErr := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Meta: meta, Arguments: values})
			if callErr != nil || !result.IsError {
				t.Errorf("%s with metadata %#v = err %v result %+v", tool, meta, callErr, result)
			}
		}
	}
}

func TestAttachRequiresMatchingTrustedCanonicalThread(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID, ChannelIDs: []string{"chn_global"}}}
	calls := 0
	connector := newConnector(context.Background(), func(_ context.Context, subject string) (Room, error) {
		calls++
		if subject != testThreadID {
			t.Fatalf("factory subject = %q", subject)
		}
		return room, nil
	})
	client := connectTestMCP(t, connector)

	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"},
	})
	if err != nil || result.IsError {
		t.Fatalf("attach failed: err=%v result=%+v", err, result)
	}
	if calls != 1 {
		t.Fatalf("factory calls = %d, want 1", calls)
	}

	result, err = client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "resume"},
	})
	if err != nil || result.IsError || calls != 1 {
		t.Fatalf("idempotent attach: err=%v result=%+v calls=%d", err, result, calls)
	}

	for name, params := range map[string]*mcp.CallToolParams{
		"missing metadata": {Name: "attach", Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}},
		"mismatch":         {Name: "attach", Meta: mcp.Meta{"threadId": "223e4567-e89b-12d3-a456-426614174000"}, Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}},
		"noncanonical":     {Name: "attach", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"native_subject": "123E4567-E89B-12D3-A456-426614174000", "source": "startup"}},
	} {
		t.Run(name, func(t *testing.T) {
			failed, callErr := client.CallTool(context.Background(), params)
			if callErr != nil {
				t.Fatalf("protocol error: %v", callErr)
			}
			if !failed.IsError {
				t.Fatal("call unexpectedly succeeded")
			}
		})
	}
}

func TestStatusIsBoundToCallingThread(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)
	attach, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"},
	})
	if err != nil || attach.IsError {
		t.Fatalf("attach failed: %v %+v", err, attach)
	}
	status, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
	})
	if err != nil || status.IsError {
		t.Fatalf("status failed: %v %+v", err, status)
	}
	wrong, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "status", Meta: mcp.Meta{"threadId": "223e4567-e89b-12d3-a456-426614174000"}, Arguments: map[string]any{},
	})
	if err != nil || !wrong.IsError {
		t.Fatalf("wrong-thread status: err=%v result=%+v", err, wrong)
	}
}

func TestFirstModelToolLazilyAttachesWithTrustedThread(t *testing.T) {
	for _, tool := range []string{"status", "room_snapshot"} {
		t.Run(tool, func(t *testing.T) {
			calls := 0
			room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}
			connector := newConnector(context.Background(), func(_ context.Context, subject string) (Room, error) {
				calls++
				if subject != testThreadID {
					t.Fatalf("factory subject = %q", subject)
				}
				return room, nil
			})
			client := connectTestMCP(t, connector)
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
				Name: tool, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
			})
			if err != nil || result.IsError || calls != 1 {
				t.Fatalf("lazy %s attach: err=%v result=%+v calls=%d", tool, err, result, calls)
			}
			wrong, err := client.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "status", Meta: mcp.Meta{"threadId": "223e4567-e89b-12d3-a456-426614174000"}, Arguments: map[string]any{},
			})
			if err != nil || !wrong.IsError || calls != 1 {
				t.Fatalf("wrong-thread lazy attach: err=%v result=%+v calls=%d", err, wrong, calls)
			}
		})
	}
}

func TestFirstMutatingToolAttachesWithoutPriorRead(t *testing.T) {
	for tool, arguments := range map[string]map[string]any{
		"send":        {"idempotency_key": "test-send", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello", "reply_to_message_id": "msg_test"},
		"acknowledge": {"ids": []string{"msg_00000000000000000000000000"}},
	} {
		t.Run(tool, func(t *testing.T) {
			calls := 0
			connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
				calls++
				return &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}, nil
			})
			client := connectTestMCP(t, connector)
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
				Name: tool, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: arguments,
			})
			if err != nil || result.IsError || calls != 1 {
				t.Fatalf("first %s mutation: err=%v result=%+v factory calls=%d", tool, err, result, calls)
			}
			status, err := client.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
			})
			if err != nil || status.IsError || calls != 1 {
				t.Fatalf("onboarding status: err=%v result=%+v factory calls=%d", err, status, calls)
			}
			result, err = client.CallTool(context.Background(), &mcp.CallToolParams{
				Name: tool, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: arguments,
			})
			if err != nil || result.IsError || calls != 1 {
				t.Fatalf("attached %s mutation: err=%v result=%+v factory calls=%d", tool, err, result, calls)
			}
		})
	}
}

func TestFailedReadDoesNotBlockMutation(t *testing.T) {
	room := &fakeRoom{
		attachment:  Attachment{MemberID: "mem_test", NativeSubject: testThreadID},
		snapshotErr: errors.New("snapshot failed"),
	}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)

	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "room_snapshot", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
	})
	if err != nil || !result.IsError {
		t.Fatalf("failed snapshot = err %v result %+v", err, result)
	}
	result, err = client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{
			"idempotency_key": "test-send", "channel_id": "chn_global",
			"recipient_member_ids": []string{"mem_other"}, "text": "hello",
		},
	})
	room.mu.Lock()
	sendCalls := room.sendCalls
	room.mu.Unlock()
	if err != nil || result.IsError || sendCalls != 1 {
		t.Fatalf("mutation after failed read = err %v result %+v send calls %d", err, result, sendCalls)
	}

	status, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
	})
	if err != nil || status.IsError {
		t.Fatalf("status onboarding = err %v result %+v", err, status)
	}
	result, err = client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{
			"idempotency_key": "test-send-after-status", "channel_id": "chn_global",
			"recipient_member_ids": []string{"mem_other"}, "text": "hello",
		},
	})
	room.mu.Lock()
	sendCalls = room.sendCalls
	room.mu.Unlock()
	if err != nil || result.IsError || sendCalls != 2 {
		t.Fatalf("mutation after status = err %v result %+v send calls %d", err, result, sendCalls)
	}
}

func TestConcurrentMutationDoesNotWaitForIndependentRead(t *testing.T) {
	room := &fakeRoom{
		attachment:      Attachment{MemberID: "mem_test", NativeSubject: testThreadID},
		snapshotStarted: make(chan struct{}),
		snapshotRelease: make(chan struct{}),
	}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)

	type callResult struct {
		result *mcp.CallToolResult
		err    error
	}
	snapshotResult := make(chan callResult, 1)
	go func() {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "room_snapshot", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
		})
		snapshotResult <- callResult{result: result, err: err}
	}()
	<-room.snapshotStarted

	mutation, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{
			"idempotency_key": "test-concurrent-send", "channel_id": "chn_global",
			"recipient_member_ids": []string{"mem_other"}, "text": "hello",
		},
	})
	room.mu.Lock()
	sendCalls := room.sendCalls
	room.mu.Unlock()
	if err != nil || mutation.IsError || sendCalls != 1 {
		t.Fatalf("concurrent mutation = err %v result %+v send calls %d", err, mutation, sendCalls)
	}

	close(room.snapshotRelease)
	completed := <-snapshotResult
	if completed.err != nil || completed.result.IsError {
		t.Fatalf("snapshot completion = err %v result %+v", completed.err, completed.result)
	}
	mutation, err = client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "send", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{
			"idempotency_key": "test-send-after-snapshot", "channel_id": "chn_global",
			"recipient_member_ids": []string{"mem_other"}, "text": "hello",
		},
	})
	room.mu.Lock()
	sendCalls = room.sendCalls
	room.mu.Unlock()
	if err != nil || mutation.IsError || sendCalls != 2 {
		t.Fatalf("mutation after snapshot = err %v result %+v send calls %d", err, mutation, sendCalls)
	}
}

func TestLazyAttachFailureCanRetry(t *testing.T) {
	calls := 0
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("room unavailable")
		}
		return &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}, nil
	})
	client := connectTestMCP(t, connector)
	params := &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{}}
	first, err := client.CallTool(context.Background(), params)
	if err != nil || !first.IsError {
		t.Fatalf("first status = err %v result %+v", err, first)
	}
	second, err := client.CallTool(context.Background(), params)
	if err != nil || second.IsError || calls != 2 {
		t.Fatalf("second status = err %v result %+v calls %d", err, second, calls)
	}
}

func TestAttachFailureDoesNotBind(t *testing.T) {
	calls := 0
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("room unavailable")
		}
		return &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}, nil
	})
	client := connectTestMCP(t, connector)
	params := &mcp.CallToolParams{Name: "attach", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}}
	first, err := client.CallTool(context.Background(), params)
	if err != nil || !first.IsError {
		t.Fatalf("first attach = err %v result %+v", err, first)
	}
	second, err := client.CallTool(context.Background(), params)
	if err != nil || second.IsError || calls != 2 {
		t.Fatalf("second attach = err %v result %+v calls %d", err, second, calls)
	}
}

func connectTestMCP(t *testing.T, connector *Connector) *mcp.ClientSession {
	t.Helper()
	if connector.settings == nil {
		connector.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	go func() { serverDone <- connector.NewServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "codex-profile-test", Version: "1"}, nil)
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

func (room *fakeRoom) RoomAdmin(_ context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	room.adminCalls = append(room.adminCalls, call)
	if room.admin != nil {
		return room.admin(call)
	}
	return connectorchat.RoomAdminResponse{Status: 201, Body: map[string]any{"id": "chn_new", "revision": json.Number("1")}}, nil
}

func TestWorkerConversationMCPBoundsAnOversizedRead(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}
	room.admin = func(call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
		switch {
		case call.Method == "GET" && call.Path == "/v1/services":
			service := map[string]any{
				"service_id": "svc_manager", "plugin_id": "teamup.session-manager", "availability": "ready",
				"operations": []any{map[string]any{"id": "worker.conversation", "version": json.Number("1")}},
			}
			return connectorchat.RoomAdminResponse{Status: 200, Body: map[string]any{"services": []any{service}}}, nil
		case call.Method == "POST":
			result := map[string]any{
				"binding_id": "bnd_test", "history": map[string]any{"available": true}, "next_cursor": "older",
				"entries": []any{map[string]any{
					"source": "native_only", "trigger": "self", "turns": []any{}, "at": "2026-10-18T00:00:00Z",
					"native": map[string]any{"key": "turn-big", "inputs": []any{}, "running": false, "items": []any{
						map[string]any{"id": "item-big", "kind": "assistant", "text": map[string]any{
							"text": strings.Repeat("<&>", 40000), "truncated": false, "bytes": 120000,
						}},
					}},
				}},
			}
			return connectorchat.RoomAdminResponse{Status: 201, Body: map[string]any{"command": map[string]any{
				"command_id": "cmd_read", "state": "succeeded", "result": result,
			}}}, nil
		default:
			return connectorchat.RoomAdminResponse{}, errors.New("unexpected admin call")
		}
	}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	connector.settings = func(context.Context) (settings.Settings, error) {
		policy := settings.Defaults()
		policy.MaxToolResultBytes = 65536
		return policy, nil
	}
	client := connectTestMCP(t, connector)
	attached, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"},
	})
	if err != nil || attached.IsError {
		t.Fatalf("attach failed: %v %+v", err, attached)
	}
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "worker_conversation", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"binding_id": "bnd_test", "limit": 1},
	})
	if err != nil || result.IsError || len(result.Content) != 1 {
		var detail any
		if result != nil && len(result.Content) > 0 {
			detail = result.Content[0]
		}
		t.Fatalf("worker_conversation failed: %v %+v detail=%+v", err, result, detail)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if len(text) >= 65536 || strings.Contains(text, strings.Repeat("<&>", 100)) ||
		!strings.Contains(text, `"too_large"`) || !strings.Contains(text, `"next_cursor":"older"`) {
		t.Fatalf("unbounded or unusable result (%d bytes): %s", len(text), text)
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
