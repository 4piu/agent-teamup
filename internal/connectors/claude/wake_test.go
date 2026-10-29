package claude

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// deliveryRoom is a room that can receive mailbox wake-ups.
type deliveryRoom struct {
	fakeRoom
	wakes      chan connectorchat.MailboxWake
	generation uint64
}

func (room *deliveryRoom) NextMailboxWake(ctx context.Context) (connectorchat.MailboxWake, error) {
	select {
	case wake := <-room.wakes:
		return wake, nil
	case <-ctx.Done():
		return connectorchat.MailboxWake{}, ctx.Err()
	}
}

func (room *deliveryRoom) IsCurrentSession(generation uint64) bool {
	return generation == room.generation
}

func newDeliveryRoomFor(subject, memberID string) *deliveryRoom {
	return &deliveryRoom{
		fakeRoom: fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: memberID, NativeSubject: subject}, connected: true},
		wakes:    make(chan connectorchat.MailboxWake, 4), generation: 1,
	}
}

func testWake(generation uint64, unread int64) connectorchat.MailboxWake {
	return connectorchat.MailboxWake{Type: "mailbox.wake", Kind: "normal", Reason: "admission", Generation: generation,
		MailboxSummary: connectorchat.MailboxSummary{UnreadTotal: unread, Senders: []connectorchat.MailboxSender{{MemberID: "mem_owner", Label: "Owner"}}}}
}

// summaryWakeRoom answers the passive summary a wake-up re-reads.
type summaryWakeRoom struct {
	*deliveryRoom
	mu      sync.Mutex
	summary connectorchat.MailboxSummary
}

func (room *summaryWakeRoom) MailboxSummary(context.Context) (connectorchat.MailboxSummary, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.summary, nil
}

func (room *summaryWakeRoom) setUnread(unread int64) {
	room.mu.Lock()
	room.summary = connectorchat.MailboxSummary{UnreadTotal: unread}
	room.mu.Unlock()
}

// A wake-up renders the mailbox as it is when submitted and is dropped once
// the agent has read everything it announced.
func TestWakeLoopSubmitsTheCurrentSummaryAndDropsReadMail(t *testing.T) {
	room := &summaryWakeRoom{deliveryRoom: newDeliveryRoomFor(testSessionID, "mem_claude")}
	driver := &fakeNativeDriver{woke: make(chan string, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); runWakes(ctx, room, driver, nil) }()
	room.wakes <- testWake(1, 1)
	expectNoWake(t, driver.woke)
	room.setUnread(3)
	room.wakes <- testWake(1, 1)
	if text := expectWake(t, driver.woke); text != "Teamup: 3 unread. Read inbox." {
		t.Fatalf("wake text = %q", text)
	}
	cancel()
	<-done
}

// fakeNativeDriver records wake-up lines.
type fakeNativeDriver struct {
	mu    sync.Mutex
	texts []string
	woke  chan string
	err   error
}

func (driver *fakeNativeDriver) Wake(_ context.Context, text string) error {
	driver.mu.Lock()
	driver.texts = append(driver.texts, text)
	driver.mu.Unlock()
	if driver.woke != nil {
		driver.woke <- text
	}
	return driver.err
}

func expectWake(t *testing.T, texts <-chan string) string {
	t.Helper()
	select {
	case text := <-texts:
		return text
	case <-time.After(time.Second):
		t.Fatal("no wake-up reached Claude")
		return ""
	}
}

func expectNoWake(t *testing.T, texts <-chan string) {
	t.Helper()
	select {
	case text := <-texts:
		t.Fatalf("unexpected wake-up %q", text)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestWakeLoopSubmitsTheSummaryLineAndDropsStaleSessions(t *testing.T) {
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	driver := &fakeNativeDriver{woke: make(chan string, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); runWakes(ctx, room, driver, nil) }()
	room.wakes <- testWake(0, 5) // from a replaced session
	room.wakes <- testWake(1, 2)
	if text := expectWake(t, driver.woke); text != connectorchat.FormatMailboxSummary(testWake(1, 2).MailboxSummary) {
		t.Fatalf("wake text = %q", text)
	}
	expectNoWake(t, driver.woke)
	cancel()
	<-done
}

func TestManagedDriverWakesOnlyAfterExactAttachment(t *testing.T) {
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	driver := &fakeNativeDriver{woke: make(chan string, 1)}
	connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	room.wakes <- testWake(1, 1)
	expectNoWake(t, driver.woke)
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	expectWake(t, driver.woke)
}

func TestManagedDriverRequiresWakeCapableRoom(t *testing.T) {
	connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) {
			return &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}, nil
		}, &fakeNativeDriver{})
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if result := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); !result.IsError {
		t.Fatalf("attach unexpectedly succeeded: %+v", result)
	}
}

