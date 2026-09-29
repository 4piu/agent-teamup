package localroom

import (
	"bytes"
	"context"
	"encoding/json"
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
		valid.AvailabilityState != "available" || valid.WorkState != "unknown" {
		t.Fatalf("normalized options = %+v", valid)
	}
	invalid := []Options{
		{},
		func() Options { value := testOptions(); value.Methods[0].MethodID = ""; return value }(),
		func() Options { value := testOptions(); value.AvailabilityState = "online"; return value }(),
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
			response = `{"disposition":"execute","delivery":{"id":"del_00000000000000000000000000","method_id":"fixture/queue","contract_version":1,"arguments":{},"state":"executing","revision":2},"message":{"id":"msg_test","sender_member_id":"mem_sender","channel_id":"chn_global","importance":"normal","recipient_member_ids":["mem_test"],"content":{"format":"text/plain","text":"work"}}}`
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, ":finish"):
			return responseWith(http.StatusNoContent, ""), nil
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
	started, err := room.StartDelivery(context.Background(), pending[0].ID, pending[0].Revision)
	if err != nil || started.Disposition != "execute" || started.Delivery.Revision != 2 {
		t.Fatalf("started = %#v, %v", started, err)
	}
	err = room.FinishDelivery(context.Background(), started.Delivery, connectorchat.DeliveryOutcome{
		State: "succeeded", Code: "accepted", Summary: "accepted", Result: map[string]any{"receipt": "one"},
	})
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
		`"result":{"receipt":"one"}`,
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
	methods, ok := status["methods"].([]any)
	if !ok || len(methods) != 1 || status["work_state"] != "unknown" {
		t.Fatalf("status = %#v", status)
	}
	room.status = AgentStatus{AvailabilityState: "unavailable", ReasonCode: "rate_limited", Summary: "Harness reported a rate limit.", WorkState: "idle"}
	if err := json.Unmarshal(room.statusBody(), &status); err != nil {
		t.Fatal(err)
	}
	availability := status["availability"].(map[string]any)
	if status["work_state"] != "idle" || availability["state"] != "unavailable" || availability["reason_code"] != "rate_limited" {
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
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/v1", DisplayPrefix: "Fixture", Description: "Fixture conversation"},
		Subject: "123e4567-e89b-12d3-a456-426614174000",
		Methods: []MethodAdvertisement{{MethodID: "fixture/queue", ContractVersion: 1, DisplayLabel: "Queue", MaximumArgumentsBytes: 2,
			ArgumentsSchema: map[string]any{"type": "object"}, ResultSchema: map[string]any{"type": "object"}, SuccessBoundary: "fixture accepted"}},
	}
}

func testRoom(client *http.Client) *Room {
	options := testOptions()
	_ = options.normalize()
	return &Room{
		attachment: connectorchat.Attachment{MemberID: "mem_test", NativeSubject: options.Subject},
		session:    session{client: client, handle: "ses_test", generation: 1},
		options:    options,
		status:     AgentStatus{AvailabilityState: options.AvailabilityState, WorkState: options.WorkState},
		connected:  true,
	}
}

func responseWith(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(bytes.NewBufferString(body))}
}
