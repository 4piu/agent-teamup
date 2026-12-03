package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
)

// ownerRoom adds a permanent fence and observable cleanup to the fake room.
type ownerRoom struct {
	*persistentFakeRoom
	ensure   func() error // optional live-check behaviour
	mu       sync.Mutex
	fence    chan struct{}
	once     sync.Once
	cause    error
	closes   int
	closeErr error
	delivery localroom.DeliveryPort
}

func newOwnerRoom(member string, instructions []connectorchat.Instruction) *ownerRoom {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID,
		ChannelIDs: []string{testChannelID}, Instructions: instructions})
	return &ownerRoom{persistentFakeRoom: room, fence: make(chan struct{})}
}

func (r *ownerRoom) Fenced() <-chan struct{} { return r.fence }
func (r *ownerRoom) StartDelivery(port localroom.DeliveryPort) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivery = port
	return nil
}
func (r *ownerRoom) TerminalCause() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cause
}
func (r *ownerRoom) fenceWith(cause error) {
	r.once.Do(func() {
		r.mu.Lock()
		r.cause = cause
		r.mu.Unlock()
		close(r.fence)
	})
}
func (r *ownerRoom) Close(context.Context) error {
	r.mu.Lock()
	r.closes++
	err := r.closeErr
	r.mu.Unlock()
	r.fenceWith(nil)
	return err
}
func (r *ownerRoom) closeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closes
}
func (r *ownerRoom) EnsureConnected(context.Context) error {
	if r.ensure != nil {
		return r.ensure()
	}
	return nil
}
func (*ownerRoom) Snapshot(context.Context) (map[string]any, error) {
	return map[string]any{"through_sequence": json.Number("0")}, nil
}

type ownerFixture struct {
	mu           sync.Mutex
	enrolled     bool
	builds       int
	enrolls      []string
	rooms        []*ownerRoom
	instructions []connectorchat.Instruction
	outcome      localroom.JoinOutcome
	buildHook    func(setup context.Context, attempt int) error
	nextRoom     func() *ownerRoom
}

var initialInstructions = []connectorchat.Instruction{{ChannelID: testChannelID, Text: "coordinate", Revision: 1}}

func newOwnerFixture(t *testing.T, enrolled bool) (*byocOwner, *ownerFixture) {
	t.Helper()
	fixture := &ownerFixture{enrolled: enrolled, instructions: initialInstructions, outcome: localroom.JoinEnrolled}
	owner := newBYOCOwner(context.Background(), testSessionID, fixture.build, fixture.enroll)
	owner.backoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := owner.Close(ctx); errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("owner cleanup did not finish: %v", err)
		}
	})
	return owner, fixture
}

func (f *ownerFixture) build(setup, _ context.Context) (ownedRoom, error) {
	f.mu.Lock()
	f.builds++
	attempt, hook := f.builds, f.buildHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(setup, attempt); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.enrolled {
		return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
	}
	room := newOwnerRoom("mem_00000000000000000000000004", append([]connectorchat.Instruction(nil), f.instructions...))
	if f.nextRoom != nil {
		room = f.nextRoom()
	}
	f.rooms = append(f.rooms, room)
	return room, nil
}

func (f *ownerFixture) enroll(_ context.Context, key string) (localroom.JoinResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enrolls = append(f.enrolls, key)
	if f.outcome == localroom.JoinEnrolled {
		f.enrolled = true
	}
	return localroom.JoinResult{Outcome: f.outcome, MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1, EnrollmentRevision: 1}, nil
}

func (f *ownerFixture) buildCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.builds
}

func (f *ownerFixture) room(i int) *ownerRoom {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rooms[i]
}

// ownerCall runs a private bridge method with a structured result.
func ownerCall(t *testing.T, owner *byocOwner, method, payload string) (map[string]any, error) {
	t.Helper()
	value, err := owner.dispatch(context.Background(), method, json.RawMessage(payload))
	if err != nil {
		return nil, err
	}
	result, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s returned %T", method, value)
	}
	return result, nil
}