// The terminal compatibility route types only into an idle Claude; a
// lifecycle hook can be the first Teamup interaction that starts waking.
func TestBYOCCompatibilityWakeWaitsForIdle(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	connector, err := NewBYOCConnectorWithCompatibility(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if busy := callTool(t, client, "session_event", map[string]any{"native_subject": testSessionID, "event": "user_prompt_submit"}); busy.IsError {
		t.Fatalf("busy hook = %+v", busy)
	}
	room.wakes <- testWake(1, 1)
	expectNoWake(t, submitter.prompts)
	if idle := callTool(t, client, "session_event", map[string]any{"native_subject": testSessionID, "event": "stop"}); idle.IsError {
		t.Fatalf("idle hook = %+v", idle)
	}
	if text := expectWake(t, submitter.prompts); text != connectorchat.FormatMailboxSummary(testWake(1, 1).MailboxSummary) {
		t.Fatalf("terminal text = %q", text)
	}
}

func TestBYOCSessionMessageWakesDuringActiveTurn(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	connector, err := NewBYOCConnectorWithSessionMessage(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if working := callTool(t, client, "session_event", map[string]any{"native_subject": testSessionID, "event": "user_prompt_submit"}); working.IsError {
		t.Fatalf("working hook = %+v", working)
	}
	room.wakes <- testWake(1, 3)
	expectWake(t, submitter.prompts)
}

func TestSessionMessageSelectsContentOnlyWhenIdle(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 2)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	prompt := connectorchat.WakePrompt{Summary: "short", Content: "complete content"}
	if err := driver.WakePrompt(context.Background(), prompt); err != nil {
		t.Fatal(err)
	}
	if got := <-submitter.prompts; !strings.HasPrefix(got, "short (wake ") {
		t.Fatalf("busy wake = %q", got)
	}
	driver.SetIdle(true)
	if err := driver.WakePrompt(context.Background(), prompt); err != nil {
		t.Fatal(err)
	}
	if got := <-submitter.prompts; !strings.HasPrefix(got, "complete content (wake ") {
		t.Fatalf("idle wake = %q", got)
	}
}

// Claude Code drops a peer message identical to the same sender's previous
// one within 30 s, so two wake-ups for the same mailbox state must differ on
// the socket route. The terminal route types into Claude and stays plain.
func TestSessionMessageWakeLinesNeverRepeat(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 3)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	line := connectorchat.FormatMailboxSummary(testWake(1, 1).MailboxSummary)
	seen := map[string]bool{}
	for range 3 {
		if err := driver.Wake(context.Background(), line); err != nil {
			t.Fatal(err)
		}
		sent := <-submitter.prompts
		if !strings.HasPrefix(sent, line+" (wake ") || seen[sent] {
			t.Fatalf("socket wake-up %q repeats or lost the mailbox line", sent)
		}
		seen[sent] = true
	}
	other, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Wake(context.Background(), line); err != nil {
		t.Fatal(err)
	}
	if sent := <-submitter.prompts; seen[sent] {
		t.Fatalf("a new driver in the same process repeated %q", sent)
	}
	terminal, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	terminal.SetIdle(true)
	if err := terminal.Wake(context.Background(), line); err != nil {
		t.Fatal(err)
	}
	if sent := <-submitter.prompts; sent != line {
		t.Fatalf("terminal wake-up = %q, want the plain line", sent)
	}
}

// A write whose outcome is unknown is not retried; the next wake-up is a new
// submission with its own number, so it cannot repeat the uncertain one.
func TestSessionMessageWakeAfterUncertainWriteIsDistinct(t *testing.T) {
	submitter := &fakeTerminalSubmitter{err: &DriverError{Operation: "flush-message", OutcomeUnknown: true}}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	line := connectorchat.FormatMailboxSummary(testWake(1, 1).MailboxSummary)
	if err := driver.Wake(context.Background(), line); err == nil {
		t.Fatal("an uncertain write reported success")
	}
	submitter.err = nil
	if err := driver.Wake(context.Background(), line); err != nil {
		t.Fatal(err)
	}
	if len(submitter.submitted) != 2 || submitter.submitted[0] == submitter.submitted[1] {
		t.Fatalf("submissions = %q", submitter.submitted)
	}
}

// seededWakes holds one pending wake-up of the current session, as a room
// with unread mail would after attachment.
func seededWakes() chan connectorchat.MailboxWake {
	wakes := make(chan connectorchat.MailboxWake, 4)
	wakes <- testWake(1, 1)
	return wakes
}

// retiringWakeSource retires its session while the summary read is in flight.
type retiringWakeSource struct {
	current, delivered bool
}

func (source *retiringWakeSource) NextMailboxWake(context.Context) (connectorchat.MailboxWake, error) {
	if source.delivered {
		return connectorchat.MailboxWake{}, context.Canceled
	}
	source.delivered = true
	return testWake(1, 1), nil
}

func (source *retiringWakeSource) IsCurrentSession(uint64) bool { return source.current }

func (source *retiringWakeSource) MailboxSummary(context.Context) (connectorchat.MailboxSummary, error) {
	source.current = false
	return connectorchat.MailboxSummary{UnreadTotal: 1}, nil
}

