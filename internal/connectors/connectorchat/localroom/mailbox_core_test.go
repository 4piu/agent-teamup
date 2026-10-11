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
)

// Exercise the shared client against the actual mailbox repository and HTTP
// handler, on a test-owned Unix endpoint and through the public constructor.
// No native harness, model, real room or production discovery override is used.
func TestMailboxClientAgainstCoreAcknowledgesIDsAndFinalizesDuringDrain(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	endpoint := roomtest.NewServer(t, mux)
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
	options := testOptions()
	options.ProjectRoot, options.ExpectedRoomID = endpoint.ProjectRoot, endpoint.ProjectID
	// The test-owned endpoint is already running; discovery must only Probe,
	// not look for or launch an installed project executable.
	if _, err := Enroll(connectorchat.Passive(ctx), options, "mailbox-client-join"); err != nil {
		t.Fatal(err)
	}
	room, err := NewWithSetup(ctx, connectorchat.Passive(ctx), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	channels, err := repository.ListChannels(ctx)
	if err != nil || len(channels) != 1 {
		t.Fatalf("channels = %+v, %v", channels, err)
	}
	send := func(key, priority string) string {
		t.Helper()
		result, err := room.Send(ctx, connectorchat.SendRequest{
			IdempotencyKey: key, ChannelID: channels[0].ID,
			RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: key, Priority: priority,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result["message"].(map[string]any)["id"].(string)
	}
	normal := send("normal-unread", "normal")
	priority := send("priority-unread", "priority")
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
	rendered, err := connectorchat.ExecuteMailboxEntryTool(ctx, room, "inbox", []byte(`{}`), presentation)
	if err != nil || !strings.Contains(rendered.Text, normal) || !strings.Contains(rendered.Text, priority) {
		t.Fatalf("model-facing mailbox = %+v, %v", rendered, err)
	}
	first, err := room.Mailbox(ctx, connectorchat.MailboxRequest{Limit: 1})
	if err != nil || len(first.Messages) != 1 || first.Messages[0]["id"] != normal || !first.HasMore || first.UnreadTotal != 2 || first.UnreadPriority != 1 {
		t.Fatalf("first mailbox page = %+v, %v", first, err)
	}
	second, err := room.Mailbox(ctx, connectorchat.MailboxRequest{Limit: 1, AfterSequence: first.NextAfterSequence})
	if err != nil || len(second.Messages) != 1 || second.Messages[0]["id"] != priority || second.HasMore {
		t.Fatalf("second mailbox page = %+v, %v", second, err)
	}
	ack, err := room.AcknowledgeEntries(ctx, []string{priority, priority})
	if err != nil || len(ack.Items) != 1 || ack.Items[0].State != "acknowledged" || ack.Items[0].AcknowledgedAt == nil {
		t.Fatalf("priority acknowledgment = %+v, %v", ack, err)
	}
	replay, err := room.AcknowledgeEntries(ctx, []string{priority})
	if err != nil || len(replay.Items) != 1 || replay.Items[0].AcknowledgedAt == nil || !replay.Items[0].AcknowledgedAt.Equal(*ack.Items[0].AcknowledgedAt) {
		t.Fatalf("ack replay changed its committed time: %+v, %v", replay, err)
	}
	summary, err := room.MailboxSummary(ctx)
	if err != nil || summary.UnreadTotal != 1 || summary.UnreadPriority != 0 {
		t.Fatalf("ack skipped the older unread normal entry: %+v, %v", summary, err)
	}
	message, err := room.Message(ctx, priority)
	if err != nil {
		t.Fatal(err)
	}
	states := message["read_state"].([]any)
	if len(states) != 1 || states[0].(map[string]any)["state"] != "acknowledged" {
		t.Fatalf("full message read state = %+v", states)
	}
	if !repository.BeginDrain() {
		t.Fatal("could not begin test-owned drain")
	}
	ready.Store(false)
	raw, _ := json.Marshal(connectorchat.AcknowledgeEntriesInput{IDs: []string{normal}})
	rendered, err = connectorchat.ExecuteMailboxEntryTool(ctx, room, "acknowledge", raw, presentation)
	if err != nil {
		t.Fatalf("passive tool ack refused while not ready and draining: %v", err)
	}
	if err := json.Unmarshal([]byte(rendered.Text), &ack); err != nil || len(ack.Items) != 1 || ack.Items[0].ID != normal || ack.Items[0].State != "acknowledged" {
		t.Fatalf("passive tool ack receipt = %s, %v", rendered.Text, err)
	}
}