// ownerText runs a model-facing tool, whose result is rendered text.
func ownerText(t *testing.T, owner *byocOwner, method, payload string) (string, error) {
	t.Helper()
	value, err := owner.dispatch(context.Background(), method, json.RawMessage(payload))
	if err != nil {
		return "", err
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s returned %T, want rendered text", method, value)
	}
	return text, nil
}

func mustJoin(t *testing.T, owner *byocOwner, key string) map[string]any {
	t.Helper()
	value, err := ownerCall(t, owner, "chat.join", `{"idempotency_key":"`+key+`"}`)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	return value
}

func waitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func waitRetired(t *testing.T, owner *byocOwner) {
	t.Helper()
	waitFor(t, "retirement", func() bool { owner.mu.Lock(); defer owner.mu.Unlock(); return owner.active == nil })
}

const sendPayload = `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000008"],"text":"hi"}`

// An unjoined bridge serves its private channel without creating a member:
// hooks and signals never attach, and a room tool explains join after one
// lookup, which is then cached.
func TestOwnerUnjoinedIsQuietUntilExplicitJoin(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	for _, call := range []struct{ method, payload string }{
		{"bridge.ping", `{}`}, {"chat.onboard", `{}`}, {"chat.instruction_updates", `{}`}, {"session.signal", `{"kind":"working"}`},
	} {
		value, err := ownerCall(t, owner, call.method, call.payload)
		if err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
		if call.method == "chat.onboard" && (value["attached"] != false || !strings.Contains(value["hint"].(string), "join")) {
			t.Fatalf("onboard = %v", value)
		}
	}
	if fixture.buildCount() != 0 {
		t.Fatal("a quiet path attached to core")
	}
	for i := 0; i < 2; i++ {
		_, err := owner.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
		if !errors.Is(err, localroom.ErrNotEnrolled) || !strings.Contains(err.Error(), "join") {
			t.Fatalf("unjoined status = %v", err)
		}
	}
	if fixture.buildCount() != 1 {
		t.Fatalf("refusal not cached: builds=%d", fixture.buildCount())
	}
	value := mustJoin(t, owner, "j1")
	if value["outcome"] != "joined_ready" || value["access"] != "push" || value["presence_scope"] != "extension_instance" || value["member_id"] != "mem_00000000000000000000000004" {
		t.Fatalf("join = %v", value)
	}
	if sent, err := ownerText(t, owner, "chat.send", sendPayload); err != nil || !strings.Contains(sent, `"message_id":"msg_test"`) {
		t.Fatalf("send after join: %q %v", sent, err)
	}
}

// A refused startup lookup is not retried; an enrolled one attaches once.
func TestOwnerStartupNeverRetriesARefusal(t *testing.T) {
	unjoined, fixture := newOwnerFixture(t, false)
	unjoined.start()
	waitFor(t, "the startup lookup", func() bool { return fixture.buildCount() == 1 })
	time.Sleep(30 * time.Millisecond)
	if fixture.buildCount() != 1 {
		t.Fatal("startup lookup was retried")
	}

	enrolled, joined := newOwnerFixture(t, true)
	enrolled.start()
	waitFor(t, "automatic reattach", func() bool {
		enrolled.mu.Lock()
		defer enrolled.mu.Unlock()
		return enrolled.active != nil
	})
	if joined.buildCount() != 1 || len(joined.enrolls) != 0 {
		t.Fatal("startup reattach enrolled or retried")
	}
}

