package claude

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// countingFactory returns room for every call and reports each entry.
type countingFactory struct {
	mu      sync.Mutex
	calls   int
	room    Room
	err     error
	entered chan struct{}
	block   bool
}

func (factory *countingFactory) build(ctx context.Context, _ string) (Room, error) {
	factory.mu.Lock()
	factory.calls++
	room, err, entered, block := factory.room, factory.err, factory.entered, factory.block
	factory.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return room, err
}

func (factory *countingFactory) count() int {
	factory.mu.Lock()
	defer factory.mu.Unlock()
	return factory.calls
}

func byocRoom() *fakeRoom {
	return &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}, connected: true}
}

func connectorState(connector *Connector) (room Room, onboarded, pumping bool) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	return connector.room, connector.onboarded, connector.deliver != nil
}

func TestBYOCInitializedBindsOnceWithoutOnboarding(t *testing.T) {
	factory := &countingFactory{room: byocRoom(), entered: make(chan struct{}, 4)}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector) // sends notifications/initialized
	select {
	case <-factory.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("initialized did not start an early bind")
	}
	connector.earlyWG.Wait()
	if room, onboarded, pumping := connectorState(connector); room == nil || onboarded || pumping {
		t.Fatalf("early bind state: room=%v onboarded=%v pumping=%v", room != nil, onboarded, pumping)
	}
	connector.startEarlyBind() // a repeated initialized notification
	connector.earlyWG.Wait()
	if result := callTool(t, client, "status", map[string]any{}); result.IsError {
		t.Fatalf("first status after early bind = %+v", result)
	}
	if _, onboarded, _ := connectorState(connector); !onboarded {
		t.Fatal("first explicit tool did not onboard")
	}
	if calls := factory.count(); calls != 1 {
		t.Fatalf("factory calls = %d, want 1", calls)
	}
}

func TestManagedConnectorDoesNotBindOnInitialized(t *testing.T) {
	factory := &countingFactory{room: byocRoom()}
	connector, err := NewManagedConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	// A full request round trip orders after the initialized notification.
	if _, err := client.ListTools(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if calls := factory.count(); calls != 0 {
		t.Fatalf("managed connector bound on initialized: %d factory calls", calls)
	}
}

func TestBYOCSessionMessageEarlyBindDeliversBeforeFirstUse(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := &deliveryRoom{fakeRoom: *byocRoom(), store: deliveryFixture()}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	connector.startEarlyBind()
	select {
	case prompt := <-submitter.prompts:
		if !strings.Contains(prompt, testInputID) {
			t.Fatalf("pump submitted an unexpected prompt: %q", prompt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued native-capable work did not progress before first explicit use")
	}
	if _, onboarded, pumping := connectorState(connector); onboarded || !pumping {
		t.Fatalf("after early bind: onboarded=%v pumping=%v", onboarded, pumping)
	}
}

func TestBYOCPullOnlyEarlyBindStartsNoPump(t *testing.T) {
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return byocRoom(), nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	connector.startEarlyBind()
	connector.earlyWG.Wait()
	if room, _, pumping := connectorState(connector); room == nil || pumping {
		t.Fatalf("pull-only early bind: room=%v pumping=%v", room != nil, pumping)
	}
}

func TestBYOCCompatibilityEarlyBindKeepsIdleGateClosed(t *testing.T) {
	submitter := &fakeTerminalSubmitter{}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := &deliveryRoom{fakeRoom: *byocRoom(), store: &fakeDeliveryStore{}}
	connector, err := NewBYOCConnectorWithCompatibility(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	connector.startEarlyBind()
	connector.earlyWG.Wait()
	if _, _, pumping := connectorState(connector); !pumping {
		t.Fatal("compatibility early bind did not start its pump")
	}
	// Without Stop evidence the gate stays closed: a probe submits nothing.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = driver.Execute(cancelled, testInputID, "held")
	var effect *DriverError
	if !errors.As(err, &effect) || effect.Operation != "wait-idle" {
		t.Fatalf("compatibility input was not held for idle evidence: %v", err)
	}
}

func TestBYOCEarlyBindFailureFallsBackToFirstUse(t *testing.T) {
	factory := &countingFactory{err: errors.New("server unavailable\nretry later")}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := &lockedLog{}
	connector.diagnostics = diagnostics
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	connector.startEarlyBind()
	connector.earlyWG.Wait()
	if room, _, _ := connectorState(connector); room != nil {
		t.Fatal("failed early bind left a room")
	}
	if got := diagnostics.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "server unavailable retry later") {
		t.Fatalf("diagnostic = %q, want one sanitized line", got)
	}
	factory.mu.Lock()
	factory.err, factory.room = nil, byocRoom()
	factory.mu.Unlock()
	if _, err := connector.onboardBYOC(); err != nil {
		t.Fatalf("first use after failed early bind: %v", err)
	}
	if calls := factory.count(); calls != 2 {
		t.Fatalf("factory calls = %d, want early attempt plus first use", calls)
	}
}

// Close must cancel a bind blocked in network setup without any external
// release, and leave no room, pump or setup goroutine behind.
func TestCloseCancelsBlockedEarlyBind(t *testing.T) {
	factory := &countingFactory{block: true, entered: make(chan struct{}, 1)}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := &lockedLog{}
	connector.diagnostics = diagnostics
	connector.startEarlyBind()
	<-factory.entered
	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- connector.Close(closeCtx) }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close behind a blocked early bind: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close stayed blocked behind early-bind setup; setup was not cancelled first")
	}
	connector.earlyWG.Wait() // already zero: Close waited for it
	if room, _, pumping := connectorState(connector); room != nil || pumping {
		t.Fatalf("after Close: room=%v pumping=%v", room != nil, pumping)
	}
	if got := diagnostics.String(); got != "" {
		t.Fatalf("shutdown cancellation logged as a startup failure: %q", got)
	}
}

func TestInitializedAfterCloseStartsNothing(t *testing.T) {
	factory := &countingFactory{room: byocRoom()}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	if err := connector.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	connector.startEarlyBind()
	connector.earlyWG.Wait()
	if calls := factory.count(); calls != 0 {
		t.Fatalf("initialized after Close called the factory %d times", calls)
	}
}

func TestEarlyBoundRoomClosesWithConnector(t *testing.T) {
	room := byocRoom()
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	connector.startEarlyBind()
	connector.earlyWG.Wait()
	if err := connector.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	closed := room.closed
	room.mu.Unlock()
	if closed != 1 {
		t.Fatalf("room closed %d times, want 1", closed)
	}
}

func TestConcurrentEarlyBindAndFirstUseShareOneRoomAndPump(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	room := &deliveryRoom{fakeRoom: *byocRoom(), store: &fakeDeliveryStore{}}
	var calls sync.Mutex
	factoryCalls := 0
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		calls.Lock()
		factoryCalls++
		calls.Unlock()
		<-gate
		return room, nil
	}, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	connector.startEarlyBind()
	firstUse := make(chan error, 1)
	go func() {
		_, err := connector.onboardBYOC()
		firstUse <- err
	}()
	close(gate)
	connector.earlyWG.Wait()
	if err := <-firstUse; err != nil {
		t.Fatalf("first use beside early bind: %v", err)
	}
	connector.mu.Lock()
	deliver := connector.deliver
	onboarded := connector.onboarded
	connector.mu.Unlock()
	calls.Lock()
	defer calls.Unlock()
	if factoryCalls != 1 || deliver == nil || !onboarded {
		t.Fatalf("factory calls=%d pumping=%v onboarded=%v", factoryCalls, deliver != nil, onboarded)
	}
}

