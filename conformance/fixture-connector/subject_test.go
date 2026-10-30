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