func TestOwnerJoinValidatesInputBeforeEnrollment(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	for _, payload := range []string{
		`{"idempotency_key":"bad key"}`,
		`{"idempotency_key":"j1","session_id":"ses_someoneelse0123456789"}`,
		`{"idempotency_key":"j1","extra":true}`,
	} {
		if _, err := ownerCall(t, owner, "chat.join", payload); err == nil {
			t.Fatalf("join %s accepted", payload)
		}
	}
	if len(fixture.enrolls) != 0 {
		t.Fatal("an invalid join reached enrollment")
	}
	value, err := ownerCall(t, owner, "chat.join", `{"idempotency_key":"j1","session_id":null}`)
	if err != nil || value["outcome"] != "joined_ready" {
		t.Fatalf("join with null session_id = %v, %v", value, err)
	}
	if _, err := ownerCall(t, owner, "chat.join", `{"idempotency_key":"j2","session_id":"`+testSessionID+`"}`); err != nil {
		t.Fatalf("join with the exact session_id = %v", err)
	}
}

func TestOwnerJoinReportsRefusedOutcomesWithoutAttaching(t *testing.T) {
	for _, outcome := range []localroom.JoinOutcome{localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned} {
		owner, fixture := newOwnerFixture(t, false)
		fixture.outcome = outcome
		value := mustJoin(t, owner, "j1")
		if value["outcome"] != string(outcome) || fixture.buildCount() != 0 {
			t.Fatalf("%s join = %v builds=%d", outcome, value, fixture.buildCount())
		}
	}
}

// Instructions are presented once by the first successful result, survive a
// room replacement without repeating, and later changes are presented once.
func TestOwnerPresentsInstructionsOnceAcrossReplacement(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	first, err := ownerText(t, owner, "chat.send", sendPayload)
	if err != nil || !strings.Contains(first, `"text":"coordinate"`) {
		t.Fatalf("first result = %q, %v", first, err)
	}
	if second, _ := ownerText(t, owner, "chat.send", sendPayload); strings.Contains(second, "coordinate") {
		t.Fatal("instructions repeated")
	}
	fixture.room(0).fenceWith(nil) // transport loss: a fresh room with the same settings
	waitRetired(t, owner)
	if again, err := ownerText(t, owner, "chat.send", sendPayload); err != nil || strings.Contains(again, "coordinate") {
		t.Fatalf("after replacement = %q, %v", again, err)
	}
	fixture.mu.Lock()
	fixture.instructions = []connectorchat.Instruction{{ChannelID: testChannelID, Text: "new rules", Revision: 2}}
	fixture.mu.Unlock()
	fixture.room(1).fenceWith(nil)
	waitRetired(t, owner)
	if changed, err := ownerText(t, owner, "chat.send", sendPayload); err != nil || !strings.Contains(changed, `"text":"new rules"`) {
		t.Fatalf("changed instructions = %q, %v", changed, err)
	}
	if updates, _ := ownerCall(t, owner, "chat.instruction_updates", `{}`); updates["changed"] != true {
		t.Fatalf("a changed setting was not flagged for the next prompt: %v", updates)
	}
}

// Private calls and hooks never consume pending instructions; a change too
// large for the result budget stays pending and the result says so.
func TestOwnerPresentationIsNotConsumedByPrivateOrOversizedResults(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	if _, err := ownerText(t, owner, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"chat.onboard", "chat.instruction_updates", "bridge.ping"} {
		if _, err := ownerCall(t, owner, method, `{}`); err != nil {
			t.Fatal(err)
		}
	}
	fixture.mu.Lock()
	fixture.instructions = []connectorchat.Instruction{{ChannelID: testChannelID, Text: strings.Repeat("x", int(settings.Defaults().MaxToolResultBytes)), Revision: 2}}
	fixture.mu.Unlock()
	fixture.room(0).fenceWith(nil)
	waitRetired(t, owner)
	value, err := ownerText(t, owner, "chat.send", sendPayload)
	if err != nil || !strings.Contains(value, `"message_id":"msg_test"`) || strings.Contains(value, "xxxx") || !strings.Contains(value, "read_instructions") {
		t.Fatalf("oversized presentation changed the send: %q, %v", value, err)
	}
	owner.mu.Lock()
	pending := owner.presentation.pendingList()
	owner.mu.Unlock()
	if len(pending) != 1 || pending[0].Revision != 2 {
		t.Fatalf("an oversized update was dropped instead of kept pending: %v", pending)
	}
}

