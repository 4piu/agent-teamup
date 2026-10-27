package manager

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const ownService = "svc_00000000000000000000000000"

// fakeEvents is the room's event stream: a test pushes events and cursor
// moves, and ends or breaks the stream.
type fakeEvents struct {
	mu       sync.Mutex
	feed     chan func(handle func(teamup.Event), progress func(int64)) error
	opened   []int64
	openedCh chan int64
}

func newFakeEvents() *fakeEvents {
	return &fakeEvents{feed: make(chan func(func(teamup.Event), func(int64)) error, 16), openedCh: make(chan int64, 16)}
}

func (f *fakeEvents) WatchEvents(ctx context.Context, after int64, handle func(teamup.Event), progress func(int64)) (int64, error) {
	f.mu.Lock()
	f.opened = append(f.opened, after)
	f.mu.Unlock()
	f.openedCh <- after
	cursor := after
	for {
		select {
		case <-ctx.Done():
			return cursor, ctx.Err()
		case step := <-f.feed:
			if err := step(handle, func(c int64) { cursor = c; progress(c) }); err != nil {
				return cursor, err
			}
		}
	}
}

func (f *fakeEvents) push(event teamup.Event) {
	f.feed <- func(handle func(teamup.Event), progress func(int64)) error {
		handle(event)
		progress(event.Sequence)
		return nil
	}
}

func (f *fakeEvents) advance(cursor int64) {
	f.feed <- func(_ func(teamup.Event), progress func(int64)) error { progress(cursor); return nil }
}

func (f *fakeEvents) fail(err error) {
	f.feed <- func(func(teamup.Event), func(int64)) error { return err }
}

func (client *fakeServiceContextClient) set(value teamup.ServiceContext) {
	client.mu.Lock()
	client.value, client.err = value, nil
	client.mu.Unlock()
}

func (client *fakeServiceContextClient) callCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.calls
}

