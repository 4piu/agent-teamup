package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The frames are the owned server's own event shapes, redacted, as the
// installed OpenCode sent them in a recorded session.
const eventStream = `data: {"id":"evt_1","type":"server.connected","data":{}}

: heartbeat

data: {"id":"evt_2","created":1792279138123,"type":"session.inbox.enqueued","data":{"inboxID":"msg_clientaaaaaaaaaaaaaaaaaaaa08","sessionID":"ses_eb3d","item":{"type":"user","payload":{"text":"Teamup: 2 unread (1 priority)"},"delivery":"steer"}},"durable":{"seq":85}}

data: {"id":"evt_3","created":1792279138125,"type":"session.execution.started","data":{"sessionID":"ses_eb3d"}}

data: {"id":"evt_4","created":1792279138131,"type":"session.step.started","data":{"sessionID":"ses_eb3d","agent":"build"}}

data: {"id":"evt_5","created":1792279142140,"type":"session.execution.interrupted","data":{"sessionID":"ses_eb3d","reason":"user"}}

data: {"id":"evt_6","created":1792279189128,"type":"session.execution.failed","data":{"sessionID":"ses_eb3d","error":{"type":"provider.invalid-request","message":"fake harness error","status":400}}}

data: {"id":"evt_7","created":1792279145184,"type":"session.execution.succeeded","data":{"sessionID":"ses_eb3d"}}

data: {"id":"evt_8","type":"session.inbox.enqueued","data":{"inboxID":"msg_x","sessionID":"ses_eb3d","item":{"type":"synthetic","payload":{"text":"not a user prompt"}}}}

`

func TestEventStreamYieldsPromptRunAndSessionFrames(t *testing.T) {
	var got []ExecutionEvent
	err := readEvents(context.Background(), strings.NewReader("data: {\"type\":\"server.connected\"}\n\n"+eventStream), nil, func(event ExecutionEvent) { got = append(got, event) })
	if err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("a stream that ends must say so: %v", err)
	}
	kinds := make([]string, len(got))
	for i, event := range got {
		kinds[i] = event.Kind
		if event.SessionID != "ses_eb3d" {
			t.Fatalf("event %d session = %q", i, event.SessionID)
		}
	}
	if strings.Join(kinds, ",") != "enqueued,started,frame,interrupted,failed,succeeded" {
		t.Fatalf("kinds = %v", kinds)
	}
	if got[0].InboxID != "msg_clientaaaaaaaaaaaaaaaaaaaa08" || got[0].Text != "Teamup: 2 unread (1 priority)" || got[0].Delivery != "steer" {
		t.Fatalf("enqueued = %+v", got[0])
	}
	if got[3].Reason != "user" || !strings.HasPrefix(got[4].Error, "provider.invalid-request: fake harness error") {
		t.Fatalf("terminals = %+v %+v", got[3], got[4])
	}
	if !strings.Contains(string(got[2].Raw), `"type":"session.step.started"`) || !strings.Contains(string(got[3].Raw), `"reason":"user"`) {
		t.Fatalf("raw frames = %s %s", got[2].Raw, got[3].Raw)
	}
	if got[1].At.UnixMilli() != 1792279138125 {
		t.Fatalf("at = %v", got[1].At)
	}
}

func TestWatchExecutionsAuthenticatesAndReportsALostStream(t *testing.T) {
	var authorized bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		user, password, ok := request.BasicAuth()
		authorized = ok && user == "opencode" && password == "secret" && request.URL.Path == "/api/event" && request.Header.Get("Accept") == "text/event-stream"
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte(eventStream[:strings.Index(eventStream, "data: {\"id\":\"evt_4\"")]))
	}))
	defer server.Close()
	base, _ := url.Parse(server.URL)
	controller := &Controller{baseURL: base, password: "secret", client: &http.Client{Timeout: time.Second}}
	var got []string
	err := controller.WatchExecutions(context.Background(), nil, func(event ExecutionEvent) { got = append(got, event.Kind) })
	if err == nil || !authorized || strings.Join(got, ",") != "enqueued,started" {
		t.Fatalf("authorized=%v got=%v err=%v", authorized, got, err)
	}
	// A stopped watch is not an error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := controller.WatchExecutions(ctx, nil, func(ExecutionEvent) {}); err != nil {
		t.Fatalf("cancelled watch = %v", err)
	}
}

func TestStreamReadinessPrecedesEventsAndIsOnce(t *testing.T) {
	ready := 0
	handled := 0
	err := readEvents(context.Background(), strings.NewReader(eventStream+eventStream), func() { ready++ }, func(ExecutionEvent) {
		if ready != 1 {
			t.Fatalf("ready=%d before event", ready)
		}
		handled++
	})
	if err == nil || ready != 1 || handled != 12 {
		t.Fatal(ready, handled, err)
	}
	ready = 0
	err = readEvents(context.Background(), strings.NewReader("data: {\"type\":\"session.execution.started\",\"data\":{\"sessionID\":\"other\"}}\n\n"), func() { ready++ }, func(ExecutionEvent) { t.Fatal("event before readiness") })
	if err == nil || ready != 0 {
		t.Fatal(ready, err)
	}
}

// The frame is the installed OpenCode's own (2.0.32, recorded in SEEN-1).
func TestInboxDeliveredNamesTheMessageATurnTook(t *testing.T) {
	stream := `data: {"id":"evt_9","created":1793747273354,"type":"session.inbox.delivered","data":{"sessionID":"ses_eb3d","inboxID":"msg_taken"},"durable":{"seq":3}}

data: {"id":"evt_10","type":"session.inbox.delivered","data":{"sessionID":"ses_eb3d"}}

`
	var got []ExecutionEvent
	_ = readEvents(context.Background(), strings.NewReader("data: {\"type\":\"server.connected\"}\n\n"+stream), nil, func(event ExecutionEvent) { got = append(got, event) })
	if len(got) != 1 || got[0].Kind != EventDelivered || got[0].SessionID != "ses_eb3d" || got[0].InboxID != "msg_taken" {
		t.Fatalf("got %+v", got)
	}
}

// The frames are OpenCode 2.2.5's own (F-LIMIT2), redacted to short IDs.
func TestFailureCarriesItsTypeAndRetryAfter(t *testing.T) {
	stream := `data: {"id":"evt_1","created":1793936224212,"type":"session.execution.failed","data":{"sessionID":"ses_a","error":{"type":"provider.rate-limit","message":"F-LIMIT2 synthetic rate limit","status":429,"retryAfterMs":2000}}}

data: {"id":"evt_2","created":1793936141009,"type":"session.execution.failed","data":{"sessionID":"ses_a","error":{"type":"provider.free-limit","message":"Free usage limit reached."}}}

`
	var got []ExecutionEvent
	_ = readEvents(context.Background(), strings.NewReader("data: {\"type\":\"server.connected\"}\n\n"+stream), nil, func(event ExecutionEvent) { got = append(got, event) })
	if len(got) != 2 || got[0].ErrorType != "provider.rate-limit" || got[0].RetryAfterMs != 2000 || got[0].At.UnixMilli() != 1793936224212 || got[1].ErrorType != "provider.free-limit" || got[1].RetryAfterMs != 0 {
		t.Fatalf("got %+v", got)
	}
}