// A dismissal fences the attachment: its wake-ups stop, the cause is cached,
// and only an explicit join attaches a fresh room.
func TestOwnerFenceStopsWakesAndOnlyJoinReattaches(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	mustJoin(t, owner, "j1")
	owner.mu.Lock()
	first := owner.active
	owner.mu.Unlock()
	fixture.room(0).fenceWith(localroom.ErrMemberDismissed)
	waitFor(t, "retirement", func() bool { return fixture.room(0).closeCount() == 1 })
	select {
	case <-first.done:
	case <-time.After(5 * time.Second):
		t.Fatal("retirement never finished")
	}
	select {
	case <-first.room.Fenced():
	default:
		t.Fatal("a fenced attachment kept its wake-ups running")
	}
	builds := fixture.buildCount()
	if _, err := owner.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`)); !errors.Is(err, localroom.ErrMemberDismissed) {
		t.Fatalf("status after dismissal = %v", err)
	}
	if fixture.buildCount() != builds {
		t.Fatal("a cached dismissal reached core again")
	}
	if value := mustJoin(t, owner, "j2"); value["outcome"] != "joined_ready" || fixture.buildCount() != builds+1 {
		t.Fatalf("rejoin = %v", value)
	}
}

// Mailbox tools return rendered text; reading acknowledges nothing;
// acknowledge sends exactly the submitted IDs; invalid input never attaches.
func TestOwnerMailboxToolsRenderTextAndReportSeen(t *testing.T) {
	const messageID = "msg_00000000000000000000000040"
	owner, fixture := newOwnerFixture(t, true)
	for _, call := range []struct{ method, payload string }{
		{"chat.acknowledge", `{"ids":[]}`}, {"chat.acknowledge", `{"through_sequence":1}`}, {"chat.inbox", `{"at_or_before_sequence":3}`},
		{"chat.message", `{}`}, {"chat.status", `{"extra":true}`}, {"chat.send", `{"unknown":1}`}, {"chat.native_prompt", `{}`},
	} {
		if _, err := owner.dispatch(context.Background(), call.method, json.RawMessage(call.payload)); err == nil {
			t.Fatalf("%s %s accepted", call.method, call.payload)
		}
	}
	if fixture.buildCount() != 0 {
		t.Fatalf("invalid input attached: builds=%d", fixture.buildCount())
	}
	fixture.nextRoom = func() *ownerRoom {
		room := newOwnerRoom("mem_00000000000000000000000004", initialInstructions)
		room.inbox = []map[string]any{inboxMessage(messageID)}
		return room
	}
	inbox, err := ownerText(t, owner, "chat.inbox", `{}`)
	if err != nil || !strings.Contains(inbox, messageID) || !strings.Contains(inbox, `Review <this> & "that".`) {
		t.Fatalf("inbox = %q, %v", inbox, err)
	}
	if message, err := ownerText(t, owner, "chat.message", `{"id":"`+messageID+`"}`); err != nil || !strings.Contains(message, `Review <this> & "that".`) {
		t.Fatalf("message = %q, %v", message, err)
	}
	room := fixture.room(0)
	room.mu.Lock()
	read := len(room.acknowledged)
	room.mu.Unlock()
	if read != 0 {
		t.Fatal("reading acknowledged an entry")
	}
	room.mu.Lock()
	seen := append([]string(nil), room.seen...)
	room.mu.Unlock()
	if len(seen) != 2 || seen[0] != messageID || seen[1] != messageID {
		t.Fatalf("whole inbox and message presentations did not report Seen: %v", seen)
	}

}

// Close cancels in-flight setup before it waits, and a room returned after
// the cancellation is closed once rather than installed.
func TestOwnerCloseCancelsSetupAndClosesLateRoomOnce(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	entered := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fixture.buildHook = func(setup context.Context, _ int) error {
		close(entered)
		select {
		case <-setup.Done():
		case <-release:
		}
		return nil // returns a room anyway, as a late completion would
	}
	result := make(chan error, 1)
	go func() {
		_, err := owner.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("setup never started")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := owner.Close(ctx); err != nil {
		t.Fatalf("close = %v", err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("a status call succeeded on a closed bridge")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight call never finished")
	}
	if late := fixture.room(0); late.closeCount() != 1 {
		t.Fatalf("late room closes = %d", late.closeCount())
	}
	owner.mu.Lock()
	active := owner.active
	owner.mu.Unlock()
	if active != nil {
		t.Fatal("a late room was installed")
	}
}

func TestOwnerRepeatedCloseKeepsTheCleanupFailure(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	if _, err := ownerText(t, owner, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("detach failed")
	room := fixture.room(0)
	room.mu.Lock()
	room.closeErr = failure
	room.mu.Unlock()
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := owner.Close(ctx)
		cancel()
		if !errors.Is(err, failure) {
			t.Fatalf("close %d = %v", i, err)
		}
	}
	if room.closeCount() != 1 {
		t.Fatal("cleanup was repeated")
	}
}

func TestOwnerRetriesOnlyADefiniteStoppingRefusal(t *testing.T) {
	stoppingErr := errors.New("server is stopping")
	owner, fixture := newOwnerFixture(t, true)
	owner.stopping = func(err error) bool { return errors.Is(err, stoppingErr) }
	fixture.buildHook = func(_ context.Context, attempt int) error {
		if attempt < 3 {
			return stoppingErr
		}
		return nil
	}
	if _, err := ownerText(t, owner, "chat.status", `{}`); err != nil || fixture.buildCount() != 3 {
		t.Fatalf("status after stopping = %v builds=%d", err, fixture.buildCount())
	}

	exhausted, always := newOwnerFixture(t, true)
	exhausted.stopping = owner.stopping
	always.buildHook = func(context.Context, int) error { return stoppingErr }
	if _, err := exhausted.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`)); !errors.Is(err, stoppingErr) || always.buildCount() != stoppingRetries {
		t.Fatalf("exhausted = %v builds=%d", err, always.buildCount())
	}

	other, once := newOwnerFixture(t, true)
	other.stopping = owner.stopping
	once.buildHook = func(context.Context, int) error { return errors.New("forbidden") }
	if _, err := other.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`)); err == nil || once.buildCount() != 1 {
		t.Fatalf("other error retried: builds=%d", once.buildCount())
	}
}

func byocHello(t *testing.T) string {
	t.Helper()
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid())
}

// The bridge reports ready while its startup attachment is still blocked.
func TestBYOCBridgeIsReadyBeforeAttachment(t *testing.T) {
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSetup := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSetup)
	entered := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- runBYOCBridge(context.Background(), inputReader, outputWriter, false, func(parent context.Context, hello bridgeHello) *byocOwner {
			return newBYOCOwner(parent, hello.SessionID, func(setup, _ context.Context) (ownedRoom, error) {
				entered <- struct{}{}
				select {
				case <-release:
				case <-setup.Done():
				}
				return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
			}, func(context.Context, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{}, errors.New("unexpected enrollment")
			})
		})
		_ = outputWriter.Close()
	}()
	hello := byocHello(t)
	go func() { _, _ = io.WriteString(inputWriter, hello+"\n") }()
	decoder := newBridgeDecoder(outputReader)
	frames := make(chan bridgeFrame, 1)
	go func() {
		var ready bridgeFrame
		if decoder.decode(&ready) == nil {
			frames <- ready
		}
	}()
	select {
	case ready := <-frames:
		if ready.Method != "bridge.ready" {
			t.Fatalf("first frame = %+v", ready)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ready while the startup attachment was blocked")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("startup lookup never ran")
	}
	go func() { _, _ = io.WriteString(inputWriter, `{"version":1,"kind":"goodbye"}`+"\n") }()
	go func() { _, _ = io.Copy(io.Discard, outputReader) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bridge = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not stop after goodbye")
	}
}

// A BYOC bridge sends the FMT-31 batch and handles its matching result while
// continuing to serve requests on the same bridge.
func TestBYOCBridgeRoundTripsMailLanding(t *testing.T) {
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	owners := make(chan *byocOwner, 1)
	done := make(chan error, 1)
	go func() {
		done <- runBYOCBridge(context.Background(), inputReader, outputWriter, false, func(parent context.Context, hello bridgeHello) *byocOwner {
			owner := newBYOCOwner(parent, hello.SessionID, func(context.Context, context.Context) (ownedRoom, error) {
				room := newOwnerRoom("mem_00000000000000000000000004", nil)
				return room, nil
			}, func(context.Context, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{}, errors.New("unexpected enrollment")
			})
			owners <- owner
			return owner
		})
		_ = outputWriter.Close()
	}()
	hello := byocHello(t)
	go func() { _, _ = io.WriteString(inputWriter, hello+"\n") }()
	decoder := newBridgeDecoder(outputReader)
	var ready bridgeFrame
	if err := decoder.decode(&ready); err != nil || ready.Method != "bridge.ready" {
		t.Fatalf("ready = %+v, %v", ready, err)
	}
	owner := <-owners
	result := make(chan localroom.DeliveryResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		result <- owner.port.Submit(ctx, connectorchat.Prompt{BatchID: "bat_00000000000000000000000004", Text: "FMT-31 mail"}, false)
	}()
	var frame bridgeFrame
	for frame.Method != "mail.land" {
		if err := decoder.decode(&frame); err != nil {
			t.Fatal(err)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(frame.Payload, &payload); err != nil || len(payload) != 3 || payload["delivery"] != "queue" || payload["prompt"] != "FMT-31 mail" || payload["batch_id"] != "bat_00000000000000000000000004" {
		t.Fatalf("land frame = %s, %v", frame.Payload, err)
	}
	if _, err := io.WriteString(inputWriter, `{"version":1,"kind":"event","method":"mail.land_result","payload":{"batch_id":"bat_00000000000000000000000004","outcome":"accepted"}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if got := <-result; got.Outcome != localroom.DeliveryAccepted || got.NativeID != "msg_00000000000000000000000004" {
		t.Fatalf("native result = %+v", got)
	}
	go func() { _, _ = io.WriteString(inputWriter, `{"version":1,"kind":"goodbye"}`+"\n") }()
	go func() { _, _ = io.Copy(io.Discard, outputReader) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bridge = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not stop after goodbye")
	}
}

