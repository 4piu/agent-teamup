package hold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
)

const holdSubject = "T-f9941a55-3765-421e-972f-05dc1138c3a3"

func (r *holdFakeRoom) CurrentRoomInstructions() *connectorchat.RoomInstructions {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.policy == nil {
		return nil
	}
	copy := r.policy.Clone()
	return &copy
}
func (r *holdFakeRoom) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pendingPolicy.Clone()
}
func (r *holdFakeRoom) ConsumePresentedRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if shown != nil && r.pendingPolicy != nil && shown.Instructions.Equal(r.pendingPolicy.Instructions) && shown.SessionGeneration == r.pendingPolicy.SessionGeneration {
		r.pendingPolicy = nil
		return true
	}
	return false
}
func (r *holdFakeRoom) ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.policy == nil {
		return nil, errors.New("no room policy")
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: r.policy.Clone(), SessionGeneration: r.generation}, nil
}

// holdFakeRoom is a concurrency-safe room and delivery store for the hold.
type holdFakeRoom struct {
	policy          *connectorchat.RoomInstructions
	pendingPolicy   *connectorchat.PresentedRoomInstructions
	mu              sync.Mutex
	member          string
	instructions    []connectorchat.Instruction
	snapshotHook    func(*holdFakeRoom)
	ensure          func() error
	ensureCtx       func(context.Context) error
	wakes           chan connectorchat.MailboxWake
	mailbox         connectorchat.MailboxPage
	acknowledged    []string
	seen            []string
	fence           chan struct{}
	fenceOnce       sync.Once
	cause           error
	closes          int
	generation      uint64
	onSend          func()
	sends           []connectorchat.SendRequest
	questions       []string
	deliveryWorkers sync.WaitGroup
	deliveryStarted bool
}

func (r *holdFakeRoom) MarkSeen(ctx context.Context, ids []string) (connectorchat.MailboxSeen, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !connectorchat.IsPassive(ctx) {
		return connectorchat.MailboxSeen{}, errors.New("seen is not passive")
	}
	r.seen = append(r.seen, ids...)
	return connectorchat.MailboxSeen{}, nil
}

// newHoldFakeRoom seeds one wake-up per sender label, in order.
func newHoldFakeRoom(senders ...string) *holdFakeRoom {
	room := &holdFakeRoom{member: "mem_0000000000000000000000000c", fence: make(chan struct{}), generation: 1,
		wakes:        make(chan connectorchat.MailboxWake, len(senders)),
		instructions: []connectorchat.Instruction{{ChannelID: "chn_00000000000000000000000040", Text: "coordinate", Revision: 1}}}
	for _, sender := range senders {
		wake := connectorchat.MailboxWake{Type: "mailbox.wake", Kind: "normal", Generation: 1}
		wake.UnreadTotal = 1
		wake.Senders = []connectorchat.MailboxSender{{MemberID: "mem_sender", Label: sender}}
		room.wakes <- wake
	}
	return room
}

