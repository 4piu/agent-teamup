package localroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
)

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

func TestInvalidDormantSettingUsesCompiledDefaultAndWarns(t *testing.T) {
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(selected.Root, ".teamup", "config")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "settings.json")
	if err := os.WriteFile(path, []byte(`{"format_version":2,"on_demand":true,"dormant_probe_interval_ms":"bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = write
	interval := dormantProbeInterval(selected.Root)
	os.Stderr = oldStderr
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	warning, err := io.ReadAll(read)
	_ = read.Close()
	if err != nil {
		t.Fatal(err)
	}
	if interval != defaultDormantProbeInterval || strings.TrimSpace(string(warning)) != invalidDormantSettingsWarning {
		t.Fatalf("interval=%s warning=%q", interval, warning)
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

func TestRoomChatAndMailboxRequestsUsePinnedSession(t *testing.T) {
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
			response = `{"room_instructions":` + roomPolicyFixtureJSON + `,"through_sequence":7,"members":[]}`
		case request.Method == http.MethodGet && request.URL.Path == "/v1/messages":
			response = `{"messages":[]}`
		case request.Method == http.MethodPost && request.URL.Path == "/v1/messages":
			response = `{"message":{"id":"msg_result"}}`
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/inbox:acknowledge"):
			response = `{"items":[{"id":"msg_00000000000000000000000004","state":"acknowledged"}]}`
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
	acknowledged, err := room.AcknowledgeEntries(context.Background(), []string{"msg_00000000000000000000000004"})
	if err != nil || len(acknowledged.Items) != 1 || acknowledged.Items[0].State != "acknowledged" {
		t.Fatalf("acknowledge = %#v, %v", acknowledged, err)
	}

	mu.Lock()
	joined := strings.Join(requests, "\n")
	mu.Unlock()
	for _, wanted := range []string{
		"TeamupSession ses_test",
		"GET /v1/messages?at_or_before_sequence=7&limit=10",
		`POST /v1/messages`,
		`POST /v1/members/mem_test/inbox:acknowledge`,
		`"ids":["msg_00000000000000000000000004"]`,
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

func TestNewServiceEventsAdvanceLocalCursorWithoutRefresh(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected polling request")
	})}
	room := testRoom(client)
	for sequence, eventType := range []string{"service.resource.updated", "service.resources.reset", "service.runtime.updated"} {
		id := strconv.Itoa(sequence + 1)
		data := fmt.Sprintf(`{"event_type":%q}`, eventType)
		if err := room.observeEvent(context.Background(), room.currentSession(), serverEvent{id: id, kind: "durable.event", data: data}); err != nil {
			t.Fatalf("%s: %v", eventType, err)
		}
	}
	if calls != 0 || room.eventCursor != 3 {
		t.Fatalf("polls=%d cursor=%d", calls, room.eventCursor)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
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
	snapshot, _ := settings.NewSnapshot(settings.Defaults())
	return &Room{
		connectionState:  connectionConnected,
		attachment:       connectorchat.Attachment{MemberID: "mem_test", AuthorityEpoch: 1, NativeSubject: options.Subject},
		session:          session{client: client, handle: "ses_test", generation: 1, settings: snapshot},
		options:          options,
		status:           options.InitialStatus,
		connected:        true,
		eventsConnected:  true,
		eventsGeneration: 1,
		fenced:           make(chan struct{}),
		connectionSignal: make(chan connectionSignal, 1),
	}
}

func responseWith(status int, body string) *http.Response {
	if status == http.StatusCreated && strings.Contains(body, `"session_handle"`) && !strings.Contains(body, `"settings"`) {
		var document map[string]any
		if json.Unmarshal([]byte(body), &document) == nil {
			snapshot, _ := settings.NewSnapshot(settings.Defaults())
			document["settings"] = snapshot
			encoded, _ := json.Marshal(document)
			body = string(encoded)
		}
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(bytes.NewBufferString(body))}
}

// InputTransport tests retired with native delivery inputs. Whole message
// reads and stale wake generations are pinned by the mailbox transport tests.

func TestNativeEvidenceTimestampIsNotRefreshedByHeartbeat(t *testing.T) {
	room := testRoom(&http.Client{})
	observed := time.Date(2026, 10, 2, 1, 2, 3, 0, time.UTC)
	room.status = AgentStatus{Status: "busy", ObservedAt: &observed}
	var first, second map[string]any
	_ = json.Unmarshal(room.statusBody(), &first)
	_ = json.Unmarshal(room.statusBody(), &second)
	if first["observed_at"] != "2026-10-02T01:02:03Z" || second["observed_at"] != first["observed_at"] {
		t.Fatal("heartbeat fabricated native observation time")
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

// waiting needs a reason and a real observation time, like a dated
// unavailable state.
func TestWaitingStatusValidation(t *testing.T) {
	observed := time.Date(2026, 10, 11, 18, 0, 0, 0, time.UTC)
	reason := &connectorchat.Reason{Code: "permission_required", Summary: "Waiting for approval."}
	if err := (AgentStatus{Status: "waiting", Reason: reason, ObservedAt: &observed}).validate(); err != nil {
		t.Fatalf("valid waiting refused: %v", err)
	}
	zero := time.Time{}
	for name, status := range map[string]AgentStatus{
		"no reason": {Status: "waiting", ObservedAt: &observed},
		"no time":   {Status: "waiting", Reason: reason},
		"zero time": {Status: "waiting", Reason: reason, ObservedAt: &zero},
	} {
		if status.validate() == nil {
			t.Errorf("%s: waiting accepted", name)
		}
	}
}

// Status PUTs never overlap, and a queued PUT carries the newest status, so a
// heartbeat body built earlier cannot arrive after a newer update.
func TestStatusPublicationsAreSerialized(t *testing.T) {
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	var bodies []string
	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		bodies = append(bodies, string(body))
		mu.Unlock()
		entered <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
		return responseWith(http.StatusOK, `{}`), nil
	})}
	room := testRoom(client)
	first := time.Date(2026, 10, 11, 18, 0, 0, 0, time.UTC)
	second := first.Add(time.Second)
	done := make(chan error, 2)
	go func() {
		done <- room.UpdateStatus(context.Background(), AgentStatus{Status: "busy", ObservedAt: &first})
	}()
	<-entered
	go func() {
		done <- room.UpdateStatus(context.Background(), AgentStatus{Status: "idle", ObservedAt: &second})
	}()
	// The second update waits for the first PUT instead of overlapping it.
	select {
	case <-entered:
		t.Fatal("two status PUTs were in flight at once")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if maxInFlight != 1 || len(bodies) != 2 || !strings.Contains(bodies[1], `"idle"`) {
		t.Fatalf("max in flight=%d bodies=%v", maxInFlight, bodies)
	}
}