// A retirement whose admitted operation is still running keeps join from
// reporting ready until it drains.
func TestOwnerRetirementMustDrainBeforeNativeReady(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	held, err := owner.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(held.operations.Done) }
	t.Cleanup(release)
	fixture.room(0).fenceWith(nil)
	joined := mustJoin(t, owner, "j1")
	if joined["outcome"] != "joined_offline" || !strings.Contains(fmt.Sprint(joined["reason"]), "still stopping") {
		t.Fatalf("join while the old attachment still drains = %v", joined)
	}
	owner.mu.Lock()
	ready := owner.nativeReadyLocked()
	owner.mu.Unlock()
	if ready {
		t.Fatal("native readiness ignored an undrained retirement")
	}
	release()
	waitFor(t, "readiness after the drain", func() bool {
		owner.mu.Lock()
		defer owner.mu.Unlock()
		return owner.nativeReadyLocked()
	})
}

// A result consumes exactly what it presented: an older or different
// presentation leaves a newer pending change in place.
func TestInstructionPresentationConsumesOnlyWhatWasPresented(t *testing.T) {
	other := "chn_00000000000000000000000080"
	p := instructionPresentation{pending: map[string]connectorchat.Instruction{
		testChannelID: {ChannelID: testChannelID, Text: "new", Revision: 2},
		other:         {ChannelID: other, Revision: 3, Removed: true},
	}}
	p.consumePresented([]connectorchat.Instruction{{ChannelID: testChannelID, Text: "old", Revision: 1}, {ChannelID: other, Text: "back", Revision: 3}})
	if len(p.pending) != 2 {
		t.Fatalf("an older or different presentation consumed a change: %v", p.pending)
	}
	p.consumePresented([]connectorchat.Instruction{{ChannelID: testChannelID, Text: "newer", Revision: 3}, {ChannelID: other, Revision: 3, Removed: true}})
	if len(p.pending) != 0 {
		t.Fatalf("presented changes stayed pending: %v", p.pending)
	}
}