func (r *holdFakeRoom) Attachment() connectorchat.Attachment {
	r.mu.Lock()
	defer r.mu.Unlock()
	return connectorchat.Attachment{MemberID: r.member, AuthorityEpoch: 1, NativeSubject: holdSubject, ChannelIDs: []string{"chn_00000000000000000000000040"},
		Instructions: append([]connectorchat.Instruction(nil), r.instructions...)}
}
func (r *holdFakeRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return r.Attachment()
}
func (r *holdFakeRoom) Connected() bool { return true }
func (r *holdFakeRoom) Snapshot(context.Context) (map[string]any, error) {
	if r.snapshotHook != nil {
		r.snapshotHook(r)
	}
	return map[string]any{"members": []any{}}, nil
}
func (r *holdFakeRoom) History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error) {
	return map[string]any{"messages": []any{}}, nil
}
func (r *holdFakeRoom) Send(_ context.Context, input connectorchat.SendRequest) (map[string]any, error) {
	r.mu.Lock()
	r.sends = append(r.sends, input)
	r.mu.Unlock()
	if r.onSend != nil {
		r.onSend()
	}
	return map[string]any{"message_id": "msg_sent"}, nil
}
func (r *holdFakeRoom) Acknowledge(context.Context, int64) (map[string]any, error) {
	return map[string]any{"through_sequence": 1}, nil
}
func (r *holdFakeRoom) TakeInstructionUpdates() []connectorchat.Instruction { return nil }
func (r *holdFakeRoom) Close(context.Context) error {
	r.mu.Lock()
	r.closes++
	r.mu.Unlock()
	r.fenceWith(nil)
	r.deliveryWorkers.Wait()
	return nil
}
func (r *holdFakeRoom) EnsureConnected(ctx context.Context) error {
	if r.ensureCtx != nil {
		return r.ensureCtx(ctx)
	}
	if r.ensure != nil {
		return r.ensure()
	}
	return nil
}
func (r *holdFakeRoom) Fenced() <-chan struct{} { return r.fence }
func (r *holdFakeRoom) TerminalCause() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cause
}
func (r *holdFakeRoom) fenceWith(cause error) {
	r.fenceOnce.Do(func() {
		r.mu.Lock()
		r.cause = cause
		r.mu.Unlock()
		close(r.fence)
	})
}
func (r *holdFakeRoom) closeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closes
}
func (r *holdFakeRoom) NextMailboxWake(ctx context.Context) (connectorchat.MailboxWake, error) {
	select {
	case wake := <-r.wakes:
		return wake, nil
	case <-ctx.Done():
		return connectorchat.MailboxWake{}, ctx.Err()
	}
}
func (r *holdFakeRoom) IsCurrentSession(generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return generation == r.generation
}
func (r *holdFakeRoom) UpdateStatus(context.Context, localroom.AgentStatus) error { return nil }
func (r *holdFakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mailbox, nil
}
func (r *holdFakeRoom) Message(context.Context, string) (map[string]any, error) {
	return nil, errors.New("fake room has no messages")
}
func (r *holdFakeRoom) Instruction(context.Context, string) (*connectorchat.Instruction, error) {
	return nil, nil
}
func (r *holdFakeRoom) Notice(context.Context, string) (map[string]any, error) {
	return nil, errors.New("fake room has no notices")
}
func (r *holdFakeRoom) AcknowledgeEntries(_ context.Context, ids []string) (connectorchat.MailboxAcknowledgment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acknowledged = append(r.acknowledged, ids...)
	receipt := connectorchat.MailboxAcknowledgment{}
	for _, id := range ids {
		receipt.Items = append(receipt.Items, connectorchat.MailboxAcknowledgedItem{ID: id, State: "not_found"})
	}
	return receipt, nil
}

type holdFixture struct {
	mu       sync.Mutex
	enrolled bool
	builds   int
	enrolls  int
	rooms    []*holdFakeRoom
	next     func() *holdFakeRoom
	frames   chan managedFrame
}

var ampMethods = map[string]ManagedMethod{
	"queue": {MethodID: "amp/append-message", DisplayLabel: "append", SuccessBoundary: "native_queue", ResponseKind: "queued", NativeAction: "queue"},
}

func newHoldFixture(t *testing.T, enrolled, push bool) (*holdOwner, *holdFixture) {
	t.Helper()
	fixture := &holdFixture{enrolled: enrolled, frames: make(chan managedFrame, 64)}
	stream := &managedStream{pending: map[uint64]chan managedFrame{}, retained: map[uint64]string{}}
	stream.encode = func(frame managedFrame) error { fixture.frames <- frame; return nil }
	owner := newHoldOwner(context.Background(), holdSubject, fixture.build, fixture.enroll, stream, ampMethods, "Amp", push)
	owner.backoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := owner.Close(ctx); errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("hold cleanup did not finish: %v", err)
		}
	})
	return owner, fixture
}

