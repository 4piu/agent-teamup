package claude

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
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

// P1b containment: MCP initialization alone never enrolls a fresh chat; the
// first Teamup tool attaches, as before C1.
func TestBYOCInitializationDoesNotEnroll(t *testing.T) {
	factory := &countingFactory{room: byocRoom()}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	// A full request round trip orders after initialization completes.
	if _, err := client.ListTools(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if calls := factory.count(); calls != 0 {
		t.Fatalf("initialization enrolled a fresh chat: %d factory calls", calls)
	}
	if result := callTool(t, client, "status", map[string]any{}); result.IsError {
		t.Fatalf("first status = %+v", result)
	}
	if calls := factory.count(); calls != 1 {
		t.Fatalf("first tool factory calls = %d, want 1", calls)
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
	room := &deliveryRoom{fakeRoom: *byocRoom(), wakes: make(chan connectorchat.MailboxWake, 4), generation: 1}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	room.wakes <- testWake(1, 1)
	connector.startEarlyBind()
	select {
	case prompt := <-submitter.prompts:
		if prompt != connectorchat.FormatMailboxSummary(testWake(1, 1).MailboxSummary) {
			t.Fatalf("pump submitted an unexpected prompt: %q", prompt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a wake-up did not reach Claude before first explicit use")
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
	room := &deliveryRoom{fakeRoom: *byocRoom(), wakes: make(chan connectorchat.MailboxWake, 4), generation: 1}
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
	err = driver.Wake(cancelled, "held")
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
	if _, err := connector.readyBYOC(); err != nil {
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
	room := &deliveryRoom{fakeRoom: *byocRoom(), wakes: make(chan connectorchat.MailboxWake, 4), generation: 1}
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
		_, err := connector.readyBYOC()
		firstUse <- err
	}()
	close(gate)
	connector.earlyWG.Wait()
	if err := <-firstUse; err != nil {
		t.Fatalf("first use beside early bind: %v", err)
	}
	connector.mu.Lock()
	deliver := connector.deliver
	bound := connector.room
	connector.mu.Unlock()
	calls.Lock()
	defer calls.Unlock()
	if factoryCalls != 1 || deliver == nil || bound != Room(room) {
		t.Fatalf("factory calls=%d pumping=%v bound=%v", factoryCalls, deliver != nil, bound != nil)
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
	room := &deliveryRoom{fakeRoom: *byocRoom(), wakes: make(chan connectorchat.MailboxWake, 4), generation: 1}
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

// Pump failure after an early bind detaches only an unchanged room with no
// pump; a room whose pump another path already started stays open.
func TestEarlyPumpFailureDetachOnlyWhenUnowned(t *testing.T) {
	submitter := &fakeTerminalSubmitter{}
	for _, pumpedFirst := range []bool{false, true} {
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
		if pumpedFirst {
			connector.mu.Lock()
			connector.room, connector.deliver = room, func() {}
			connector.mu.Unlock()
		}
		connector.earlyBind()
		bound, _, _ := connectorState(connector)
		room.mu.Lock()
		closed := room.closed
		room.mu.Unlock()
		if pumpedFirst && (bound == nil || closed != 0) {
			t.Fatalf("early cleanup closed a room with a running pump: bound=%v closed=%d", bound != nil, closed)
		}
		if !pumpedFirst && (bound != nil || closed != 1) {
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

// ackBlockingRoom blocks AcknowledgeInitialInstructions, which explicit attach
// calls after its readiness commit and before its final currency check.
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

// First use has no step between bind and its final commit, so test the
// guarded commit directly: a room detached by Close cannot become ready.
func TestDetachedRoomCannotBecomeReady(t *testing.T) {
	room := byocRoom()
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	bound, err := connector.bind()
	if err != nil {
		t.Fatal(err)
	}
	if err := connector.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := connector.commitAttachment(bound); err == nil {
		t.Fatal("a room detached by Close was confirmed for use")
	}
}

// Initial channel instructions are presented exactly once, in the first
// successful room-tool result of any kind; hooks and failed calls do not
// consume them.
func TestBYOCFirstToolResultPresentsInitialInstructions(t *testing.T) {
	initial := connectorchat.Instruction{ChannelID: "chn_global", Text: "Be brief.", Revision: 1}
	for _, first := range []string{"status", "send", "acknowledge"} {
		t.Run(first, func(t *testing.T) {
			room := &failOnceRoom{fakeRoom: byocRoom()}
			room.updates = []connectorchat.Instruction{initial}
			connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
			if err != nil {
				t.Fatal(err)
			}
			client := connectTestMCP(t, connector)
			connector.earlyWG.Wait()
			if hook := callTool(t, client, "session_event", map[string]any{"native_subject": testSessionID, "event": "stop"}); hook.IsError {
				t.Fatalf("hook = %+v", hook)
			}
			// A failed call must leave the instructions pending.
			room.failNextSend.Store(true)
			if failed := callTool(t, client, "send", sendArguments("fails")); !failed.IsError {
				t.Fatalf("injected send failure succeeded: %+v", failed)
			}
			arguments := map[string]any{}
			switch first {
			case "send":
				arguments = sendArguments("first")
			case "acknowledge":
				arguments = map[string]any{"through_sequence": 0}
			}
			result := callTool(t, client, first, arguments)
			body, ok := result.StructuredContent.(map[string]any)
			updates, _ := body["instruction_updates"].([]any)
			if result.IsError || !ok || len(updates) != 1 {
				t.Fatalf("first %s result lacks the initial instructions: %+v", first, result.StructuredContent)
			}
			got, _ := updates[0].(map[string]any)
			if got["channel_id"] != initial.ChannelID || got["text"] != initial.Text {
				t.Fatalf("first %s presented %#v, want channel %s text %q", first, got, initial.ChannelID, initial.Text)
			}
			again := callTool(t, client, "send", sendArguments("second"))
			if body, ok := again.StructuredContent.(map[string]any); again.IsError || !ok || body["instruction_updates"] != nil {
				t.Fatalf("instructions repeated on a later result: %+v", again.StructuredContent)
			}
		})
	}
}

// failOnceRoom fails the next Send when asked, to prove failed calls keep
// pending instructions.
type failOnceRoom struct {
	*fakeRoom
	failNextSend atomic.Bool
}

func (room *failOnceRoom) Send(ctx context.Context, request connectorchat.SendRequest) (map[string]any, error) {
	if room.failNextSend.CompareAndSwap(true, false) {
		return nil, errors.New("injected send failure")
	}
	return room.fakeRoom.Send(ctx, request)
}

// stuckSubmitter blocks every submission until released, ignoring
// cancellation, and records the context it was given.
type stuckSubmitter struct {
	entered chan context.Context
	release chan struct{}
	once    sync.Once
}

func (submitter *stuckSubmitter) unblock() { submitter.once.Do(func() { close(submitter.release) }) }

// waitEntered waits, bounded, for the pump to reach the native call.
func (submitter *stuckSubmitter) waitEntered(t *testing.T) context.Context {
	t.Helper()
	select {
	case ctx := <-submitter.entered:
		return ctx
	case <-time.After(5 * time.Second):
		t.Fatal("the pump never reached its native call")
		return nil
	}
}

func (submitter *stuckSubmitter) Submit(ctx context.Context, _ string) error {
	submitter.entered <- ctx
	<-submitter.release
	return nil
}

func stuckPumpConnector(t *testing.T) (*Connector, *deliveryRoom, *stuckSubmitter) {
	t.Helper()
	submitter := &stuckSubmitter{entered: make(chan context.Context, 1), release: make(chan struct{})}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := &deliveryRoom{fakeRoom: *byocRoom(), wakes: seededWakes(), generation: 1}
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	connector.diagnostics = &lockedLog{}
	// Release the fake and drain the pump on every exit path, including a
	// failed assertion, so a mutation cannot leak a stuck goroutine.
	t.Cleanup(func() {
		submitter.unblock()
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
		_ = connector.Close(closeCtx)
		cancelClose()
		drained := make(chan struct{})
		go func() { connector.deliverWG.Wait(); close(drained) }()
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Error("the pump did not drain after release")
		}
	})
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	return connector, room, submitter
}

func closedCount(room *deliveryRoom) int {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.closed
}

// A conversation switch must fence the room before waiting on a pump that may
// never stop, cancel that pump directly, and still return within its bound.
func TestConversationSwitchFencesRoomBeforeStuckPumpWait(t *testing.T) {
	connector, room, submitter := stuckPumpConnector(t)
	pumpCtx := submitter.waitEntered(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := connector.verifyNativeSubject(ctx, otherSessionID)
	if err == nil || !strings.Contains(err.Error(), "cleanup of the previous attachment was incomplete") {
		t.Fatalf("switch with a stuck pump = %v", err)
	}
	if closedCount(room) != 1 {
		t.Fatal("room was not closed before the timed-out pump wait")
	}
	if pumpCtx.Err() == nil {
		t.Fatal("the pump's context was not cancelled")
	}
	if bound, _, _ := connectorState(connector); bound != nil {
		t.Fatal("stale connector kept its room")
	}
	submitter.unblock()
	connector.deliverWG.Wait() // the pump exits once its native call returns
	if _, err := connector.readyBYOC(); err == nil {
		t.Fatal("a stale connector rebound")
	}
}

func TestCloseFencesRoomBeforeStuckPumpWait(t *testing.T) {
	connector, room, submitter := stuckPumpConnector(t)
	pumpCtx := submitter.waitEntered(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := connector.Close(ctx); err == nil || !strings.Contains(err.Error(), "delivery did not stop") {
		t.Fatalf("close with a stuck pump = %v", err)
	}
	if closedCount(room) != 1 || pumpCtx.Err() == nil {
		t.Fatalf("closed=%d pump cancelled=%v", closedCount(room), pumpCtx.Err() != nil)
	}
}

// A switch while bind is stuck in setup cancels that setup without any
// external release and returns within its bound.
func TestConversationSwitchCancelsBlockedSetup(t *testing.T) {
	factory := &countingFactory{block: true, entered: make(chan struct{}, 1)}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, factory.build)
	if err != nil {
		t.Fatal(err)
	}
	connector.diagnostics = &lockedLog{}
	connector.startEarlyBind()
	<-factory.entered
	done := make(chan error, 1)
	go func() { done <- connector.verifyNativeSubject(context.Background(), otherSessionID) }()
	select {
	case err := <-done:
		if err == nil || strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("switch during setup = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("switch stayed blocked behind setup")
	}
	if bound, _, _ := connectorState(connector); bound != nil {
		t.Fatal("cancelled setup left a room")
	}
}