// The first successful status, send or acknowledge presents the exact
// instructions once; the next result does not repeat them.
func TestOwnerFirstResultPresentsExactInstructions(t *testing.T) {
	for _, call := range []struct{ method, payload string }{
		{"chat.status", `{}`}, {"chat.send", sendPayload},
	} {
		owner, _ := newOwnerFixture(t, true)
		first, err := ownerText(t, owner, call.method, call.payload)
		if err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
		if !strings.Contains(first, `"channel_id":"`+testChannelID+`"`) || !strings.Contains(first, `"text":"coordinate"`) || !strings.Contains(first, `"revision":1`) {
			t.Fatalf("%s first result = %q", call.method, first)
		}
		if again, _ := ownerText(t, owner, "chat.send", sendPayload); strings.Contains(again, "coordinate") {
			t.Fatalf("%s: instructions repeated", call.method)
		}
	}
}

// Join reports ready only after a live check of the attachment.
func TestOwnerJoinChecksACachedAttachmentLive(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	if _, err := ownerText(t, owner, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	fixture.room(0).ensure = func() error { return errors.New("lease revoked") }
	joined := mustJoin(t, owner, "j1")
	if joined["outcome"] != "joined_offline" || !strings.Contains(fmt.Sprint(joined["reason"]), "lease revoked") {
		t.Fatalf("join over a revoked cached lease = %v", joined)
	}

	fenced, fencedFixture := newOwnerFixture(t, true)
	if _, err := ownerText(t, fenced, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	room := fencedFixture.room(0)
	room.ensure = func() error { room.fenceWith(localroom.ErrMemberDismissed); return nil }
	if joined := mustJoin(t, fenced, "j1"); joined["outcome"] != "joined_offline" {
		t.Fatalf("join fenced at its readiness check = %v", joined)
	}
}

// A request held past cancellation cannot stall bridge shutdown: shutdown is
// bounded and reports the unfinished work.
func TestBYOCBridgeShutdownIsBoundedWithAHeldRequest(t *testing.T) {
	previous := bridgeShutdownTimeout
	bridgeShutdownTimeout = 200 * time.Millisecond
	t.Cleanup(func() { bridgeShutdownTimeout = previous })
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	entered := make(chan struct{}, 4)
	inputReader, inputWriter := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- runBYOCBridge(context.Background(), inputReader, io.Discard, false, func(parent context.Context, hello bridgeHello) *byocOwner {
			return newBYOCOwner(parent, hello.SessionID, func(context.Context, context.Context) (ownedRoom, error) {
				return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
			}, func(context.Context, string) (localroom.JoinResult, error) {
				entered <- struct{}{}
				<-release // a join request held past cancellation
				return localroom.JoinResult{}, errors.New("released")
			})
		})
	}()
	hello := byocHello(t)
	join := `{"version":1,"kind":"request","id":"join","method":"chat.join","payload":{"idempotency_key":"j1"}}`
	go func() { _, _ = io.WriteString(inputWriter, hello+"\n"+join+"\n") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the join request never started")
	}
	go func() { _, _ = io.WriteString(inputWriter, `{"version":1,"kind":"goodbye"}`+"\n") }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "did not finish") {
			t.Fatalf("held shutdown = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge shutdown was not bounded")
	}
}

