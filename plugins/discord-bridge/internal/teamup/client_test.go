package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func testBootstrap(socket string) Bootstrap {
	return Bootstrap{
		ProtocolVersion: 2, ProjectID: "prj_00000000000000000000000000", SocketPath: socket,
		PluginID: PluginID, ServiceID: "svc_00000000000000000000000000",
		ConfigPath: "/tmp/config", DataPath: "/tmp/config", SessionHandle: "service-secret", ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
		HeartbeatIntervalMS: 1000,
	}
}

func unixTestServer(t *testing.T, handler http.Handler) (Bootstrap, func()) {
	t.Helper()
	socket := fmt.Sprintf("@teamup-v1-u%d-prj_00000000000000000000000000", os.Geteuid())
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	return testBootstrap(socket), func() {
		server.Close()
		listener.Close()
	}
}

func TestClientHealthSnapshotBridgeSendAndSSE(t *testing.T) {
	var mu sync.Mutex
	var health []bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/services/svc_00000000000000000000000000:health-and-operations", func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "TeamupSession service-secret" {
			t.Error("health request authority mismatch")
		}
		if got := request.Header.Values(intentHeader); len(got) != 1 || got[0] != intentPassive {
			t.Errorf("health intent = %v", got)
		}
		var body struct {
			Ready      bool  `json:"ready"`
			Operations []any `json:"operations"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body.Operations == nil || len(body.Operations) != 0 {
			t.Errorf("health body = %#v, %v", body, err)
		}
		mu.Lock()
		health = append(health, body.Ready)
		mu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"ready":true}`))
	})
	mux.HandleFunc("GET /v1/snapshot", func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Values(intentHeader); len(got) != 1 || got[0] != intentPassive {
			t.Errorf("snapshot intent = %v", got)
		}
		_, _ = writer.Write([]byte(`{"project":{"project_id":"prj_00000000000000000000000000"},"through_sequence":4,"members":[],"channels":[],"cohorts":[],"instructions":[],"caller":{"role":"service","service_id":"svc_00000000000000000000000000"},"live":{"members":[],"runtime":{"state":"running","idle_grace_active":false}}}`))
	})
	mux.HandleFunc("POST /v1/bridge/messages", func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Idempotency-Key") != "discord-interaction.1" {
			t.Error("missing idempotency key")
		}
		if got := request.Header.Values(intentHeader); len(got) != 1 || got[0] != intentUse {
			t.Errorf("bridge ingress intent = %v", got)
		}
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte(`{"message":{"id":"msg_one","accepted_sequence":5,"sender_member_id":"mem_human","channel_id":"chn_global","recipient_member_ids":["mem_agent"],"content":{"format":"text/plain","text":"hello"},"importance":"normal","created_at":"2026-09-21T00:00:00Z","source":{"kind":"bridge"}},"initial_deliveries":[],"idempotency_replayed":false}`))
	})
	mux.HandleFunc("GET /v1/events", func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("after_sequence") != "4" || request.Header.Get("Accept") != "text/event-stream" {
			t.Error("invalid event request")
		}
		if got := request.Header.Values(intentHeader); len(got) != 1 || got[0] != intentPassive {
			t.Errorf("event stream intent = %v", got)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte("event: live.snapshot\ndata: {\"members\":[]}\n\nid: 5\nevent: durable.event\ndata: {\"sequence\":5}\n\n"))
	})
	bootstrap, cleanup := unixTestServer(t, mux)
	defer cleanup()
	client, err := NewClient(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := context.Background()
	if err := client.PublishHealth(ctx, false); err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.GetSnapshot(ctx)
	if err != nil || snapshot.ThroughSequence != 4 {
		t.Fatalf("snapshot = %#v, %v", snapshot, err)
	}
	result, err := client.SendBridgeMessage(ctx, "discord-interaction.1", BridgeMessageRequest{
		ChannelID: "chn_global", RecipientMemberIDs: []string{"mem_agent"}, Importance: "normal",
		Content: Content{Format: "text/plain", Text: "hello"}, ExternalActor: ExternalActor{ExternalSystem: "discord", ExternalActorRef: "3"},
	})
	if err != nil || result.Message.ID != "msg_one" {
		t.Fatalf("send = %#v, %v", result, err)
	}
	streamCtx, cancel := context.WithCancel(ctx)
	var got []string
	err = client.StreamEvents(streamCtx, 4, func(_ context.Context, event Event) error {
		got = append(got, event.Type)
		if len(got) == 2 {
			cancel()
		}
		return nil
	})
	if err == nil || !reflect.DeepEqual(got, []string{"live.snapshot", "durable.event"}) {
		t.Fatalf("stream = %q, %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(health, []bool{false}) {
		t.Fatalf("health = %v", health)
	}
}

func TestClientRejectsBadStreamFirstEventAndInvalidKey(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("id: 1\nevent: durable.event\ndata: {\"sequence\":1}\n\n"))
	})
	bootstrap, cleanup := unixTestServer(t, mux)
	defer cleanup()
	client, err := NewClient(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.StreamEvents(context.Background(), 0, func(context.Context, Event) error { return nil }); err == nil {
		t.Fatal("stream without initial live snapshot was accepted")
	}
	if _, err := client.SendBridgeMessage(context.Background(), "bad key", BridgeMessageRequest{}); err == nil {
		t.Fatal("invalid idempotency key was accepted")
	}
}

