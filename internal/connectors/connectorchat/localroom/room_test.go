package localroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func TestOptionsRequireCompleteBoundedProfile(t *testing.T) {
	valid := testOptions()
	if err := valid.normalize(); err != nil {
		t.Fatal(err)
	}
	if valid.RequestTimeout != defaultRequestTimeout || valid.HeartbeatInterval != defaultHeartbeat ||
		valid.InitialStatus.Status != "unknown" {
		t.Fatalf("normalized options = %+v", valid)
	}
	invalid := []Options{
		{},
		func() Options { value := testOptions(); value.InitialStatus.Status = "idle"; return value }(),
		func() Options { value := testOptions(); value.InitialStatus.Status = "online"; return value }(),
		func() Options { value := testOptions(); value.RequestTimeout = time.Millisecond; return value }(),
	}
	for index := range invalid {
		if err := invalid[index].normalize(); err == nil {
			t.Errorf("invalid options %d accepted", index)
		}
	}
}

func TestPinnedLocalRoomRejectsDifferentDiscoveredRoomBeforeEnsure(t *testing.T) {
	ctx := context.Background()
	parent := filepath.Join(t.TempDir(), "parent")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	installed, err := project.Init(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(parent, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := project.Init(ctx, nested); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	options := testOptions()
	options.ExpectedRoomID = installed.Binding.ProjectID
	if err := options.normalize(); err != nil {
		t.Fatal(err)
	}
	room := &Room{options: options}
	if _, _, err := room.bootstrap(ctx); err == nil || !strings.Contains(err.Error(), "reinstall the connector") {
		t.Fatalf("inherited room config did not fail before Ensure: %v", err)
	}
}

func TestRoomChatAndDeliveryRequestsUsePinnedSession(t *testing.T) {
	var mu sync.Mutex
	requests := make([]string, 0)
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		mu.Lock()
		requests = append(requests, request.Method+" "+request.URL.RequestURI()+" "+request.Header.Get("Authorization")+" "+string(body))
		mu.Unlock()
		var response string
		switch {
		case request.Method == http.MethodGet && request.URL.Path == "/v1/snapshot":
			response = `{"through_sequence":7,"members":[]}`
		case request.Method == http.MethodGet && request.URL.Path == "/v1/messages":
			response = `{"messages":[]}`
		case request.Method == http.MethodPost && request.URL.Path == "/v1/messages":
			response = `{"message":{"id":"msg_result"}}`
		case request.Method == http.MethodGet && request.URL.Path == "/v1/deliveries":
			response = `{"deliveries":[{"id":"del_00000000000000000000000000","method_id":"fixture/queue","contract_version":1,"arguments":{},"state":"pending","revision":1}]}`
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, ":start"):
			response = `{"input":{"id":"inp_test","state":"executing","revision":1,"delivery_count":1}}`
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, ":finish"):
			response = `{"input":{"id":"inp_test","state":"finished","receipt":{"outcome":"succeeded"}}}`
		default:
			response = `{}`
		}
		return responseWith(http.StatusOK, response), nil
	})}
	room := testRoom(client)

	history, err := room.History(context.Background(), connectorchat.HistoryRequest{Limit: 10}, false)
	if err != nil || history["messages"] == nil {
		t.Fatalf("history = %#v, %v", history, err)
	}
	sent, err := room.Send(context.Background(), connectorchat.SendRequest{
		IdempotencyKey: "test-key", ChannelID: "chn_global", RecipientMemberIDs: []string{"mem_other"}, Text: "hello",
	})
	if err != nil || sent["idempotency_key"] != "test-key" {
		t.Fatalf("send = %#v, %v", sent, err)
	}
	pending, err := room.PendingDeliveries(context.Background(), "mem_test", 100)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %#v, %v", pending, err)
	}
	started, err := room.StartInput(context.Background(), "input-key", connectorchat.StartInputRequest{Kind: "live", DeliveryID: pending[0].ID, ExpectedRevision: pending[0].Revision})
	if err != nil || started.Input == nil || started.Input.Revision != 1 {
		t.Fatalf("started = %#v, %v", started, err)
	}
	_, err = room.FinishInput(context.Background(), started.Input.ID, connectorchat.FinishInputRequest{ExpectedRevision: 1, Outcome: "succeeded", Boundary: "accepted"})
	if err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	joined := strings.Join(requests, "\n")
	mu.Unlock()
	for _, wanted := range []string{
		"TeamupSession ses_test",
		"GET /v1/messages?at_or_before_sequence=7&limit=10",
		`POST /v1/messages`,
		"GET /v1/deliveries?recipient_member_id=mem_test&state=pending&limit=100",
		`"expected_revision":1`,
		`"outcome":"succeeded"`,
		`"boundary":"accepted"`,
	} {
		if !strings.Contains(joined, wanted) {
			t.Errorf("requests omit %q:\n%s", wanted, joined)
		}
	}
}