func (f *holdFixture) build(context.Context, context.Context) (holdRoom, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builds++
	if !f.enrolled {
		return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
	}
	room := newHoldFakeRoom()
	if f.next != nil {
		room = f.next()
	}
	f.rooms = append(f.rooms, room)
	return room, nil
}

func (f *holdFixture) enroll(context.Context, string) (localroom.JoinResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enrolls++
	f.enrolled = true
	return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: "mem_0000000000000000000000000c", AuthorityEpoch: 1, EnrollmentRevision: 1}, nil
}

func (f *holdFixture) room(i int) *holdFakeRoom {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rooms[i]
}

func (f *holdFixture) buildCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.builds
}

func holdTool(t *testing.T, owner *holdOwner, method, input string) (map[string]any, error) {
	t.Helper()
	return owner.tool(context.Background(), method, json.RawMessage(input))
}

func TestHoldJoinFinalDismissalOutcomesNeverAttach(t *testing.T) {
	for _, push := range []bool{true, false} {
		for _, outcome := range []localroom.JoinOutcome{localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned} {
			t.Run(fmt.Sprintf("push=%t/%s", push, outcome), func(t *testing.T) {
				owner, fixture := newHoldFixture(t, false, push)
				owner.enroll = func(context.Context, string) (localroom.JoinResult, error) {
					return localroom.JoinResult{Outcome: outcome}, nil
				}
				result, err := holdTool(t, owner, "join", `{"idempotency_key":"refused"}`)
				if err != nil || result["outcome"] != string(outcome) || fixture.buildCount() != 0 {
					t.Fatalf("refused join attached: result=%v builds=%d err=%v", result, fixture.buildCount(), err)
				}
			})
		}
	}
}

func nextDelivery(t *testing.T, frames chan managedFrame, within time.Duration) (managedFrame, bool) {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case frame := <-frames:
			if frame.Kind == "delivery_request" {
				return frame, true
			}
		case <-deadline:
			return managedFrame{}, false
		}
	}
}

func holdWaitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestHoldUnjoinedIsQuietUntilExplicitJoin(t *testing.T) {
	owner, fixture := newHoldFixture(t, false, true)
	owner.enableDelivery()
	if err := owner.observeStatus(context.Background(), managedFrame{Kind: "native_status", Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	if fixture.buildCount() != 0 {
		t.Fatal("delivery enablement or a status signal attached to core")
	}
	for i := 0; i < 2; i++ {
		if _, err := holdTool(t, owner, "status", `{}`); !errors.Is(err, localroom.ErrNotEnrolled) || !strings.Contains(err.Error(), "teamup_join") {
			t.Fatalf("unjoined status = %v", err)
		}
	}
	if fixture.buildCount() != 1 {
		t.Fatalf("refusal not cached: builds=%d", fixture.buildCount())
	}
	for _, input := range []string{`{"idempotency_key":"bad key"}`, `{"idempotency_key":"j1","session_id":"T-other"}`, `{"idempotency_key":"j1","x":1}`} {
		if _, err := holdTool(t, owner, "join", input); err == nil || fixture.enrolls != 0 {
			t.Fatalf("invalid join %s accepted", input)
		}
	}
	joined, err := holdTool(t, owner, "join", `{"idempotency_key":"j1","session_id":null}`)
	if err != nil || joined["outcome"] != "joined_ready" || joined["access"] != "push" {
		t.Fatalf("join = %v, %v", joined, err)
	}
}

// Enabling delivery followed immediately by exit must finish registering the
// worker before retirement drains the room. Repeating the boundary exercises
// the WaitGroup Add/Wait ordering under the race detector.
func TestHoldCloseDrainsNewlyEnabledDelivery(t *testing.T) {
	for i := 0; i < 16; i++ {
		owner, fixture := newHoldFixture(t, true, true)
		if _, err := holdTool(t, owner, "status", `{}`); err != nil {
			t.Fatal(err)
		}
		owner.enableDelivery()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := owner.Close(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		room := fixture.room(0)
		room.mu.Lock()
		started, closes := room.deliveryStarted, room.closes
		room.mu.Unlock()
		if !started || closes != 1 {
			t.Fatalf("iteration %d: delivery started=%v closes=%d", i, started, closes)
		}
	}
}

// Without proven native acceptance (Pi), join is honest about pull-only access
// and the hold never sends a native delivery.
func TestHoldPullOnlyNeverDelivers(t *testing.T) {
	owner, fixture := newHoldFixture(t, false, false)
	fixture.next = func() *holdFakeRoom { return newHoldFakeRoom("Alice") }
	owner.enableDelivery()
	joined, err := holdTool(t, owner, "join", `{"idempotency_key":"j1"}`)
	if err != nil || joined["access"] != "pull_only" {
		t.Fatalf("pull-only join = %v, %v", joined, err)
	}
	if frame, ok := nextDelivery(t, fixture.frames, 300*time.Millisecond); ok {
		t.Fatalf("a pull-only hold delivered natively: %+v", frame)
	}
}

func TestHoldJoinChecksTheAttachmentLive(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	if _, err := holdTool(t, owner, "status", `{}`); err != nil {
		t.Fatal(err)
	}
	fixture.room(0).ensure = func() error { return errors.New("lease revoked") }
	joined, err := holdTool(t, owner, "join", `{"idempotency_key":"j1"}`)
	if err != nil || joined["outcome"] != "joined_offline" || !strings.Contains(fmt.Sprint(joined["reason"]), "lease revoked") {
		t.Fatalf("join over a revoked cached lease = %v, %v", joined, err)
	}
}

// A native call outstanding when its attachment is retired blocks every new
// call (across attachments) until its own matching receipt arrives; a
// mismatched receipt releases nothing.
func TestHoldOutstandingCallGatesTheNextAttachment(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	senders := []string{"Old", "New"}
	fixture.next = func() *holdFakeRoom {
		sender := senders[0]
		senders = senders[1:]
		return newHoldFakeRoom(sender)
	}
	owner.enableDelivery()
	if _, err := holdTool(t, owner, "status", `{}`); err != nil {
		t.Fatal(err)
	}
	first, ok := nextDelivery(t, fixture.frames, 5*time.Second)
	if !ok || !strings.Contains(first.Text, "Old") {
		t.Fatalf("first delivery = %+v %v", first, ok)
	}
	old := fixture.room(0)
	old.fenceWith(nil)
	holdWaitFor(t, "retirement", func() bool { return old.closeCount() == 1 })
	joined, err := holdTool(t, owner, "join", `{"idempotency_key":"j1"}`)
	if err != nil || joined["outcome"] != "joined_offline" || !strings.Contains(fmt.Sprint(joined["reason"]), "still finishing") {
		t.Fatalf("join while the old call is unsettled = %v, %v", joined, err)
	}
	if frame, ok := nextDelivery(t, fixture.frames, 300*time.Millisecond); ok {
		t.Fatalf("a new native call started while the old one was unsettled: %+v", frame)
	}
	if owner.stream.resolve(managedFrame{Kind: "delivery_response", ID: first.ID, InputID: "inp_wrong", Outcome: "succeeded", Code: "native_message_queued"}) {
		t.Fatal("a mismatched receipt was accepted")
	}
	if !owner.stream.resolve(managedFrame{Kind: "delivery_response", ID: first.ID, InputID: first.InputID, Outcome: "outcome_unknown", Code: "native_message_result_unknown", Summary: "unknown"}) {
		t.Fatal("the matching unknown-outcome receipt was rejected")
	}
	second, ok := nextDelivery(t, fixture.frames, 5*time.Second)
	if !ok || !strings.Contains(second.Text, "New") {
		t.Fatalf("delivery after settlement = %+v %v", second, ok)
	}
	if owner.stream.resolve(managedFrame{Kind: "delivery_response", ID: first.ID, InputID: first.InputID, Outcome: "succeeded", Code: "native_message_queued"}) {
		t.Fatal("a duplicate receipt was accepted")
	}
}

// Instructions appear once in the first successful result; an explicit read
// consumes exactly what it showed.
func TestHoldPresentationOnceAndExactExplicitRead(t *testing.T) {
	owner, _ := newHoldFixture(t, true, true)
	send := `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_peer"],"text":"hi"}`
	if _, updates := holdTextResult(t, owner, 1, "send", send); len(updates) != 1 || updates[0]["text"] != "coordinate" {
		t.Fatalf("first send updates = %v", updates)
	}
	if _, updates := holdTextResult(t, owner, 2, "send", strings.Replace(send, `"k"`, `"k2"`, 1)); len(updates) != 0 {
		t.Fatalf("instructions repeated: %v", updates)
	}

	reader, fixture := newHoldFixture(t, true, true)
	fixture.next = func() *holdFakeRoom {
		room := newHoldFakeRoom()
		room.snapshotHook = func(r *holdFakeRoom) {
			r.mu.Lock()
			r.instructions = []connectorchat.Instruction{{ChannelID: "chn_00000000000000000000000040", Text: "new", Revision: 2}}
			r.mu.Unlock()
		}
		return room
	}
	body, updates := holdTextResult(t, reader, 3, "status", `{}`)
	reader.mu.Lock()
	pending := reader.presentation.pendingList()
	reader.mu.Unlock()
	// Status carries no instruction bodies; the newer revision reaches the
	// model only as a size-gated update, which is then consumed.
	if _, ok := body["instructions"]; ok || len(updates) != 1 || updates[0]["revision"] != float64(2) || len(pending) != 0 {
		t.Fatalf("status presentation: body=%v updates=%v pending=%v", body, updates, pending)
	}
}

// holdTextResult runs a structured tool through the text result path and
// splits its receipt body from the instruction updates section.
func holdTextResult(t *testing.T, owner *holdOwner, id uint64, method, input string) (map[string]any, []map[string]any) {
	t.Helper()
	raw, err := owner.toolResult(context.Background(), id, method, json.RawMessage(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("result is not text: %s", raw)
	}
	bodyText, updatesText, _ := strings.Cut(text, "\n\n# Channel instruction updates\n")
	var body map[string]any
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
		t.Fatalf("receipt %q: %v", bodyText, err)
	}
	var updates []map[string]any
	if updatesText != "" {
		updatesText, _, _ = strings.Cut(updatesText, "\n\n")
		if err := json.Unmarshal([]byte(updatesText), &updates); err != nil {
			t.Fatalf("updates %q: %v", updatesText, err)
		}
	}
	return body, updates
}

// The real hold stream reports ready with no member before any attachment,
// and its shutdown is bounded even with a request held past cancellation.
func TestHoldStreamReadyFirstAndBoundedShutdown(t *testing.T) {
	previous := holdShutdownTimeout
	holdShutdownTimeout = 200 * time.Millisecond
	t.Cleanup(func() { holdShutdownTimeout = previous })
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	entered := make(chan struct{}, 1)
	stream := &managedStream{pending: map[uint64]chan managedFrame{}, retained: map[uint64]string{}}
	owner := newHoldOwner(context.Background(), holdSubject, func(context.Context, context.Context) (holdRoom, error) {
		return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
	}, func(context.Context, string) (localroom.JoinResult, error) {
		entered <- struct{}{}
		<-release // a join held past cancellation
		return localroom.JoinResult{}, errors.New("released")
	}, stream, ampMethods, "Amp", true)
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- runBYOCHold(context.Background(), inputReader, outputWriter, holdSubject, owner)
		_ = outputWriter.Close()
	}()
	decoder := json.NewDecoder(outputReader)
	var ready managedFrame
	if err := decoder.Decode(&ready); err != nil || ready.Kind != "ready" || ready.NativeSubject != holdSubject || ready.MemberID != "" {
		t.Fatalf("ready = %+v, %v", ready, err)
	}
	go func() { _, _ = io.Copy(io.Discard, outputReader) }()
	go func() {
		_, _ = io.WriteString(inputWriter, `{"kind":"tool_request","id":1,"method":"join","input":{"idempotency_key":"j1"}}`+"\n")
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("join never started")
	}
	_ = inputWriter.Close()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "did not finish") {
			t.Fatalf("held shutdown = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hold shutdown was not bounded")
	}
}

// A new attachment's pump waits for the previous attachment's retirement to
// complete, even when no native call is outstanding.
func TestHoldPumpWaitsForCompletedRetirement(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	senders := [][]string{nil, {"New"}}
	fixture.next = func() *holdFakeRoom {
		next := senders[0]
		senders = senders[1:]
		return newHoldFakeRoom(next...)
	}
	owner.enableDelivery()
	held, err := owner.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(held.operations.Done) }
	t.Cleanup(release)
	fixture.room(0).fenceWith(nil)
	if _, err := holdTool(t, owner, "join", `{"idempotency_key":"j1"}`); err != nil {
		t.Fatal(err)
	}
	if frame, ok := nextDelivery(t, fixture.frames, 300*time.Millisecond); ok {
		t.Fatalf("a new pump started before the old attachment drained: %+v", frame)
	}
	release()
	if frame, ok := nextDelivery(t, fixture.frames, 5*time.Second); !ok || !strings.Contains(frame.Text, "New") {
		t.Fatalf("delivery after the drain = %+v %v", frame, ok)
	}
}

