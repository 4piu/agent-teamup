// Package roomtest contains test-only HTTP and storage fixtures. Production
// connectors do not import it.
package roomtest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// Gate is independent of request cancellation, to simulate a late transport
// response. Fixture cleanup releases every gate.
type Gate struct {
	Entered chan struct{}
	release chan struct{}
	once    sync.Once
	enter   sync.Once
}

func (gate *Gate) Release() { gate.once.Do(func() { close(gate.release) }) }
func (gate *Gate) wait() {
	gate.enter.Do(func() { close(gate.Entered) })
	<-gate.release
}

type Reply struct {
	Status int
	Body   string
	Err    error
	Gate   *Gate
}

// Wire is a local, in-memory HTTP receiver, with per-instance dependencies.
// It records only method, path and the synthetic fixture handle.
type Wire struct {
	records       ClientRecords
	mu            sync.Mutex
	fixtureRoomID string
	replies       map[string]Reply
	counts        map[string]int
	gates         []*Gate
	bootstrapDone <-chan struct{}
	discovery     Reply
	discoveries   []string
	requests      []Request
}

type Request struct {
	Role, Method, Path, Intent, Body string
	Authorization, IdempotencyKey    string
}

// Discover is the fake runtime boundary. It records the propagated intent;
// real Probe-vs-Ensure selection remains covered by each adapter's discovery
// test. A gate can model a late probe independently of cancellation.
func (wire *Wire) Discover(ctx context.Context) error {
	wire.RecordBootstrapContext(ctx)
	wire.mu.Lock()
	wire.discoveries = append(wire.discoveries, connectorchat.IntentOf(ctx))
	reply := wire.discovery
	wire.mu.Unlock()
	if reply.Gate != nil {
		reply.Gate.wait()
	}
	return reply.Err
}

func (wire *Wire) SetDiscovery(reply Reply) {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wire.discovery = reply
}

func (wire *Wire) Discoveries() []string {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return append([]string(nil), wire.discoveries...)
}

func (wire *Wire) Requests() []Request {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return append([]Request(nil), wire.requests...)
}

// RecordBootstrapContext captures the actual setup context supplied to the
// adapter's bootstrap dependency, not the room's lifetime cancellation signal.
func (wire *Wire) RecordBootstrapContext(ctx context.Context) {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wire.bootstrapDone = ctx.Done()
}
func (wire *Wire) BootstrapDone() <-chan struct{} {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return wire.bootstrapDone
}

func NewWire() *Wire { return &Wire{replies: map[string]Reply{}, counts: map[string]int{}} }
func (wire *Wire) Gate() *Gate {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	gate := &Gate{Entered: make(chan struct{}), release: make(chan struct{})}
	wire.gates = append(wire.gates, gate)
	return gate
}
func (wire *Wire) ReleaseAll() {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	for _, gate := range wire.gates {
		gate.Release()
	}
}
func key(role, method, path string) string { return role + " " + method + " " + path }
func (wire *Wire) Set(role, method, path string, reply Reply) {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wire.replies[key(role, method, path)] = reply
}
func (wire *Wire) Count(role, method, path string) int {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return wire.counts[key(role, method, path)]
}
func (wire *Wire) Total() int {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	n := 0
	for _, count := range wire.counts {
		n += count
	}
	return n
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}
func (wire *Wire) Client(role string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body []byte
		if request.Body != nil {
			var err error
			body, err = io.ReadAll(request.Body)
			if err != nil {
				return nil, err
			}
		}
		wire.mu.Lock()
		k := key(role, request.Method, request.URL.Path)
		wire.counts[k]++
		wire.requests = append(wire.requests, Request{Role: role, Method: request.Method, Path: request.URL.Path, Intent: request.Header.Get(connectorchat.IntentHeader), Body: string(body),
			Authorization: request.Header.Get("Authorization"), IdempotencyKey: request.Header.Get("Idempotency-Key")})
		reply, configured := wire.replies[k]
		fixtureRoomID := wire.fixtureRoomID
		wire.mu.Unlock()
		if !configured {
			request.Body = io.NopCloser(strings.NewReader(string(body)))
			if response, handled := wire.records.RoundTrip(request); handled {
				return response, nil
			}
			reply = Reply{Status: 200, Body: `{}`}
			if request.Method == "POST" && request.URL.Path == "/v1/sessions/agent" {
				reply = bootstrapReply(connectorchat.PinnedMember{MemberID: "mem_test", AuthorityEpoch: 1})
			}
		}
		if !configured && request.Method == "GET" && request.URL.Path == "/v1/snapshot" {
			data, _ := json.Marshal(map[string]any{"room_instructions": fixtureRoomPolicy()})
			reply.Body = string(data)
		}
		if fixtureRoomID != "" && reply.Status >= 200 && reply.Status < 300 && (request.URL.Path == "/v1/snapshot" || request.URL.Path == "/v1/sessions/agent") {
			reply.Body = bindFixtureRoomPolicy(reply.Body, fixtureRoomID)
		}
		if reply.Status >= 200 && reply.Status < 300 && request.Method == "POST" && request.URL.Path == "/v1/sessions/agent" {
			reply.Body = addFixtureSettings(reply.Body)
		}
		if reply.Gate != nil {
			reply.Gate.wait()
		}
		if reply.Err != nil {
			return nil, reply.Err
		}
		return &http.Response{StatusCode: reply.Status, Body: io.NopCloser(strings.NewReader(reply.Body)), Header: make(http.Header)}, nil
	})}
}

func addFixtureSettings(body string) string {
	var document map[string]any
	if json.Unmarshal([]byte(body), &document) != nil || document["settings"] != nil {
		return body
	}
	snapshot, _ := settings.NewSnapshot(settings.Defaults())
	document["settings"] = snapshot
	encoded, _ := json.Marshal(document)
	return string(encoded)
}

func Refusal(code string) Reply { return Reply{Status: 409, Body: `{"error":{"code":"` + code + `"}}`} }
func Unauthorized() Reply       { return Reply{Status: 401, Body: `{"error":{"code":"unauthenticated"}}`} }

func Await(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not complete", what)
	}
}

func bootstrapReply(pin connectorchat.PinnedMember) Reply {
	snapshot, _ := settings.NewSnapshot(settings.Defaults())
	data, _ := json.Marshal(map[string]any{"session_handle": "ses_new", "member": map[string]any{"id": pin.MemberID, "authority_epoch": pin.AuthorityEpoch}, "channel_ids": []string{}, "instructions": []connectorchat.Instruction{}, "room_instructions": fixtureRoomPolicy(), "settings": snapshot})
	return Reply{Status: 201, Body: string(data)}
}

// The central lifecycle fixtures explicitly use an uninitialized typed policy.
// A Unix fixture binds this placeholder to its actual test-owned project ID.
const fixturePolicyRoomID = "prj_00000000000000000000000000"

func fixtureRoomPolicy() connectorchat.RoomInstructions {
	return connectorchat.RoomInstructions{RoomID: fixturePolicyRoomID}
}
func bindFixtureRoomPolicy(body, roomID string) string {
	var envelope map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &envelope) != nil {
		return body
	}
	var policy connectorchat.RoomInstructions
	if json.Unmarshal(envelope["room_instructions"], &policy) != nil || policy.RoomID != fixturePolicyRoomID {
		return body
	}
	policy.RoomID = roomID
	envelope["room_instructions"], _ = json.Marshal(policy)
	data, _ := json.Marshal(envelope)
	return string(data)
}