func TestWakeRetiredDuringSummaryNeverSubmits(t *testing.T) {
	driver := &fakeNativeDriver{}
	runWakes(context.Background(), &retiringWakeSource{current: true}, driver, nil)
	if len(driver.texts) != 0 {
		t.Fatalf("retired session submitted a wake-up: %q", driver.texts)
	}
}

type finalFenceRetiringWakeSource struct{ *retiringWakeSource }

func (*finalFenceRetiringWakeSource) MailboxSummary(context.Context) (connectorchat.MailboxSummary, error) {
	return connectorchat.MailboxSummary{UnreadTotal: 1}, nil
}

func (source *finalFenceRetiringWakeSource) DeliveryFenceState(context.Context) (string, error) {
	source.current = false
	return "released", nil
}

func TestWakeRetiredDuringFinalFenceReadNeverSubmits(t *testing.T) {
	driver := &fakeNativeDriver{}
	source := &finalFenceRetiringWakeSource{retiringWakeSource: &retiringWakeSource{current: true}}
	runWakes(context.Background(), source, driver, nil)
	if len(driver.texts) != 0 {
		t.Fatalf("retired session submitted after final fence read: %q", driver.texts)
	}
}

// A driver that answers but does not queue the wake-up (a failed native
// controller answers native_not_executed) is an error, not a silent success.
func TestDriverWakeReportsARefusedWakeUp(t *testing.T) {
	path, requests, closeServer := startDriverServer(t, func(request map[string]any) DriverResponse {
		return DriverResponse{
			Version: driverProtocolVersion, InputID: request["input_id"].(string),
			CommandUUID: request["command_uuid"].(string), NativeSessionID: request["native_session_id"].(string),
			Outcome: "failed", Code: "native_not_executed", Summary: "Claude rejected the delivery before native execution",
		}
	})
	defer closeServer()
	client, err := NewDriverClient(path, testBindingID, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	err = client.Wake(context.Background(), "Teamup: 1 unread. Read inbox.")
	<-requests
	var refused *wakeRefusedError
	if !errors.As(err, &refused) || wakeFailure(err) != "failed:native_not_executed" {
		t.Fatalf("refused wake-up error = %v", err)
	}
}

// refusingWakeTarget fails every wake-up with one error.
type refusingWakeTarget struct {
	mu    sync.Mutex
	calls int
	err   error
	tried chan struct{}
}

func (target *refusingWakeTarget) Wake(context.Context, string) error {
	target.mu.Lock()
	target.calls++
	target.mu.Unlock()
	target.tried <- struct{}{}
	return target.err
}

// Each failed wake-up is tried once and reported once; nothing retries it.
// Only a definite refusal says the wake-up was not queued; a lost answer is
// reported as uncertain, because Claude may have queued it.
func TestFailedWakeUpIsReportedOnceAndNotRetried(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"refused": {
			err:  &wakeRefusedError{outcome: "failed", code: "native_not_executed"},
			want: "teamup: a Claude wake-up was not queued (failed:native_not_executed); the mail stays unread\n",
		},
		"driver unreachable": {
			err:  &DriverError{Operation: "connect", DefiniteNoEffect: true},
			want: "teamup: a Claude wake-up was not queued (driver_error:connect); the mail stays unread\n",
		},
		"outcome unknown": {
			err:  &wakeRefusedError{outcome: "outcome_unknown", code: "native_outcome_unknown"},
			want: "teamup: a Claude wake-up may not have been queued (outcome unknown: outcome_unknown:native_outcome_unknown)\n",
		},
		"answer lost": {
			err:  &DriverError{Operation: "read", OutcomeUnknown: true},
			want: "teamup: a Claude wake-up may not have been queued (outcome unknown: driver_error:read)\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			room := newDeliveryRoomFor(testSessionID, "mem_claude")
			target := &refusingWakeTarget{err: test.err, tried: make(chan struct{}, 4)}
			var diagnostics lockedBuffer
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); runWakes(ctx, room, target, &diagnostics) }()
			for range 2 {
				room.wakes <- testWake(1, 1)
				select {
				case <-target.tried:
				case <-time.After(5 * time.Second):
					t.Fatal("wake-up was not tried")
				}
			}
			select {
			case <-target.tried:
				t.Fatal("a failed wake-up was retried")
			case <-time.After(200 * time.Millisecond):
			}
			cancel()
			<-done
			if got := diagnostics.String(); got != test.want+test.want || target.calls != 2 {
				t.Fatalf("diagnostics = %q after %d attempts", got, target.calls)
			}
		})
	}
}

type lockedBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.text.Write(data)
}

func (buffer *lockedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.text.String()
}

func (source *retiringWakeSource) OwnMember() connectorchat.Member {
	return connectorchat.Member{Membership: "active"}
}
func (source *finalFenceRetiringWakeSource) OwnMember() connectorchat.Member {
	source.current = false
	return connectorchat.Member{Membership: "active"}
}