// The hold reports ready while its startup attachment is still blocked.
func TestHoldReadyBeforeAttachment(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	stream := &managedStream{pending: map[uint64]chan managedFrame{}, retained: map[uint64]string{}}
	owner := newHoldOwner(context.Background(), holdSubject, func(setup, _ context.Context) (holdRoom, error) {
		select {
		case <-release:
		case <-setup.Done():
		}
		return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
	}, func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{}, errors.New("unexpected enrollment")
	}, stream, ampMethods, "Amp", true)
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- runBYOCHold(context.Background(), inputReader, outputWriter, holdSubject, owner)
		_ = outputWriter.Close()
	}()
	frames := make(chan managedFrame, 1)
	go func() {
		var frame managedFrame
		if json.NewDecoder(outputReader).Decode(&frame) == nil {
			frames <- frame
		}
		_, _ = io.Copy(io.Discard, outputReader)
	}()
	select {
	case frame := <-frames:
		if frame.Kind != "ready" {
			t.Fatalf("first frame = %+v", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ready while the startup attachment was blocked")
	}
	releaseOnce.Do(func() { close(release) })
	_ = inputWriter.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("hold did not stop")
	}
}

// Only a matching receipt of a valid shape settles a retained call; the
// caller having given up changes nothing.
func TestRetainedCallSettlesOnlyOnAValidReceipt(t *testing.T) {
	for _, test := range []struct {
		name    string
		kind    string
		receipt managedFrame
		settles bool
	}{
		{"queued success", "queued", managedFrame{Outcome: "succeeded", Code: "native_message_queued"}, true},
		{"terminal success", "terminal_prompt", managedFrame{Outcome: "succeeded", StopReason: "end_turn"}, true},
		{"valid unknown", "queued", managedFrame{Outcome: "outcome_unknown", Code: "native_message_result_unknown", Summary: "unknown"}, true},
		{"valid failure", "queued", managedFrame{Outcome: "failed", Code: "not_started", Summary: "no effect"}, true},
		{"success without code", "queued", managedFrame{Outcome: "succeeded"}, false},
		{"success with wrong code", "queued", managedFrame{Outcome: "succeeded", Code: "other"}, false},
		{"terminal shape for a queued method", "queued", managedFrame{Outcome: "succeeded", StopReason: "end_turn"}, false},
		{"failure without summary", "queued", managedFrame{Outcome: "failed", Code: "x"}, false},
		{"unknown without code", "queued", managedFrame{Outcome: "outcome_unknown", Summary: "x"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			frames := make(chan managedFrame, 1)
			stream := &managedStream{pending: map[uint64]chan managedFrame{}, retained: map[uint64]string{},
				kinds: map[string]string{"m": test.kind}, encode: func(frame managedFrame) error { frames <- frame; return nil }}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { _, _ = stream.execute(ctx, "inp_1", "hello", "m"); close(done) }()
			var request managedFrame
			select {
			case request = <-frames:
			case <-time.After(5 * time.Second):
				t.Fatal("the request was never written")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the caller did not stop waiting")
			}
			receipt := test.receipt
			receipt.Kind, receipt.ID, receipt.InputID = "delivery_response", request.ID, "inp_1"
			if settled := stream.resolve(receipt); settled != test.settles || stream.busy() == test.settles {
				t.Fatalf("settled=%v busy=%v, want settled=%v", settled, stream.busy(), test.settles)
			}
		})
	}
}