func (room *ownerRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *ownerRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *ownerRoom) SubmitQuestionBatch(context.Context, string, []connectorchat.QuestionAnswerInput, string) (map[string]any, error) {
	return nil, nil
}

func (room *ownerRoom) WithdrawQuestionBatch(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

func (room *ownerRoom) QuestionBatches(context.Context, connectorchat.QuestionBatchesRequest) (map[string]any, error) {
	return nil, nil
}

// A bridge with no prompt, tool call, execution event or hand-over for the idle
// bound exits cleanly; ping frames are not activity (R-4).
func TestBYOCBridgeStopsWhenIdle(t *testing.T) {
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- runBYOCBridge(context.Background(), inputReader, outputWriter, false, func(parent context.Context, hello bridgeHello) *byocOwner {
			o := newBYOCOwner(parent, hello.SessionID, func(setup, _ context.Context) (ownedRoom, error) {
				return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
			}, func(context.Context, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{}, errors.New("unexpected enrollment")
			})
			o.idleBoundOverride.Store(int64(600 * time.Millisecond))
			return o
		})
		_ = outputWriter.Close()
	}()
	go func() { _, _ = io.Copy(io.Discard, outputReader) }()
	go func() {
		_, _ = io.WriteString(inputWriter, byocHello(t)+"\n")
		for i := 0; i < 20; i++ {
			time.Sleep(100 * time.Millisecond)
			if _, err := io.WriteString(inputWriter, fmt.Sprintf(`{"version":1,"kind":"request","id":"request-%d","method":"bridge.ping","payload":{}}`+"\n", i)); err != nil {
				return
			}
		}
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("idle exit = %v", err)
		}
		if elapsed := time.Since(start); elapsed < 600*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("stopped after %v, want about the idle bound", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an idle bridge kept running")
	}
}