func TestClientPreservesJournaledRequestAndListsDeliveries(t *testing.T) {
	exact := []byte(`{ "channel_id": "chn_global", "recipient_member_ids": ["mem_agent"] }`)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/bridge/messages", func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil || !reflect.DeepEqual(body, exact) || request.Header.Get("Idempotency-Key") != "discord.exact" {
			t.Errorf("body = %q, key = %q, err = %v", body, request.Header.Get("Idempotency-Key"), err)
		}
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte(`{"message":{"id":"msg_one"},"initial_deliveries":[],"idempotency_replayed":false}`))
	})
	mux.HandleFunc("GET /v1/deliveries", func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("message_id") != "msg_one" || request.URL.Query().Get("limit") != "10" {
			t.Errorf("delivery query = %q", request.URL.RawQuery)
		}
		_, _ = writer.Write([]byte(`{"deliveries":[{"id":"del_one","creation_sequence":1,"message_id":"msg_one","recipient_member_id":"mem_agent","method_id":"fixture/queue","contract_version":1,"arguments":{},"state":"succeeded","revision":2,"created_at":"2026-09-21T00:00:00Z","updated_at":"2026-09-21T00:00:01Z"}],"through_creation_sequence":1,"next_after_creation_sequence":null}`))
	})
	bootstrap, cleanup := unixTestServer(t, mux)
	defer cleanup()
	client, err := NewClient(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	result, err := client.SendBridgeMessageJSON(context.Background(), "discord.exact", exact)
	if err != nil || result.Message.ID != "msg_one" {
		t.Fatalf("send = %#v, %v", result, err)
	}
	page, err := client.ListDeliveries(context.Background(), mapValues("message_id", "msg_one", "limit", "10"))
	if err != nil || len(page.Deliveries) != 1 || page.Deliveries[0].State != "succeeded" {
		t.Fatalf("deliveries = %#v, %v", page, err)
	}
}

func mapValues(values ...string) url.Values {
	result := make(url.Values, len(values)/2)
	for index := 0; index < len(values); index += 2 {
		result[values[index]] = []string{values[index+1]}
	}
	return result
}

func TestClientStreamBoundsAndPublicErrors(t *testing.T) {
	for _, test := range []struct {
		name    string
		handler http.HandlerFunc
		check   func(*testing.T, error)
	}{
		{name: "bounded event", handler: func(writer http.ResponseWriter, _ *http.Request) {
			_, _ = writer.Write([]byte("event: live.snapshot\ndata: \"" + strings.Repeat("x", maximumEventBytes) + "\"\n\n"))
		}, check: func(t *testing.T, err error) {
			if err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
				t.Fatalf("error = %v", err)
			}
		}},
		{name: "public error", handler: func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(http.StatusForbidden)
			_, _ = writer.Write([]byte(`{"error":{"code":"forbidden","message":"permission denied"}}`))
		}, check: func(t *testing.T, err error) {
			var failure *ResponseError
			if !errors.As(err, &failure) || failure.Status != http.StatusForbidden || failure.Code != "forbidden" {
				t.Fatalf("error = %#v", err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/events", test.handler)
			bootstrap, cleanup := unixTestServer(t, mux)
			defer cleanup()
			client, err := NewClient(bootstrap)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			err = client.StreamEvents(context.Background(), 0, func(context.Context, Event) error { return nil })
			test.check(t, err)
		})
	}
}
