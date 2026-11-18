package localroom

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/httpapi"
	sessioncore "github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise the shared client against the actual mailbox repository and HTTP
// handler, on a test-owned Unix endpoint and through the public constructor.
// No native harness, model, real room or production discovery override is used.
func mailboxCoreClient(t *testing.T) (*Room, *chat.Repository, *atomic.Bool) {
	t.Helper()
	room, repository, ready, _ := mailboxCoreRooms(t)
	return room, repository, ready
}

// mailboxCoreRooms is mailboxCoreClient plus join, which enrolls and opens
// one more agent conversation on the same core.
func mailboxCoreRooms(t *testing.T) (*Room, *chat.Repository, *atomic.Bool, func(subject string) *Room) {
	t.Helper()
	return mailboxCoreRoomsObserved(t, nil)
}

func mailboxCoreRoomsObserved(t *testing.T, observe func(*http.Request)) (*Room, *chat.Repository, *atomic.Bool, func(string) *Room) {
	t.Helper()
	ctx := context.Background()
	mux := http.NewServeMux()
	endpoint := roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if observe != nil {
			observe(r)
		}
		mux.ServeHTTP(w, r)
	}))
	store, err := storage.Open(endpoint.ProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sessions, err := sessioncore.NewManager("mailbox-client-core-test", sessioncore.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repository, err := chat.New(ctx, store, sessions, chat.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.BootstrapProject(ctx, "Owner", ""); err != nil {
		t.Fatal(err)
	}
	var ready atomic.Bool
	ready.Store(true)
	api, err := httpapi.New(httpapi.Config{
		Repository: repository, Ready: ready.Load,
		AgentBootstrap: httpapi.AgentBootstrapPolicyFunc(func(context.Context, httpapi.AgentBootstrapRequest) error { return nil }),
	})
	if err != nil {
		t.Fatal(err)
	}
	api.Register(mux)
	join := func(subject string) *Room {
		t.Helper()
		options := testOptions()
		options.Subject = subject
		options.HeartbeatInterval = maximumHeartbeat
		options.ProjectRoot, options.ExpectedRoomID = endpoint.ProjectRoot, endpoint.ProjectID
		// The test-owned endpoint is already running; discovery must only
		// Probe, not look for or launch an installed project executable.
		if _, err := Enroll(connectorchat.Passive(ctx), options, "mailbox-client-join"); err != nil {
			t.Fatal(err)
		}
		room, err := NewWithSetup(ctx, connectorchat.Passive(ctx), options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = room.Close(context.Background()) })
		return room
	}
	return join(testOptions().Subject), repository, &ready, join
}

func TestMailboxClientAgainstCoreAcknowledgesIDsAndFinalizesDuringDrain(t *testing.T) {
	ctx := context.Background()
	room, repository, ready := mailboxCoreClient(t)
	channels, err := repository.ListChannels(ctx, chat.EventViewer{})
	if err != nil || len(channels) != 1 {
		t.Fatalf("channels = %+v, %v", channels, err)
	}
	send := func(key, priority string) string {
		t.Helper()
		result, err := room.Send(ctx, connectorchat.SendRequest{
			IdempotencyKey: key, ChannelID: channels[0].ID,
			RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: key + strings.Repeat(" content", 80), Priority: priority,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result["message"].(map[string]any)["id"].(string)
	}
	normal := send("normal-unread", "normal")
	priority := send("priority-unread", "urgent")
	snapshot, err := room.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, settings.Defaults(), func(text string) (int, error) {
		frame, err := json.Marshal(map[string]string{"text": text})
		return len(frame), err
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshotResult, err := connectorchat.ExecuteMailboxSnapshotTool(ctx, room, []byte(`{}`), presentation)
	if err != nil || snapshotResult.HasMore || snapshotResult.Oversized {
		t.Fatalf("model-facing snapshot = %+v, %v", snapshotResult, err)
	}
	var snapshotProjection struct {
		Members  []map[string]any `json:"members"`
		Channels []map[string]any `json:"channels"`
	}
	if err := json.Unmarshal([]byte(snapshotResult.Text), &snapshotProjection); err != nil || len(snapshotProjection.Members) != 2 || len(snapshotProjection.Channels) != 1 {
		t.Fatalf("snapshot projection = %s, %v", snapshotResult.Text, err)
	}
	if cohort, ok := snapshotProjection.Channels[0]["cohort_member_ids"].([]any); !ok || len(cohort) == 0 {
		t.Fatalf("model-facing snapshot lost cohort addressing: %s", snapshotResult.Text)
	}
	operator, err := repository.IssueOperatorSession(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	instruction, err := repository.UpdateInstruction(ctx, chat.ActorFromSession(operator.Session), channels[0].ID, 0, "Read the whole instruction, including <>& and quotes: \"done\".")
	if err != nil {
		t.Fatal(err)
	}
	if err := room.RefreshContext(ctx); err != nil {
		t.Fatal(err)
	}
	instructionResult, err := connectorchat.ExecuteMailboxInstructionsTool(ctx, room, []byte(`{"channel_id":"`+channels[0].ID+`","revision":1}`), presentation)
	if err != nil || len(instructionResult.PresentedInstructions) != 1 || instructionResult.PresentedInstructions[0].Text != instruction.Text {
		t.Fatalf("instruction projection = %+v %v", instructionResult, err)
	}
	if len(room.PendingInstructionUpdates()) != 1 {
		t.Fatal("instruction helper consumed before presentation")
	}
	// A new event between body rendering and result completion must survive.
	newer, err := repository.UpdateInstruction(ctx, chat.ActorFromSession(operator.Session), channels[0].ID, 1, "A newer instruction arrived during presentation.")
	if err != nil {
		t.Fatal(err)
	}
	if err := room.RefreshContext(ctx); err != nil {
		t.Fatal(err)
	}
	if room.ConsumePresentedInstructions(instructionResult.PresentedInstructions) != 0 {
		t.Fatal("old result consumed a newer instruction")
	}
	instructionResult, err = connectorchat.ExecuteMailboxInstructionsTool(ctx, room, []byte(`{"channel_id":"`+channels[0].ID+`","revision":1}`), presentation)
	if err != nil || len(instructionResult.PresentedInstructions) != 1 || instructionResult.PresentedInstructions[0].Revision != newer.Revision || !strings.Contains(instructionResult.Text, `"state":"changed"`) {
		t.Fatalf("changed instruction = %+v %v", instructionResult, err)
	}
	if room.ConsumePresentedInstructions(instructionResult.PresentedInstructions) != 1 {
		t.Fatal("successful current presentation did not consume its update")
	}
	rendered, err := connectorchat.ExecuteMailboxEntryTool(ctx, room, "inbox", []byte(`{}`), presentation)
	if err != nil || !strings.Contains(rendered.Text, normal) || !strings.Contains(rendered.Text, priority) {
		t.Fatalf("model-facing mailbox = %+v, %v", rendered, err)
	}
	// Default history reads the newest window, presented ascending. When the
	// byte budget retains only its newest message, the continuation must still
	// reach the older unpresented one. Neither read acknowledges either entry.
	historyQuery := connectorchat.HistoryRequest{Limit: 2}
	historyDocument, err := room.History(ctx, historyQuery, false)
	if err != nil {
		t.Fatal(err)
	}
	historyMessages := historyDocument["messages"].([]any)
	if len(historyMessages) != 2 {
		t.Fatalf("history messages = %+v", historyMessages)
	}
	oneHistory, err := connectorchat.RenderHistoryPage(connectorchat.HistoryPage{
		Messages: []map[string]any{historyMessages[1].(map[string]any)}, HasMore: true,
	}, historyQuery, presentation)
	if err != nil {
		t.Fatal(err)
	}
	historyPresentation := presentation
	historyPresentation.MaxBytes = oneHistory.EncodedBytes
	historyResult, err := connectorchat.ExecuteMailboxHistoryTool(ctx, room, []byte(`{"limit":2}`), historyPresentation)
	if err != nil || len(historyResult.PresentedIDs) != 1 || historyResult.PresentedIDs[0] != priority || historyResult.HistoryContinuation == nil || !historyResult.HasMore {
		t.Fatalf("bounded history = %+v, %v", historyResult, err)
	}
	continuation, _ := json.Marshal(historyResult.HistoryContinuation)
	olderHistory, err := connectorchat.ExecuteMailboxHistoryTool(ctx, room, continuation, presentation)
	if err != nil || len(olderHistory.PresentedIDs) != 1 || olderHistory.PresentedIDs[0] != normal || olderHistory.HasMore {
		t.Fatalf("history skipped its withheld message: %+v, %v", olderHistory, err)
	}
	unchanged, err := room.Mailbox(ctx, connectorchat.MailboxRequest{})
	if err != nil || unchanged.UnseenTotal != 2 || unchanged.UnseenUrgent != 1 {
		t.Fatalf("history changed read state: %+v, %v", unchanged, err)
	}
	first, err := room.Mailbox(ctx, connectorchat.MailboxRequest{Limit: 1})
	if err != nil || len(first.Messages) != 1 || first.Messages[0]["id"] != normal || !first.HasMore || first.UnseenTotal != 2 || first.UnseenUrgent != 1 {
		t.Fatalf("first mailbox page = %+v, %v", first, err)
	}
	second, err := room.Mailbox(ctx, connectorchat.MailboxRequest{Limit: 1, AfterSequence: first.NextAfterSequence})
	if err != nil || len(second.Messages) != 1 || second.Messages[0]["id"] != priority || second.HasMore {
		t.Fatalf("second mailbox page = %+v, %v", second, err)
	}
	ack, err := room.MarkSeen(ctx, []string{priority, priority})
	if err != nil || len(ack.Items) != 1 || ack.Items[0].State != "seen" || ack.Items[0].SeenAt == nil {
		t.Fatalf("priority acknowledgment = %+v, %v", ack, err)
	}
	replay, err := room.MarkSeen(ctx, []string{priority})
	if err != nil || len(replay.Items) != 1 || replay.Items[0].SeenAt == nil || !replay.Items[0].SeenAt.Equal(*ack.Items[0].SeenAt) {
		t.Fatalf("ack replay changed its committed time: %+v, %v", replay, err)
	}
	summary, err := room.Mailbox(ctx, connectorchat.MailboxRequest{})
	if err != nil || summary.UnseenTotal != 1 || summary.UnseenUrgent != 0 {
		t.Fatalf("ack skipped the older unread normal entry: %+v, %v", summary, err)
	}
	message, err := room.Message(ctx, priority)
	if err != nil {
		t.Fatal(err)
	}
	states := message["read_state"].([]any)
	if len(states) != 1 || states[0].(map[string]any)["seen_at"] == nil {
		t.Fatalf("full message read state = %+v", states)
	}
	if !repository.BeginDrain() {
		t.Fatal("could not begin test-owned drain")
	}
	ready.Store(false)
	ack, err = room.MarkSeen(ctx, []string{normal})
	if err != nil || len(ack.Items) != 1 || ack.Items[0].ID != normal || ack.Items[0].State != "seen" {
		t.Fatalf("passive Seen while draining = %#v, %v", ack, err)
	}
}

func TestNewSendReceiptFitsMCPNearEncodedLimit(t *testing.T) {
	ctx := context.Background()
	room, repository, _ := mailboxCoreClient(t)
	channels, err := repository.ListChannels(ctx, chat.EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: "2026-07-28"}}}
	policy := settings.Defaults()
	p := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, mcp.Implementation{Name: "teamup-copilot-managed", Version: "1"})}
	// This HTML-heavy body was well below the old text-plus-reserve check.
	// The actual receipt is near 64 KiB after the SDK escapes its text string.
	send := connectorchat.SendRequest{IdempotencyKey: "html-near-limit", ChannelID: channels[0].ID, RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: strings.Repeat("<&>", 3500)}
	value, err := room.Send(ctx, send)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := connectorchat.RenderMailboxReceipt(value, p)
	if err != nil || rendered.Oversized || rendered.EncodedBytes < int(policy.MaxToolResultBytes)-4096 {
		t.Fatalf("near-limit actual receipt bytes=%d oversized=%t err=%v", rendered.EncodedBytes, rendered.Oversized, err)
	}
	send.IdempotencyKey = "html-over-limit"
	send.Text = strings.Repeat("<&>", 4000)
	if _, err := room.Send(ctx, send); err == nil || !strings.Contains(err.Error(), "max_tool_result_bytes") {
		t.Fatalf("encoded overflow = %v", err)
	}
	page, err := room.Mailbox(ctx, connectorchat.MailboxRequest{})
	if err != nil || len(page.Messages) != 1 {
		t.Fatalf("refusal created mail: %+v %v", page, err)
	}
}