// A bridge with a batch in flight is not stopped by the idle bound; once the
// batch ends and the bound has passed it stops (R-4).
func TestBYOCIdleWatchWaitsForABatchInFlight(t *testing.T) {
	o := newBYOCOwner(context.Background(), "ses_idle", func(setup, _ context.Context) (ownedRoom, error) {
		return nil, localroom.ErrNotEnrolled
	}, func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{}, errors.New("unexpected enrollment")
	})
	o.idleBoundOverride.Store(int64(50 * time.Millisecond))
	o.port.mu.Lock()
	o.port.pending = &ownLandSubmission{}
	o.port.mu.Unlock()
	stopped := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go o.watchIdle(ctx, func() { close(stopped) })
	select {
	case <-stopped:
		t.Fatal("the bridge stopped with a batch in flight")
	case <-time.After(400 * time.Millisecond):
	}
	o.port.mu.Lock()
	o.port.pending = nil
	o.port.mu.Unlock()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("the bridge did not stop once the batch ended")
	}
}

// The bound is read again while the bridge waits: settings that arrive after
// the bridge started (the room attaches later) shorten a wait begun on a long
// default bound (R-4).
func TestBYOCIdleWatchFollowsASettingThatArrivesLater(t *testing.T) {
	o := newBYOCOwner(context.Background(), "ses_idle", func(setup, _ context.Context) (ownedRoom, error) {
		return nil, localroom.ErrNotEnrolled
	}, func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{}, errors.New("unexpected enrollment")
	})
	o.idleBoundOverride.Store(int64(time.Hour))
	stopped := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go o.watchIdle(ctx, func() { close(stopped) })
	time.Sleep(200 * time.Millisecond)
	o.idleBoundOverride.Store(int64(100 * time.Millisecond))
	select {
	case <-stopped:
	case <-time.After(idleRecheck + 2*time.Second):
		t.Fatal("the idle bridge kept waiting on the bound it read at start")
	}
}