// A room the early path detaches must not later receive a pump or be marked
// onboarded by a first-use path still holding its pointer.
func TestDetachedRoomCannotStartPumpOrOnboard(t *testing.T) {
	submitter := &fakeTerminalSubmitter{}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := &deliveryRoom{fakeRoom: *byocRoom(), store: &fakeDeliveryStore{}}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	bound, err := connector.bind()
	if err != nil {
		t.Fatal(err)
	}
	connector.mu.Lock()
	connector.room = nil // the early path's guarded cleanup won first
	connector.mu.Unlock()
	if err := connector.startDeliveries(bound); err == nil {
		t.Fatal("detached room started a pump")
	}
	if _, _, pumping := connectorState(connector); pumping {
		t.Fatal("detached room left a pump running")
	}
}

// Pump failure after an early bind detaches only an unchanged, un-onboarded,
// pump-less room; a room an ordinary path already onboarded stays open.
func TestEarlyPumpFailureDetachOnlyWhenUnowned(t *testing.T) {
	submitter := &fakeTerminalSubmitter{}
	for _, onboardedFirst := range []bool{false, true} {
		driver, err := NewSessionMessageDriver(testSessionID, submitter)
		if err != nil {
			t.Fatal(err)
		}
		room := byocRoom() // not a DeliveryStore: pump construction fails
		connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
			func(context.Context, string) (Room, error) { return room, nil }, driver)
		if err != nil {
			t.Fatal(err)
		}
		connector.diagnostics = &lockedLog{}
		if onboardedFirst {
			connector.mu.Lock()
			connector.room, connector.onboarded = room, true
			connector.mu.Unlock()
		}
		connector.earlyBind()
		bound, _, _ := connectorState(connector)
		room.mu.Lock()
		closed := room.closed
		room.mu.Unlock()
		if onboardedFirst && (bound == nil || closed != 0) {
			t.Fatalf("early cleanup closed an onboarded room: bound=%v closed=%d", bound != nil, closed)
		}
		if !onboardedFirst && (bound != nil || closed != 1) {
			t.Fatalf("unusable early room stayed advertised: bound=%v closed=%d", bound != nil, closed)
		}
		_ = connector.Close(context.Background())
	}
}

type lockedLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (log *lockedLog) Write(data []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.buffer.Write(data)
}

func (log *lockedLog) String() string {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.buffer.String()
}

// ackBlockingRoom blocks AcknowledgeInitialInstructions, which onboarding and
// explicit attach call after bind and before their final commit.
type ackBlockingRoom struct {
	*fakeRoom
	entered chan struct{}
	release chan struct{}
}

func (room *ackBlockingRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	room.entered <- struct{}{}
	<-room.release
	return room.fakeRoom.Attachment()
}

// A pull-only profile has no pump, so the final onboarding commit is the only
// guard: a room detached inside that window must not be marked onboarded.
func TestDetachedRoomCannotCompleteOnboardingOrAttach(t *testing.T) {
	paths := map[string]func(*Connector) error{
		"first use": func(connector *Connector) error {
			_, err := connector.onboardBYOC()
			return err
		},
		"explicit attach": func(connector *Connector) error {
			_, _, err := connector.attach(context.Background(), nil, attachInput{})
			return err
		},
	}
	for name, run := range paths {
		t.Run(name, func(t *testing.T) {
			room := &ackBlockingRoom{fakeRoom: byocRoom(), entered: make(chan struct{}), release: make(chan struct{})}
			connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() { result <- run(connector) }()
			<-room.entered
			if err := connector.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			close(room.release)
			if err := <-result; err == nil {
				t.Fatal("onboarding succeeded for a room detached before its final commit")
			}
			if _, onboarded, _ := connectorState(connector); onboarded {
				t.Fatal("detached room was marked onboarded")
			}
		})
	}
}
