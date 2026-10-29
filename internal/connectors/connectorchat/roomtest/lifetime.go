// Package roomtest contains test-only attachment contract fixtures. Production
// connectors do not import it and keep their own room and delivery engines.
package roomtest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// Adapter exposes private room operations only to these shared assertions.
type Adapter struct {
	Call          func(context.Context) error
	Establish     func(context.Context) error
	Initialize    func(context.Context) (bool, error)
	Close         func(context.Context) error
	Fenced        func() <-chan struct{}
	Cause         func() error
	Connected     func() bool
	Handle        func() string
	Closed        func(error) bool
	Retryable     func(error) bool
	SetupDone     <-chan struct{}
	BootstrapDone func() <-chan struct{}
	HoldLock      func() func()
	Worker        func() <-chan struct{}
	// Recovery operations expose the same private lifetime machinery, not a
	// replacement implementation in the fixture.
	Generation        func() uint64
	EstablishObserved func(context.Context, uint64) error
	SetPin            func(connectorchat.PinnedMember)
	Pin               func() connectorchat.PinnedMember
	Incarnation       func() connectorchat.PinnedMember
	StartDormant      func() <-chan struct{}
	RetryScheduled    func() bool
}

type Factory func(t *testing.T, wire *Wire, attached bool) Adapter
type Sentinels struct{ NotEnrolled, Dismissed, ManagedOwned error }

// Gate is deliberately independent of request cancellation, to simulate a
// late transport or cleanup that has already begun. Cleanup always releases it.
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

type fixture struct {
	Adapter
	wire       *Wire
	operations sync.WaitGroup
}

func makeFixture(t *testing.T, factory Factory, attached bool) *fixture {
	t.Helper()
	wire := NewWire()
	fixture := &fixture{Adapter: factory(t, wire, attached), wire: wire}
	t.Cleanup(func() {
		wire.ReleaseAll() // independent of the cancellation being tested
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := fixture.Close(ctx); errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("fixture cleanup: %v", err)
		}
		done := make(chan struct{})
		go func() { fixture.operations.Wait(); close(done) }()
		Await(t, done, "fixture operations")
	})
	return fixture
}
func (fixture *fixture) async(operation func() error) <-chan error {
	result := make(chan error, 1)
	fixture.operations.Add(1)
	go func() { defer fixture.operations.Done(); result <- operation() }()
	return result
}
func receive(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("operation did not complete")
		return nil
	}
}
func expired() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
func shortClose(fixture *fixture) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	return fixture.Close(ctx)
}

