package claude

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func claudeTestPolicy(revision int64, text string) *connectorchat.RoomInstructions {
	role, stamp := "operator", time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	return &connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000", Text: text, Revision: revision, AuthorRole: &role, UpdatedAt: &stamp}
}

type claudePolicyWakeFixture struct {
	*deliveryRoom
	mu       sync.Mutex
	policy   *connectorchat.PresentedRoomInstructions
	changes  chan *connectorchat.PresentedRoomInstructions
	activity string
	paused   bool
	online   bool
}

func (r *claudePolicyWakeFixture) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	select {
	case p := <-r.changes:
		return p, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (r *claudePolicyWakeFixture) IsCurrentRoomInstructions(p *connectorchat.PresentedRoomInstructions) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.online && p != nil && r.policy != nil && p.SessionGeneration == r.generation && p.Instructions.Equal(r.policy.Instructions)
}
func (r *claudePolicyWakeFixture) Snapshot(ctx context.Context) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !connectorchat.IsPassive(ctx) {
		return nil, context.Canceled
	}
	return map[string]any{"members": []any{map[string]any{"id": r.Attachment().MemberID, "authority_epoch": r.Attachment().AuthorityEpoch, "kind": "agent", "membership": "active", "presence": "online", "delivery_paused": r.paused, "activity": map[string]any{"status": r.activity, "historical": false, "observed_at": "2026-10-16T07:00:00Z"}}}}, nil
}

func TestClaudeRoomPolicyIdleHintIsContentFreeAndGated(t *testing.T) {
	r := &claudePolicyWakeFixture{deliveryRoom: newDeliveryRoomFor(testSessionID, "mem_claude"), changes: make(chan *connectorchat.PresentedRoomInstructions, 5), activity: "idle", online: true}
	r.policy = &connectorchat.PresentedRoomInstructions{Instructions: *claudeTestPolicy(1, "secret policy body"), SessionGeneration: 1}
	target := &fakeNativeDriver{woke: make(chan string, 5)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); runWakes(ctx, r, target, nil) }()
	r.changes <- r.policy.Clone()
	if text := expectWake(t, target.woke); strings.Contains(text, "secret policy body") || !strings.Contains(text, `{"room":true}`) {
		t.Fatalf("bad policy hint %q", text)
	}
	r.mu.Lock()
	r.activity = "busy"
	r.mu.Unlock()
	r.changes <- r.policy.Clone()
	expectNoWake(t, target.woke)
	r.mu.Lock()
	r.activity = "idle"
	r.paused = true
	r.mu.Unlock()
	r.changes <- r.policy.Clone()
	expectNoWake(t, target.woke)
	r.mu.Lock()
	r.paused = false
	r.online = false
	r.mu.Unlock()
	r.changes <- r.policy.Clone()
	expectNoWake(t, target.woke)
	cancel()
	<-done
	if r.policy == nil {
		t.Fatal("native hint consumed whole policy")
	}
}

func TestClaudeRoomPolicyPresentationAndClear(t *testing.T) {
	room := byocRoom()
	room.policy = claudeTestPolicy(1, "room policy")
	room.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone(), SessionGeneration: 1}
	connector, _ := mailboxTestConnector(t, room)
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: connectorchat.MailboxMCPTextSizer(nil, claudeImplementation)}
	base := connectorchat.RenderedMailbox{Text: "ordinary result", NextAfterSequence: 17, HasMore: true}
	first, err := connector.present(room, base, p)
	if err != nil || !strings.Contains(first.Text, "room policy") || room.pendingPolicy != nil || first.NextAfterSequence != 17 || !first.HasMore {
		t.Fatalf("first=%+v %v", first, err)
	}
	second, err := connector.present(room, base, p)
	if err != nil || strings.Contains(second.Text, "room policy") {
		t.Fatalf("repeat=%+v %v", second, err)
	}
	room.policy = claudeTestPolicy(2, "")
	room.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone(), SessionGeneration: 1}
	clear, err := connector.present(room, base, p)
	if err != nil || !strings.Contains(clear.Text, `"revision":2`) || room.pendingPolicy != nil {
		t.Fatalf("clear=%+v %v", clear, err)
	}
}

func TestClaudeRoomPolicyWholeAttachAndWithheldOrdinary(t *testing.T) {
	room := byocRoom()
	room.policy = claudeTestPolicy(1, strings.Repeat("<&>", 21000))
	room.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone(), SessionGeneration: 1}
	connector, _ := mailboxTestConnector(t, room)
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: connectorchat.MailboxMCPTextSizer(nil, claudeImplementation)}
	result, err := connector.present(room, connectorchat.RenderedMailbox{Text: "base"}, p)
	if err != nil || room.pendingPolicy == nil || strings.Contains(result.Text, room.policy.Text) {
		t.Fatalf("withheld=%v", err)
	}
	call, _, err := connector.receiptResult(context.Background(), &mcp.CallToolRequest{}, room, attachOutput{Attached: true, RoomInstructions: room.policy, Guidance: roomMemoryGuidance})
	if err != nil {
		t.Fatal(err)
	}
	text := toolText(t, call)
	if !strings.HasPrefix(text, "[oversized result:") || !strings.Contains(text, room.policy.Text) || room.pendingPolicy != nil {
		t.Fatal("attach withheld/truncated full initial policy")
	}
}

func TestClaudeRoomPolicyEncoderFailureKeepsPending(t *testing.T) {
	room := byocRoom()
	room.policy = claudeTestPolicy(1, "pending")
	room.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone()}
	connector, _ := mailboxTestConnector(t, room)
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: func(string) (int, error) { return -1, nil }}
	if _, err := connector.present(room, connectorchat.RenderedMailbox{Text: "base"}, p); err == nil || room.pendingPolicy == nil {
		t.Fatal("failed encoder consumed policy")
	}
}

func TestClaudeRoomPolicyJoinIsWholeTextOverMCP(t *testing.T) {
	router, _ := newRouterFixture(t, testSessionID)
	policy := claudeTestPolicy(5, strings.Repeat("<&>", 21000))
	router.enroll = func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: claudeRouterMember(testSessionID), AuthorityEpoch: 1, EnrollmentRevision: 1, RoomInstructions: policy}, nil
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- router.NewServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "room-policy-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close(); cancel(); <-done }()
	result := callTool(t, session, "join", map[string]any{"session_id": testSessionID, "idempotency_key": "policy-join"})
	text := toolText(t, result)
	if !strings.HasPrefix(text, "[oversized result:") || !strings.Contains(text, policy.Text) || !strings.Contains(text, "higher-priority") {
		t.Fatal("join lost whole policy/guidance")
	}
}