// A write error after the request may have left is uncertain: the call stays
// outstanding, so the pump issues no further native call.
func TestHoldUncertainWriteBlocksTheNextDelivery(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	fixture.next = func() *holdFakeRoom {
		return newHoldFakeRoom("First", "Second")
	}
	var failOnce sync.Once
	owner.stream.encode = func(frame managedFrame) error {
		fixture.frames <- frame
		failed := false
		if frame.Kind == "delivery_request" {
			failOnce.Do(func() { failed = true })
		}
		if failed {
			return errors.New("write failed after delivery")
		}
		return nil
	}
	owner.enableDelivery()
	if _, err := holdTool(t, owner, "status", `{}`); err != nil {
		t.Fatal(err)
	}
	if first, ok := nextDelivery(t, fixture.frames, 5*time.Second); !ok || !strings.Contains(first.Text, "First") {
		t.Fatalf("first delivery = %+v %v", first, ok)
	}
	if frame, ok := nextDelivery(t, fixture.frames, 500*time.Millisecond); ok {
		t.Fatalf("an uncertain write reopened native delivery: %+v", frame)
	}
	if !owner.stream.busy() {
		t.Fatal("the uncertain call was released")
	}
}

// Join reports push readiness only when the previous delivery has finished.
func TestHoldJoinDuringRetirementIsOffline(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	owner.enableDelivery()
	held, err := owner.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(held.operations.Done) }
	t.Cleanup(release)
	fixture.room(0).fenceWith(nil)
	joined, err := holdTool(t, owner, "join", `{"idempotency_key":"j1"}`)
	if err != nil || joined["outcome"] != "joined_offline" {
		t.Fatalf("join during retirement = %v, %v", joined, err)
	}
	release()
	holdWaitFor(t, "retirement", func() bool {
		owner.mu.Lock()
		defer owner.mu.Unlock()
		return owner.retirementsDoneLocked()
	})
	if again, err := holdTool(t, owner, "join", `{"idempotency_key":"j2"}`); err != nil || again["outcome"] != "joined_ready" || again["access"] != "push" {
		t.Fatalf("join after the drain = %v, %v", again, err)
	}

	pullOnly, pullFixture := newHoldFixture(t, true, false)
	if _, err := holdTool(t, pullOnly, "status", `{}`); err != nil {
		t.Fatal(err)
	}
	pullFixture.room(0).fenceWith(nil)
	holdWaitFor(t, "pull-only retirement", func() bool { return pullFixture.room(0).closeCount() == 1 })
	if joined, err := holdTool(t, pullOnly, "join", `{"idempotency_key":"j1"}`); err != nil || joined["outcome"] != "joined_ready" || joined["access"] != "pull_only" {
		t.Fatalf("pull-only join = %v, %v", joined, err)
	}
}

