package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

func TestInputResponseRecoveryUsesOneInvocationOwner(t *testing.T) {
	ledger, err := openEffectLedger(filepath.Join(t.TempDir(), "effects"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	finishCount, pageCount := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "TeamupSession fixture-private" {
			t.Error("unauthenticated fixture request")
		}
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/delivery-inputs/inp_fixture/messages":
			after, err := strconv.Atoi(request.URL.Query().Get("after_index"))
			if err != nil {
				t.Error(err)
			}
			if request.URL.Query().Get("limit") != "2" {
				t.Error("fixture did not use bounded page transport")
			}
			mu.Lock()
			pageCount++
			mu.Unlock()
			if after == 0 {
				fmt.Fprint(writer, `{"input_id":"inp_fixture","messages":[{"index":1,"delivery_id":"del_a","message":{"id":"msg_a","content":{"text":"original A"},"created_at":"2026-10-02T00:00:00Z"}},{"index":2,"delivery_id":"del_b","message":{"id":"msg_b","content":{"text":"original B"},"created_at":"2026-10-02T00:00:01Z"}}],"next_after_index":2}`)
			} else {
				if after != 2 {
					t.Errorf("unexpected page cursor %d", after)
				}
				fmt.Fprint(writer, `{"input_id":"inp_fixture","messages":[{"index":3,"delivery_id":"del_c","message":{"id":"msg_c","content":{"text":"original C"},"created_at":"2026-10-02T00:00:02Z"}}],"next_after_index":null}`)
			}
		case "/v1/delivery-inputs/inp_fixture:finish":
			data, err := io.ReadAll(request.Body)
			if err != nil {
				t.Error(err)
			}
			var proof map[string]any
			if err := json.Unmarshal(data, &proof); err != nil {
				t.Error(err)
			}
			if len(proof) != 6 || proof["outcome"] != "succeeded" || proof["boundary"] != "accepted" {
				t.Errorf("invalid input proof: %s", data)
			}
			mu.Lock()
			finishCount++
			replay := finishCount > 1
			mu.Unlock()
			fmt.Fprintf(writer, `{"input":{"id":"inp_fixture","state":"finished"},"idempotency_replayed":%t}`, replay)
		default:
			t.Errorf("retired or unexpected fixture route: %s", request.URL.Path)
			writer.WriteHeader(404)
		}
	}))
	defer server.Close()
	client := &publicClient{http: server.Client()}
	client.http.Transport = &rewriteFixtureTransport{base: http.DefaultTransport, url: server.URL}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	subject := &fixtureSubject{name: "fixture", handle: "fixture-private", client: client, ledger: ledger, output: &controlWriter{writer: io.Discard},
		ctx: ctx, cancel: cancel, gates: map[string]*pausedGate{}, owners: map[string]*inputOwner{},
		available: true, status: "idle", support: nativeSupport{Start: true}, nativeOutcome: "succeeded", finishMode: "normal"}
	start := startResponse{Input: &inputDocument{ID: "inp_fixture", Kind: "backlog", State: "executing", Revision: 1, DeliveryCount: 3}}
	subject.execMu.Lock()
	if err := subject.completeStarted("del_a", start); err != nil {
		t.Fatal(err)
	}
	// A retry and delayed original response both recover the same ownership.
	if err := subject.completeStarted("del_a", start); err != nil {
		t.Fatal(err)
	}
	subject.execMu.Unlock()
	if _, err := subject.replayFinish("inp_fixture"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if pageCount != 2 || finishCount != 3 {
		t.Fatalf("pages=%d finish assertions=%d", pageCount, finishCount)
	}
	records := ledger.snapshot("fixture")
	if len(records) != 1 || len(records[0].DeliveryIDs) != 3 {
		t.Fatalf("native invocation count/complete snapshot: %#v", records)
	}
	if string(records[0].Messages[2].Message) != `{"id":"msg_c","content":{"text":"original C"},"created_at":"2026-10-02T00:00:02Z"}` {
		t.Fatal("original envelope changed")
	}
	if _, err := ledger.append("fixture", "inp_second", "accepted", records[0].Messages); err == nil {
		t.Fatal("another input repeated a native delivery effect")
	}
	if len(ledger.snapshot("fixture")) != 1 {
		t.Fatal("rejected duplicate effect changed native ledger")
	}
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