func configContext(revision string, sequence int64, templates string) teamup.ServiceContext {
	value := templatesContext(revision, templates)
	value.ServiceID = ownService
	value.Config.Sequence = sequence
	return value
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fastModel(model string) string {
	return `{"fast":{"adapter":"codex-app-server","model":"` + model + `","reasoning_effort":"low"}}`
}

func startWatch(t *testing.T) (*NativeManager, *fakeServiceContextClient, *fakeEvents, context.CancelFunc) {
	t.Helper()
	manager, _, _ := nativeManagerFixture(t)
	client := &fakeServiceContextClient{value: configContext("aaaaaaaaaaaa", 100, fastModel("gpt-x"))}
	manager.SetServiceContextClient(client)
	events := newFakeEvents()
	manager.watchBackoff = func(int) time.Duration { return time.Millisecond }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = manager.WatchConfig(ctx, events); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case after := <-events.openedCh:
		if after != 100 {
			t.Fatalf("the stream opened after %d, want the context's sequence 100", after)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher never opened the event stream")
	}
	return manager, client, events, cancel
}

// The service learns of a template change from the config.changed addressed
// to it, with no Create involved: the cache follows the event.
func TestConfigChangedAddressedToTheServiceUpdatesTheTemplates(t *testing.T) {
	manager, client, events, _ := startWatch(t)
	eventually(t, "the starting templates", func() bool { m, _ := templateModel(t, manager, "fast"); return m == "gpt-x" })
	calls := client.callCount()

	client.set(configContext("bbbbbbbbbbbb", 101, fastModel("gpt-y")))
	events.push(teamup.Event{Sequence: 101, EventType: "config.changed", TargetServiceID: ownService})
	eventually(t, "the new template", func() bool { m, _ := templateModel(t, manager, "fast"); return m == "gpt-y" })

	// Events for another service, for no service, or of another kind change nothing and cost no fetch.
	calls = client.callCount()
	client.set(configContext("cccccccccccc", 105, fastModel("gpt-z")))
	events.push(teamup.Event{Sequence: 102, EventType: "config.changed", TargetServiceID: "svc_00000000000000000000000004"})
	events.push(teamup.Event{Sequence: 103, EventType: "config.changed"})
	events.push(teamup.Event{Sequence: 104, EventType: "message.accepted", TargetServiceID: ownService})
	events.advance(105)
	eventually(t, "the cursor to reach 105", func() bool { return manager.configCursor() >= 105 })
	if m, _ := templateModel(t, manager, "fast"); m != "gpt-y" || client.callCount() != calls {
		t.Fatalf("an event not addressed to this service was acted on: model %q, fetches %d -> %d", m, calls, client.callCount())
	}
}

// A refresh that fails leaves the old templates in place but never silently:
// the manager reports the configuration as not applied until one succeeds.
func TestAFailedRefreshIsReportedUntilOneSucceeds(t *testing.T) {
	manager, client, events, _ := startWatch(t)
	eventually(t, "the starting templates", func() bool { m, _ := templateModel(t, manager, "fast"); return m == "gpt-x" })

	client.set(configContext("bbbbbbbbbbbb", 101, `{"fast":{"adapter":"codex-app-server","bogus":true}}`))
	events.push(teamup.Event{Sequence: 101, EventType: "config.changed", TargetServiceID: ownService})
	eventually(t, "the failure to be recorded", func() bool { return manager.configNotApplied() != nil })
	if m, _ := templateModel(t, manager, "fast"); m != "gpt-x" {
		t.Fatalf("the unusable set replaced the templates: %q", m)
	}
	if err := manager.awaitConfig(context.Background(), 101); err == nil {
		t.Fatal("a Create was allowed against a configuration that was not applied")
	}

	client.set(configContext("cccccccccccc", 102, fastModel("gpt-z")))
	events.push(teamup.Event{Sequence: 102, EventType: "config.changed", TargetServiceID: ownService})
	eventually(t, "recovery", func() bool { return manager.configNotApplied() == nil })
	if m, _ := templateModel(t, manager, "fast"); m != "gpt-z" {
		t.Fatalf("model after recovery = %q", m)
	}
	if err := manager.awaitConfig(context.Background(), 102); err != nil {
		t.Fatalf("Create refused after recovery: %v", err)
	}
}

// A Create waits for the stream to reach the command's own sequence, so a
// change committed before the command is applied before the command runs.
func TestACreateWaitsForTheStreamToReachItsCommand(t *testing.T) {
	manager, client, events, _ := startWatch(t)
	eventually(t, "the starting templates", func() bool { m, _ := templateModel(t, manager, "fast"); return m == "gpt-x" })

	client.set(configContext("bbbbbbbbbbbb", 101, fastModel("gpt-y")))
	released := make(chan error, 1)
	go func() { released <- manager.awaitConfig(context.Background(), 101) }()
	select {
	case err := <-released:
		t.Fatalf("Create did not wait for the stream: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	events.push(teamup.Event{Sequence: 101, EventType: "config.changed", TargetServiceID: ownService})
	select {
	case err := <-released:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Create never released")
	}
	if m, _ := templateModel(t, manager, "fast"); m != "gpt-y" {
		t.Fatalf("Create ran before the change was applied: %q", m)
	}
	// A stream that never gets there fails the Create instead of guessing.
	manager.configWait = 20 * time.Millisecond
	if err := manager.awaitConfig(context.Background(), 5000); err == nil {
		t.Fatal("a Create ran without the stream confirming the configuration")
	}
}

// After the stream breaks, the watcher reconnects from the cursor it reached
// and refreshes once, so a change made while it was away is not missed.
func TestTheWatcherReconnectsFromItsCursorAndRefreshes(t *testing.T) {
	manager, client, events, _ := startWatch(t)
	eventually(t, "the starting templates", func() bool { m, _ := templateModel(t, manager, "fast"); return m == "gpt-x" })
	events.advance(120)
	eventually(t, "the cursor", func() bool { return manager.configCursor() == 120 })

	client.set(configContext("bbbbbbbbbbbb", 130, fastModel("gpt-y")))
	events.fail(errors.New("connection reset"))
	select {
	case after := <-events.openedCh:
		if after != 120 {
			t.Fatalf("reconnected after %d, want 120", after)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher did not reconnect")
	}
	eventually(t, "the change made while disconnected", func() bool { m, _ := templateModel(t, manager, "fast"); return m == "gpt-y" })
}

// With nothing to watch (a room that offers no configuration) the watcher
// returns at once and Creates are never held.
func TestNoWatcherMeansNoWait(t *testing.T) {
	manager, _, _ := nativeManagerFixture(t)
	if err := manager.awaitConfig(context.Background(), 1<<40); err != nil {
		t.Fatal(err)
	}
}