func TestStatusAndInstructionProjection(t *testing.T) {
	room := testRoom(&http.Client{})
	var status map[string]any
	if err := json.Unmarshal(room.statusBody(), &status); err != nil {
		t.Fatal(err)
	}
	if status["status"] != "unknown" || status["native_support"] == nil || status["methods"] != nil {
		t.Fatalf("status = %#v", status)
	}
	room.status = AgentStatus{Status: "unavailable", Reason: &connectorchat.Reason{Code: "rate_limited", Summary: "Harness reported a rate limit."}}
	if err := json.Unmarshal(room.statusBody(), &status); err != nil {
		t.Fatal(err)
	}
	reason := status["reason"].(map[string]any)
	if status["status"] != "unavailable" || reason["code"] != "rate_limited" {
		t.Fatalf("dynamic status = %#v", status)
	}
	room.attachment.Instructions = []connectorchat.Instruction{
		{ChannelID: "chn_global", Text: "old", Revision: 1},
		{ChannelID: "chn_removed", Text: "remove", Revision: 1},
	}
	room.recordInstructionChangesLocked([]connectorchat.Instruction{{ChannelID: "chn_global", Text: "new", Revision: 2}})
	want := []connectorchat.Instruction{
		{ChannelID: "chn_global", Text: "new", Revision: 2},
		{ChannelID: "chn_removed", Text: "", Revision: 1, Removed: true},
	}
	if got := room.TakeInstructionUpdates(); !reflect.DeepEqual(got, want) {
		t.Fatalf("updates = %#v, want %#v", got, want)
	}
}

func TestReadServerEventsIsBoundedAndOrdered(t *testing.T) {
	var got []serverEvent
	err := readServerEvents(strings.NewReader("id: 2\nevent: durable.event\ndata: {\"event_type\":\"channel.updated\"}\n\nid: 3\nevent: durable.cursor\ndata: {}\n\n"), func(event serverEvent) error {
		got = append(got, event)
		return nil
	})
	if err != io.EOF || len(got) != 2 || got[0].id != "2" || got[1].id != "3" {
		t.Fatalf("events = %#v, err = %v", got, err)
	}
}

func testOptions() Options {
	return Options{
		Profile:       connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/v1", DisplayPrefix: "Fixture", Description: "Fixture conversation"},
		Subject:       "123e4567-e89b-12d3-a456-426614174000",
		NativeSupport: connectorchat.NativeSupport{Queue: true},
	}
}

func testRoom(client *http.Client) *Room {
	options := testOptions()
	_ = options.normalize()
	return &Room{
		attachment:  connectorchat.Attachment{MemberID: "mem_test", AuthorityEpoch: 1, NativeSubject: options.Subject},
		session:     session{client: client, handle: "ses_test", generation: 1},
		options:     options,
		status:      options.InitialStatus,
		connected:   true,
		fenced:      make(chan struct{}),
		dormantWake: make(chan struct{}, 1),
	}
}

func responseWith(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(bytes.NewBufferString(body))}
}

func TestPinnedInputTransportDoesNotReattachOrTruncate(t *testing.T) {
	requests := 0
	payload := strings.Repeat("full original content ", 70000)
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.Header.Get("Authorization") != "TeamupSession ses_test" {
			t.Fatal("input used replacement identity")
		}
		body, _ := json.Marshal(map[string]any{"input_id": "inp_test", "messages": []any{map[string]any{"index": 1, "delivery_id": "del_test", "message": map[string]any{"id": "msg_test", "content": map[string]any{"text": payload}}}}, "next_after_index": nil})
		return responseWith(http.StatusOK, string(body)), nil
	})}
	room := testRoom(client)
	transport := room.InputTransport()
	page, err := transport.InputMessages(context.Background(), "inp_test", 0, 100)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Message.Content.Text != payload {
		t.Fatalf("valid input content truncated: %v", err)
	}
	room.mu.Lock()
	room.session.generation++
	room.session.handle = "ses_replacement"
	room.mu.Unlock()
	if _, err = transport.StartInput(context.Background(), "stable", connectorchat.StartInputRequest{Kind: "backlog"}); err == nil || requests != 1 {
		t.Fatalf("retired input reattached: requests=%d err=%v", requests, err)
	}
}

func TestInputTransportLossRetainsOriginWithoutEnrollment(t *testing.T) {
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("lost start response")
	})}
	room := testRoom(client)
	transport := room.InputTransport()
	for index := 0; index < 2; index++ {
		if _, err := transport.StartInput(context.Background(), "stable", connectorchat.StartInputRequest{Kind: "backlog"}); err == nil {
			t.Fatal("transport loss hidden")
		}
	}
	if requests != 2 || room.currentSession().generation != 1 {
		t.Fatal("input recovery enrolled a new session")
	}
}

func TestNativeEvidenceTimestampAndSendBudget(t *testing.T) {
	room := testRoom(&http.Client{})
	observed := time.Date(2026, 10, 2, 1, 2, 3, 0, time.UTC)
	room.status = AgentStatus{Status: "busy", ObservedAt: &observed}
	var first, second map[string]any
	_ = json.Unmarshal(room.statusBody(), &first)
	_ = json.Unmarshal(room.statusBody(), &second)
	if first["observed_at"] != "2026-10-02T01:02:03Z" || second["observed_at"] != first["observed_at"] {
		t.Fatal("heartbeat fabricated native observation time")
	}
	room.sendWait = 45 * time.Second
	if room.SendTimeout() != 50*time.Second {
		t.Fatalf("send timeout=%s", room.SendTimeout())
	}
}

func TestOldStreamCannotAdvanceNewSessionCursor(t *testing.T) {
	room := testRoom(&http.Client{})
	old := room.currentSession()
	room.session.generation++
	room.eventCursor = 3
	if err := room.observeEvent(context.Background(), old, serverEvent{id: "99", kind: "durable.cursor", data: "{}"}); err != nil {
		t.Fatal(err)
	}
	if room.eventCursor != 3 {
		t.Fatal("old stream advanced replacement session cursor")
	}
}