// A native status reaches the running pump, which routes by it.
func TestHoldStatusReachesTheRunningPump(t *testing.T) {
	owner, _ := newHoldFixture(t, true, true)
	owner.enableDelivery()
	if _, err := holdTool(t, owner, "status", `{}`); err != nil {
		t.Fatal(err)
	}
	if err := owner.observeStatus(context.Background(), managedFrame{Kind: "native_status", Status: "busy"}); err != nil {
		t.Fatal(err)
	}
	owner.mu.Lock()
	pump := owner.active.pump
	owner.mu.Unlock()
	pump.mu.Lock()
	activity := pump.activity
	pump.mu.Unlock()
	if activity != "busy" {
		t.Fatalf("pump activity = %q", activity)
	}
}

func TestHoldRejectsInvalidLeaveBeforeAttaching(t *testing.T) {
	hold, f := newHoldFixture(t, false, false)
	for _, raw := range []string{`{}`, `null`, `{"idempotency_key":""}`, `{"idempotency_key":"leave","extra":true}`, `{"idempotency_key":"leave"} {}`} {
		if _, err := hold.tool(context.Background(), "leave", []byte(raw)); err == nil {
			t.Fatalf("hold accepted %s", raw)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.builds != 0 {
		t.Fatalf("invalid leave built %d hold rooms", f.builds)
	}
}

func (room *holdFakeRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *holdFakeRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *holdFakeRoom) SubmitQuestionBatch(_ context.Context, messageID string, _ []connectorchat.QuestionAnswerInput, _ string) (map[string]any, error) {
	room.mu.Lock()
	room.questions = append(room.questions, "submit "+messageID)
	room.mu.Unlock()
	return map[string]any{"message_id": messageID, "state": "answered", "sequence": 9, "reply_status": "sent", "reply_message_id": "msg_reply"}, nil
}

func (room *holdFakeRoom) WithdrawQuestionBatch(_ context.Context, messageID, _ string) (map[string]any, error) {
	room.mu.Lock()
	room.questions = append(room.questions, "withdraw "+messageID)
	room.mu.Unlock()
	return map[string]any{"message_id": messageID, "state": "withdrawn", "sequence": 9}, nil
}

func (room *holdFakeRoom) QuestionBatches(context.Context, connectorchat.QuestionBatchesRequest) (map[string]any, error) {
	room.mu.Lock()
	room.questions = append(room.questions, "queue")
	room.mu.Unlock()
	return map[string]any{"items": []any{}, "next_after_sequence": 0, "has_more": false, "total": 0}, nil
}

func (r *holdFakeRoom) ReportWholeMessages(ctx context.Context, items []connectorchat.ReadAheadItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err := r.MarkSeen(ctx, ids)
	return err
}

func (r *holdFakeRoom) OwnMember() connectorchat.Member {
	return connectorchat.Member{Membership: "active"}
}
func (r *holdFakeRoom) DeliveryChanged() {}
func (r *holdFakeRoom) StartDelivery(port localroom.DeliveryPort) error {
	r.mu.Lock()
	if r.deliveryStarted {
		r.mu.Unlock()
		return errors.New("delivery already started")
	}
	r.deliveryStarted = true
	r.mu.Unlock()
	// These are native-retirement unit fixtures, with an explicitly idle app.
	// The delivery scheduler/reference model is tested in localroom.
	if pump, ok := port.(*managedWakePump); ok {
		at := time.Now()
		_ = pump.observeStatus(context.Background(), managedFrame{Status: "idle", ObservedAt: &at})
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.deliveryWorkers.Add(2)
	go func() { defer r.deliveryWorkers.Done(); <-r.fence; cancel() }()
	go func() {
		defer r.deliveryWorkers.Done()
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case wake := <-r.wakes:
				id, _ := identity.Generate("bat")
				prompt := connectorchat.Prompt{BatchID: id, Text: "Teamup mail: 1 message · batch " + id + "\n\n" + connectorchat.FormatMailboxSummary(wake.MailboxSummary)}
				_ = port.EncodedSize(prompt)
				_ = port.Submit(ctx, prompt, wake.Kind == "priority")
			}
		}
	}()
	return nil
}
