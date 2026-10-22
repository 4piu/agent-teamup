package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testMember  = "mem_00000000000000000000000001"
	testSession = "ses_00000000000000000000000001"
)

func testSubject(t *testing.T, client *publicClient, output io.Writer) *fixtureSubject {
	t.Helper()
	ledger, err := openEffectLedger(filepath.Join(t.TempDir(), "effects"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	subject := &fixtureSubject{name: "fixture", handle: "fixture-private", memberID: testMember, sessionID: testSession,
		client: client, ledger: ledger, output: &controlWriter{writer: output}, ctx: ctx, cancel: cancel,
		gates: map[string]*pausedGate{}, available: true, activeTurn: true, status: "idle"}
	if client != nil {
		subject.stream = &http.Client{Transport: client.http.Transport}
	}
	return subject
}

func TestSendMessageForwardsUnknownPriorityOnce(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body struct {
			Priority string `json:"priority"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests <- body.Priority
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte(`{"message":{"id":"msg_x"}}`))
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	subject := testSubject(t, newPublicClient(runtimeDiscovery{ProjectID: "prj_x", SocketPath: socket}), io.Discard)
	if _, err := subject.sendMessage(controlCommand{RequestID: "r-priority", ChannelID: "chn_x", RecipientMemberID: "mem_x", Text: "hello", Priority: "priority"}); err != nil {
		t.Fatal(err)
	}
	if got := <-requests; got != "priority" {
		t.Fatalf("server received priority %q", got)
	}
	select {
	case duplicate := <-requests:
		t.Fatalf("server received duplicate request with priority %q", duplicate)
	case <-time.After(50 * time.Millisecond):
	}
}

func wakeJSON(kind, reason, session string, total, priority int64, priorityIDs ...string) []byte {
	if priorityIDs == nil {
		priorityIDs = []string{}
	}
	data, _ := json.Marshal(map[string]any{"wake_id": "wke_00000000000000000000000000", "type": "mailbox.wake", "member_id": testMember, "session_id": session,
		"kind": kind, "reason": reason, "unread_total": total, "unread_priority": priority, "unread_notices": 0,
		"senders":      []map[string]string{{"member_id": "mem_00000000000000000000000002", "label": "Owner"}},
		"priority_ids": priorityIDs, "more": false})
	return data
}

func TestWakeRoutesChooseNativeBoundary(t *testing.T) {
	for _, test := range []struct {
		name, mode, status, kind string
		support                  nativeSupport
		available, activeTurn    bool
		want                     string
	}{
		{"idle start", "", "idle", "normal", nativeSupport{Start: true, Queue: true}, true, true, "start"},
		{"busy start route queues", "", "busy", "normal", nativeSupport{Start: true, Queue: true}, true, true, "queue"},
		{"queue-only idle", "", "idle", "normal", nativeSupport{Queue: true}, true, true, "queue"},
		{"explicit queued_only overrides start", "queued_only", "idle", "normal", nativeSupport{Start: true}, true, true, "queue"},
		{"no support is pull-only", "", "idle", "priority", nativeSupport{}, true, true, ""},
		{"explicit pull_only", "pull_only", "busy", "priority", nativeSupport{Start: true, Steer: true}, true, true, ""},
		{"busy priority steers", "", "busy", "priority", nativeSupport{Start: true, Steer: true}, true, true, "steer"},
		{"busy normal never steers", "", "busy", "normal", nativeSupport{Start: true, Steer: true}, true, true, "queue"},
		{"idle priority starts", "", "idle", "priority", nativeSupport{Start: true, Steer: true}, true, true, "start"},
		{"no active turn cannot steer", "", "busy", "priority", nativeSupport{Queue: true, Steer: true}, true, false, "queue"},
		{"unavailable native submits nothing", "", "idle", "normal", nativeSupport{Start: true}, false, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			subject := &fixtureSubject{wakeMode: test.mode, status: test.status, support: test.support,
				available: test.available, activeTurn: test.activeTurn}
			if got := subject.wakeBoundary(test.kind); got != test.want {
				t.Fatalf("boundary=%q want %q", got, test.want)
			}
		})
	}
}

func TestEventStreamSubmitsContentFreeWakesForCurrentSessionOnly(t *testing.T) {
	served := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/events" || request.URL.Query().Get("after_sequence") != "0" ||
			request.Header.Get("Authorization") != "TeamupSession fixture-private" {
			t.Errorf("unexpected stream request %s", request.URL)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(writer, "event: live.snapshot\ndata: {}\n\n")
		fmt.Fprint(writer, "id: 5\nevent: durable.event\ndata: {}\n\n")
		fmt.Fprint(writer, "id: 6\nevent: durable.event\ndata: {\"event_type\":\"service.resource.updated\"}\n\n")
		fmt.Fprint(writer, "id: 7\nevent: durable.event\ndata: {\"event_type\":\"service.resources.reset\"}\n\n")
		fmt.Fprint(writer, "id: 8\nevent: durable.event\ndata: {\"event_type\":\"service.runtime.updated\"}\n\n")
		fmt.Fprintf(writer, "event: mailbox.wake\ndata: %s\n\n", wakeJSON("normal", "admission", "ses_00000000000000000000000009", 1, 0))
		fmt.Fprint(writer, "event: mailbox.wake\ndata: {\"type\":\"mailbox.wake\",\"secret\":1}\n\n")
		fmt.Fprintf(writer, "event: mailbox.wake\ndata: %s\n\n", wakeJSON("priority", "reset", testSession, 2, 1, "msg_00000000000000000000000003"))
		writer.(http.Flusher).Flush()
		close(served)
		<-request.Context().Done()
	}))
	defer server.Close()
	client := &publicClient{http: &http.Client{Transport: &rewriteFixtureTransport{base: http.DefaultTransport, url: server.URL}}}
	var output syncBuffer
	subject := testSubject(t, client, &output)
	subject.support, subject.published = nativeSupport{Start: true}, true
	subject.start()
	<-served
	<-subject.ready
	deadline := time.Now().Add(5 * time.Second)
	for len(subject.ledger.snapshot("fixture")) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	subject.cancel()
	<-subject.done
	records := subject.ledger.snapshot("fixture")
	if len(records) != 1 {
		t.Fatalf("records=%#v", records)
	}
	record := records[0]
	if record.Seq != 1 || record.SessionID != testSession || record.Kind != "priority" || record.Reason != "reset" ||
		record.Boundary != "start" || record.UnreadTotal != 2 || record.UnreadPriority != 1 ||
		len(record.PriorityIDs) != 1 || record.Summary != "Teamup: 2 unread (1 priority); read your inbox." {
		t.Fatalf("record=%#v", record)
	}
	subject.mu.Lock()
	cursor := subject.cursor
	subject.mu.Unlock()
	if cursor != 8 {
		t.Fatalf("durable cursor=%d", cursor)
	}
	if !strings.Contains(output.String(), `"event":"invalid_wake"`) {
		t.Fatalf("invalid frame was not reported: %s", output.String())
	}
}

func TestWakeGateInterruptedBeforeEffectRecordsNothing(t *testing.T) {
	var output syncBuffer
	subject := testSubject(t, nil, &output)
	subject.support = nativeSupport{Queue: true}
	if err := subject.pause("hold", "before_wake_effect"); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	frame, ok := parseWake(wakeJSON("normal", "admission", testSession, 1, 0))
	if !ok {
		t.Fatal("valid wake frame rejected")
	}
	go func() {
		subject.submitWake(frame)
		close(finished)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(output.String(), `"gate":"before_wake_effect","kind":"normal"`) {
		if time.Now().After(deadline) {
			t.Fatalf("gate not reached: %s", output.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	subject.cancel() // a crash while the native submission is held
	<-finished
	if records := subject.ledger.snapshot(""); len(records) != 0 {
		t.Fatalf("interrupted submission recorded an effect: %#v", records)
	}
}

func TestWakesWaitForFirstPublishCoalescedByKind(t *testing.T) {
	subject := testSubject(t, nil, io.Discard)
	for _, frame := range [][]byte{
		wakeJSON("normal", "reset", testSession, 1, 0),
		wakeJSON("priority", "admission", testSession, 2, 1, "msg_00000000000000000000000003"),
		wakeJSON("normal", "admission", testSession, 3, 1, "msg_00000000000000000000000003"),
		wakeJSON("normal", "admission", "ses_00000000000000000000000009", 9, 0),
	} {
		subject.handleWake(frame)
	}
	subject.mu.Lock()
	pending := append([]wakeFrame(nil), subject.pending...)
	subject.mu.Unlock()
	if len(pending) != 2 || pending[0].Kind != "normal" || pending[0].UnreadTotal != 3 || pending[1].Kind != "priority" {
		t.Fatalf("pending before publish=%#v", pending)
	}
	subject.published = true
	subject.handleWake(wakeJSON("normal", "admission", testSession, 4, 1))
	subject.mu.Lock()
	defer subject.mu.Unlock()
	if len(subject.pending) != 3 {
		t.Fatalf("published wake-ups must queue in order, not coalesce: %#v", subject.pending)
	}
}

func TestEffectLedgerSurvivesReopenAndRejectsTampering(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "effects")
	ledger, err := openEffectLedger(directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.append(wakeRecord{Subject: "alpha", SessionID: testSession, Kind: "normal", Reason: "admission",
		Boundary: "queue", UnreadTotal: 1, Summary: "Teamup: 1 unread (0 priority); read your inbox."}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.append(wakeRecord{Subject: "alpha", SessionID: testSession, Kind: "normal", Reason: "admission",
		Boundary: "retired", UnreadTotal: 1, Summary: "x"}); err == nil {
		t.Fatal("invalid boundary was recorded")
	}
	reopened, err := openEffectLedger(directory)
	if err != nil {
		t.Fatal(err)
	}
	if records := reopened.snapshot("alpha"); len(records) != 1 || records[0].Seq != 1 || records[0].PriorityIDs == nil {
		t.Fatalf("reopened=%#v", records)
	}
	path := filepath.Join(directory, "effects.ndjson")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(data, []byte(`"seq":1`), []byte(`"seq":2`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openEffectLedger(directory); err == nil {
		t.Fatal("a non-contiguous ledger was accepted")
	}
}

func TestAgentCommandsUseMailboxRoutes(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		mu.Lock()
		seen = append(seen, request.Method+" "+request.URL.RequestURI()+" "+string(body)+" "+request.Header.Get(intentHeader))
		mu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprint(writer, `{"ok":true}`)
	}))
	defer server.Close()
	client := &publicClient{http: &http.Client{Transport: &rewriteFixtureTransport{base: http.DefaultTransport, url: server.URL}}}
	subject := testSubject(t, client, io.Discard)
	after, limit := int64(7), 2
	steps := []func() (any, error){
		func() (any, error) { return subject.readInbox(nil, "", nil) },
		func() (any, error) { return subject.readInbox(&after, "chn_00000000000000000000000000", &limit) },
		subject.readSummary,
		func() (any, error) { return subject.readMessage("msg_00000000000000000000000003") },
		func() (any, error) { return subject.readMessage("ntc_00000000000000000000000004") },
		func() (any, error) { return subject.acknowledge([]string{"msg_00000000000000000000000003"}, false) },
	}
	for index, step := range steps {
		result, err := step()
		if err != nil {
			t.Fatalf("step %d: %v", index, err)
		}
		if encoded, _ := json.Marshal(result); string(encoded) != `{"ok":true}` {
			t.Fatalf("step %d returned %s", index, encoded)
		}
	}
	want := []string{
		"GET /v1/members/" + testMember + "/inbox  use",
		"GET /v1/members/" + testMember + "/inbox?after_sequence=7&channel_id=chn_00000000000000000000000000&limit=2  use",
		"GET /v1/members/" + testMember + "/inbox/summary  use",
		"GET /v1/messages/msg_00000000000000000000000003  use",
		"GET /v1/members/" + testMember + "/notices/ntc_00000000000000000000000004  use",
		"POST /v1/members/" + testMember + `/inbox:acknowledge {"ids":["msg_00000000000000000000000003"]} passive`,
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("routes:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (buffer *syncBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.Write(data)
}

func (buffer *syncBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.String()
}

type rewriteFixtureTransport struct {
	base http.RoundTripper
	url  string
}

func (transport *rewriteFixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	copy := request.Clone(request.Context())
	url := *request.URL
	// Test-only routing redirects the public HTTP peer without touching state.
	target, err := http.NewRequest(http.MethodGet, transport.url, nil)
	if err != nil {
		return nil, err
	}
	url.Scheme, url.Host = target.URL.Scheme, target.URL.Host
	copy.URL = &url
	return transport.base.RoundTrip(copy)
}
