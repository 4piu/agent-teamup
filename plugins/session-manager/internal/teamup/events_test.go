package teamup

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

const eventStream = `event: live.snapshot
data: {"members":[]}

id: 41
event: durable.event
data: {"sequence":41,"event_type":"message.accepted","target_service_id":""}

id: 42
event: durable.event
data: {"sequence":42,"event_type":"config.changed","target_service_id":"svc_0123456789abcdefghjkmnpqrs"}

id: 50
event: durable.cursor
data: {"through_sequence":50}

: keepalive

`

func TestWatchEventsReportsDurableEventsAndTheCursor(t *testing.T) {
	var seen *http.Request
	client := &Client{document: Bootstrap{SessionHandle: "handle"}, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		seen = request
		return response(200, eventStream), nil
	})}}
	var events []Event
	var progress []int64
	cursor, err := client.WatchEvents(context.Background(), 40, func(event Event) { events = append(events, event) }, func(c int64) { progress = append(progress, c) })
	if !errors.Is(err, ErrStreamEnded) {
		t.Fatalf("a closed stream = %v", err)
	}
	if len(progress) != 3 || progress[0] != 41 || progress[2] != 50 {
		t.Fatalf("progress = %v", progress)
	}
	if cursor != 50 || len(events) != 3 || events[0].EventType != StreamOpenedEvent || events[2].EventType != "config.changed" || events[2].Sequence != 42 || events[2].TargetServiceID != "svc_0123456789abcdefghjkmnpqrs" {
		t.Fatalf("cursor %d, events %+v", cursor, events)
	}
	if seen.URL.Path != "/v1/events" || seen.URL.Query().Get("after_sequence") != "40" || seen.Header.Get("Accept") != "text/event-stream" ||
		seen.Header.Get(intentHeader) != intentPassive || seen.Header.Get("Authorization") != "TeamupSession handle" {
		t.Fatalf("request = %s %v", seen.URL, seen.Header)
	}
}

func TestWatchEventsRefusesAnErrorStatusAndAMalformedEvent(t *testing.T) {
	refused := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(401, `{"error":{"code":"unauthorized"}}`), nil
	})}}
	var failure *ResponseError
	if _, err := refused.WatchEvents(context.Background(), 0, func(Event) {}, func(int64) {}); !errors.As(err, &failure) || failure.Status != 401 {
		t.Fatalf("status error = %v", err)
	}
	broken := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(200, "id: 3\nevent: durable.event\ndata: {nope\n\n"), nil
	})}}
	if _, err := broken.WatchEvents(context.Background(), 0, func(Event) {}, func(int64) {}); err == nil || errors.Is(err, ErrStreamEnded) || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("malformed event = %v", err)
	}
}

func TestWatchEventsReportsTheOpeningSnapshotOnce(t *testing.T) {
	client := &Client{document: Bootstrap{SessionHandle: "handle"}, http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(200, "id: 7\nevent: live.snapshot\ndata: {\"cursor_reset\":true,\"cursor\":7}\n\nid: 7\nevent: live.snapshot\ndata: {}\n\n"+eventStream), nil
	})}}
	var events []Event
	if _, err := client.WatchEvents(context.Background(), 0, func(event Event) { events = append(events, event) }, func(int64) {}); !errors.Is(err, ErrStreamEnded) {
		t.Fatal(err)
	}
	if len(events) != 3 || events[0].EventType != StreamOpenedEvent {
		t.Fatalf("events = %+v", events)
	}
}