// RunLifetime runs the same contract cases against every private room engine.
func RunLifetime(t *testing.T, factory Factory, sentinels Sentinels) {
	t.Helper()
	causes := []struct {
		code  string
		cause error
	}{
		{"not_enrolled", sentinels.NotEnrolled},
		{"member_dismissed", sentinels.Dismissed},
		{"managed_owned", sentinels.ManagedOwned},
	}
	for _, refusal := range causes {
		t.Run("classification/"+refusal.code, func(t *testing.T) {
			fixture := makeFixture(t, factory, false)
			for _, err := range []error{refusal.cause, errors.Join(errors.New("transport failed"), refusal.cause)} {
				if fixture.Retryable(err) {
					t.Fatalf("typed terminal cause became reconnectable: %v", err)
				}
			}
		})
		t.Run("initial/"+refusal.code, func(t *testing.T) {
			fixture := makeFixture(t, factory, false)
			fixture.wire.Set("new", "POST", "/v1/sessions/agent", Refusal(refusal.code))
			attached, err := fixture.Initialize(context.Background())
			if attached || !errors.Is(err, refusal.cause) || fixture.Retryable(err) {
				t.Fatalf("initial: attached=%t, error=%v", attached, err)
			}
			if fixture.wire.Total() != 1 {
				t.Fatalf("initial requests = %d", fixture.wire.Total())
			}
			Await(t, fixture.SetupDone, "cancelled initial setup")
			Await(t, fixture.BootstrapDone(), "cancelled initial bootstrap context")
		})
		t.Run("terminal_worker/"+refusal.code, func(t *testing.T) {
			fixture := makeFixture(t, factory, true)
			fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
			fixture.wire.Set("new", "POST", "/v1/sessions/agent", Refusal(refusal.code))
			Await(t, fixture.Worker(), "discovering worker")
			Await(t, fixture.Fenced(), "terminal fence")
			Await(t, fixture.SetupDone, "terminal cancellation")
			Await(t, fixture.BootstrapDone(), "terminal bootstrap context cancellation")
			if !errors.Is(fixture.Cause(), refusal.cause) || fixture.Connected() {
				t.Fatal("terminal outcome not retained")
			}
			before := fixture.wire.Total()
			for _, operation := range []func(context.Context) error{fixture.Call, fixture.Establish} {
				err := operation(context.Background())
				if !fixture.Closed(err) || !errors.Is(err, refusal.cause) || fixture.Retryable(err) {
					t.Fatalf("fenced operation = %v", err)
				}
			}
			if fixture.wire.Total() != before || fixture.wire.Count("new", "POST", "/v1/sessions/agent") != 1 {
				t.Fatal("terminal room retried")
			}
			if fixture.wire.Count("old", "DELETE", "/v1/session") != 1 {
				t.Fatal("old session was not cleaned once")
			}
		})
	}
	t.Run("closed_entry", func(t *testing.T) {
		fixture := makeFixture(t, factory, true)
		if err := fixture.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		before := fixture.wire.Total()
		for _, operation := range []func(context.Context) error{fixture.Call, fixture.Establish} {
			if err := operation(context.Background()); !fixture.Closed(err) || fixture.Retryable(err) {
				t.Fatalf("closed call = %v", err)
			}
		}
		if fixture.wire.Total() != before {
			t.Fatal("closed room made requests")
		}
	})
	t.Run("serialized_terminal", func(t *testing.T) {
		fixture := makeFixture(t, factory, true)
		gate := fixture.wire.Gate()
		reply := Refusal("not_enrolled")
		reply.Gate = gate
		fixture.wire.Set("new", "POST", "/v1/sessions/agent", reply)
		first := fixture.async(func() error { return fixture.Establish(context.Background()) })
		Await(t, gate.Entered, "first bootstrap")
		second := fixture.async(func() error { return fixture.Establish(context.Background()) })
		gate.Release()
		for _, result := range []<-chan error{first, second} {
			if err := receive(t, result); !fixture.Closed(err) || !errors.Is(err, sentinels.NotEnrolled) {
				t.Fatalf("serialized establish = %v", err)
			}
		}
		if fixture.wire.Count("new", "POST", "/v1/sessions/agent") != 1 {
			t.Fatal("waiting establish retried a fenced room")
		}
	})
	for _, initial := range []bool{false, true} {
		name := "late_bootstrap"
		if initial {
			name = "close_during_initial_setup"
		}
		t.Run(name, func(t *testing.T) {
			fixture := makeFixture(t, factory, !initial)
			gate := fixture.wire.Gate()
			fixture.wire.Set("new", "POST", "/v1/sessions/agent", lateBootstrapReply(gate))
			result := fixture.async(func() error {
				if initial {
					_, err := fixture.Initialize(context.Background())
					return err
				}
				return fixture.Establish(context.Background())
			})
			Await(t, gate.Entered, "held bootstrap")
			unlock := fixture.HoldLock()
			var unlockOnce sync.Once
			releaseLock := func() { unlockOnce.Do(unlock) }
			t.Cleanup(releaseLock)
			closed := fixture.async(func() error { return fixture.Close(context.Background()) })
			Await(t, fixture.SetupDone, "setup cancellation before the room lock")
			Await(t, fixture.BootstrapDone(), "bootstrap context cancellation before the room lock")
			releaseLock()
			if err := receive(t, closed); err != nil {
				t.Fatal(err)
			}
			gate.Release()
			if err := receive(t, result); !fixture.Closed(err) || fixture.Retryable(err) {
				t.Fatalf("late setup = %v", err)
			}
			if fixture.Handle() == "ses_new" || fixture.Connected() {
				t.Fatal("late handle installed")
			}
			if fixture.wire.Count("new", "DELETE", "/v1/session") != 1 {
				t.Fatal("late handle was not deleted once")
			}
		})
	}
	t.Run("failed_late_cleanup", func(t *testing.T) {
		fixture := makeFixture(t, factory, true)
		gate := fixture.wire.Gate()
		fixture.wire.Set("new", "POST", "/v1/sessions/agent", lateBootstrapReply(gate))
		failure := errors.New("late cleanup failure")
		fixture.wire.Set("new", "DELETE", "/v1/session", Reply{Err: failure})
		result := fixture.async(func() error { return fixture.Establish(context.Background()) })
		Await(t, gate.Entered, "late bootstrap")
		if err := fixture.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		gate.Release()
		if err := receive(t, result); !fixture.Closed(err) || !errors.Is(err, failure) || fixture.Retryable(err) {
			t.Fatalf("late cleanup = %v", err)
		}
		if fixture.Handle() == "ses_new" || fixture.wire.Count("new", "DELETE", "/v1/session") != 1 {
			t.Fatal("late cleanup lost ownership")
		}
	})
	for _, status := range []int{200, 400} {
		name := "late_success"
		if status != 200 {
			name = "late_application_failure"
		}
		t.Run(name, func(t *testing.T) {
			fixture := makeFixture(t, factory, true)
			gate := fixture.wire.Gate()
			fixture.wire.Set("old", "GET", "/v1/project", Reply{Status: status, Body: `{}`, Gate: gate})
			result := fixture.async(func() error { return fixture.Call(context.Background()) })
			Await(t, gate.Entered, "ordinary request")
			if err := fixture.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			gate.Release()
			if err := receive(t, result); (err == nil) != (status == 200) {
				t.Fatalf("changed operation outcome: %v", err)
			}
			if fixture.Connected() {
				t.Fatal("late response resurrected connection")
			}
		})
	}
	t.Run("late_replacement_failure", func(t *testing.T) {
		fixture := makeFixture(t, factory, true)
		fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
		gate := fixture.wire.Gate()
		fixture.wire.Set("new", "GET", "/v1/project", Reply{Status: 400, Body: `{}`, Gate: gate})
		result := fixture.async(func() error { return fixture.Call(context.Background()) })
		Await(t, gate.Entered, "replacement request")
		if err := fixture.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		gate.Release()
		if err := receive(t, result); err == nil {
			t.Fatal("application failure changed to success")
		}
		if fixture.Connected() {
			t.Fatal("late replacement response resurrected connection")
		}
	})
	for _, ordinary := range []bool{false, true} {
		for _, failed := range []bool{false, true} {
			name := "shared_cleanup/close"
			if ordinary {
				name = "shared_cleanup/caller"
			}
			if failed {
				name += "_failure"
			}
			t.Run(name, func(t *testing.T) {
				fixture := makeFixture(t, factory, true)
				gate := fixture.wire.Gate()
				var failure error
				if failed {
					failure = errors.New("cleanup failure")
				}
				fixture.wire.Set("old", "DELETE", "/v1/session", Reply{Status: 200, Body: `{}`, Err: failure, Gate: gate})
				operation := func() error { return fixture.Close(context.Background()) }
				if ordinary {
					fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
					fixture.wire.Set("new", "POST", "/v1/sessions/agent", Refusal("not_enrolled"))
					operation = func() error { return fixture.Call(context.Background()) }
				}
				owner := fixture.async(operation)
				Await(t, gate.Entered, "cleanup owner")
				for i := 0; i < 2; i++ {
					if err := shortClose(fixture); !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("unfinished cleanup reported complete: %v", err)
					}
				}
				// Both long-lived waiters must remain blocked on the same cleanup,
				// then return the same stable outcome after its owner finishes.
				started := make(chan struct{}, 2)
				waiter := func() error {
					started <- struct{}{}
					return fixture.Close(context.Background())
				}
				waiters := []<-chan error{fixture.async(waiter), fixture.async(waiter)}
				for range waiters {
					select {
					case <-started:
					case <-time.After(5 * time.Second):
						t.Fatal("concurrent Close did not start")
					}
				}
				for _, result := range waiters {
					select {
					case err := <-result:
						t.Fatalf("concurrent Close returned before cleanup: %v", err)
					case <-time.After(30 * time.Millisecond):
					}
				}
				gate.Release()
				for _, result := range waiters {
					err := receive(t, result)
					if failed && !errors.Is(err, failure) || !failed && err != nil {
						t.Fatalf("concurrent Close lost shared outcome: %v", err)
					}
				}
				err := receive(t, owner)
				if ordinary && (!errors.Is(err, sentinels.NotEnrolled) || fixture.Retryable(err)) {
					t.Fatalf("discovering terminal error = %v", err)
				}
				if failed && !errors.Is(err, failure) {
					t.Fatalf("owner lost cleanup: %v", err)
				}
				for i := 0; i < 3; i++ {
					err := fixture.Close(expired())
					if failed && !errors.Is(err, failure) || !failed && err != nil || errors.Is(err, context.Canceled) {
						t.Fatalf("stable completed cleanup = %v", err)
					}
				}
				if fixture.wire.Count("old", "DELETE", "/v1/session") != 1 {
					t.Fatal("cleanup was retried")
				}
			})
		}
	}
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
func lateBootstrapReply(gate *Gate) Reply {
	reply := bootstrapReply(connectorchat.PinnedMember{MemberID: "mem_test", AuthorityEpoch: 1})
	reply.Status, reply.Gate = 200, gate
	return reply
}
