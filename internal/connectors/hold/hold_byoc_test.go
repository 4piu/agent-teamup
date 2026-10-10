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
)

const holdSubject = "T-f9941a55-3765-421e-972f-05dc1138c3a3"

// holdFakeRoom is a concurrency-safe room and delivery store for the hold.
type holdFakeRoom struct {
	mu           sync.Mutex
	member       string
	instructions []connectorchat.Instruction
	snapshotHook func(*holdFakeRoom)
	ensure       func() error
	pendingInput *connectorchat.DeliveryInput
	following    *connectorchat.DeliveryInput // offered after the current one finishes
	finished     []connectorchat.FinishInputRequest
	fence        chan struct{}
	fenceOnce    sync.Once
	cause        error
	closes       int
	generation   uint64
}

func newHoldFakeRoom(inputID string) *holdFakeRoom {
	room := &holdFakeRoom{member: "mem_0000000000000000000000000c", fence: make(chan struct{}), generation: 1,
		instructions: []connectorchat.Instruction{{ChannelID: "chn_global", Text: "coordinate", Revision: 1}}}
	if inputID != "" {
		room.pendingInput = &connectorchat.DeliveryInput{ID: inputID, Kind: "live", Priority: "normal", State: "executing", Revision: 2, DeliveryCount: 1}
	}
	return room
}

func (r *holdFakeRoom) Attachment() connectorchat.Attachment {
	r.mu.Lock()
	defer r.mu.Unlock()
	return connectorchat.Attachment{MemberID: r.member, AuthorityEpoch: 1, NativeSubject: holdSubject, ChannelIDs: []string{"chn_global"},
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
func (r *holdFakeRoom) Send(context.Context, connectorchat.SendRequest) (map[string]any, error) {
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
	return nil
}
func (r *holdFakeRoom) EnsureConnected(context.Context) error {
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
func (r *holdFakeRoom) PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pendingInput == nil {
		return nil, nil
	}
	return []connectorchat.DeliveryDocument{{ID: "del_" + r.pendingInput.ID, Revision: 1, State: "pending", Priority: "normal"}}, nil
}
func (r *holdFakeRoom) InputTransport() connectorchat.InputTransport { return r }
func (r *holdFakeRoom) SessionGeneration() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.generation
}
func (r *holdFakeRoom) UpdateStatus(context.Context, localroom.AgentStatus) error { return nil }
func (r *holdFakeRoom) StartInput(context.Context, string, connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pendingInput == nil {
		return connectorchat.StartedInput{}, nil
	}
	input := *r.pendingInput
	return connectorchat.StartedInput{Input: &input}, nil
}
func (r *holdFakeRoom) InputMessages(_ context.Context, id string, _ int64, _ int) (connectorchat.InputMessagePage, error) {
	message := connectorchat.DeliveryMessage{ID: "msg_1", SenderMemberID: "mem_sender", ChannelID: "chn_global", Priority: "normal",
		RecipientIDs: []string{"mem_0000000000000000000000000c"}, CreatedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)}
	message.Content.Format, message.Content.Text = "text/plain", "hello "+id
	return connectorchat.InputMessagePage{InputID: id, Messages: []connectorchat.InputMessage{{Index: 1, DeliveryID: "del_" + id, Message: message}}}, nil
}
func (r *holdFakeRoom) FinishInput(_ context.Context, id string, proof connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finished = append(r.finished, proof)
	if r.pendingInput != nil && r.pendingInput.ID == id {
		r.pendingInput, r.following = r.following, nil
	}
	return connectorchat.FinishedInput{Input: connectorchat.DeliveryInput{ID: id, State: "finished", Receipt: &connectorchat.InputReceipt{Outcome: proof.Outcome, Boundary: proof.Boundary}}}, nil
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
	room := newHoldFakeRoom("")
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

// Without proven native acceptance (Pi), join is honest about pull-only access
// and the hold never sends a native delivery.
func TestHoldPullOnlyNeverDelivers(t *testing.T) {
	owner, fixture := newHoldFixture(t, false, false)
	fixture.next = func() *holdFakeRoom { return newHoldFakeRoom("inp_1") }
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
	inputs := []string{"inp_old", "inp_new"}
	fixture.next = func() *holdFakeRoom {
		id := inputs[0]
		inputs = inputs[1:]
		return newHoldFakeRoom(id)
	}
	owner.enableDelivery()
	if _, err := holdTool(t, owner, "status", `{}`); err != nil {
		t.Fatal(err)
	}
	first, ok := nextDelivery(t, fixture.frames, 5*time.Second)
	if !ok || first.InputID != "inp_old" {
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
	if !owner.stream.resolve(managedFrame{Kind: "delivery_response", ID: first.ID, InputID: "inp_old", Outcome: "outcome_unknown", Code: "native_message_result_unknown", Summary: "unknown"}) {
		t.Fatal("the matching unknown-outcome receipt was rejected")
	}
	second, ok := nextDelivery(t, fixture.frames, 5*time.Second)
	if !ok || second.InputID != "inp_new" {
		t.Fatalf("delivery after settlement = %+v %v", second, ok)
	}
	if owner.stream.resolve(managedFrame{Kind: "delivery_response", ID: first.ID, InputID: "inp_old", Outcome: "succeeded", Code: "native_message_queued"}) {
		t.Fatal("a duplicate receipt was accepted")
	}
}

// Instructions appear once in the first successful result; an explicit read
// consumes exactly what it showed.
func TestHoldPresentationOnceAndExactExplicitRead(t *testing.T) {
	owner, _ := newHoldFixture(t, true, true)
	sent, err := holdTool(t, owner, "send", `{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_peer"],"text":"hi"}`)
	updates, _ := sent["instruction_updates"].([]connectorchat.Instruction)
	if err != nil || len(updates) != 1 || updates[0].Text != "coordinate" {
		t.Fatalf("first send = %v, %v", sent, err)
	}
	if again, _ := holdTool(t, owner, "send", `{"idempotency_key":"k2","channel_id":"chn_global","recipient_member_ids":["mem_peer"],"text":"hi"}`); again["instruction_updates"] != nil {
		t.Fatal("instructions repeated")
	}

	reader, fixture := newHoldFixture(t, true, true)
	fixture.next = func() *holdFakeRoom {
		room := newHoldFakeRoom("")
		room.snapshotHook = func(r *holdFakeRoom) {
			r.mu.Lock()
			r.instructions = []connectorchat.Instruction{{ChannelID: "chn_global", Text: "new", Revision: 2}}
			r.mu.Unlock()
		}
		return room
	}
	status, err := holdTool(t, reader, "status", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := status["instructions"].([]connectorchat.Instruction)
	updates, _ = status["instruction_updates"].([]connectorchat.Instruction)
	reader.mu.Lock()
	pending := reader.presentation.pendingList()
	reader.mu.Unlock()
	if len(shown) != 1 || shown[0].Revision != 1 || !(len(updates) == 1 && updates[0].Revision == 2 || len(pending) == 1 && pending[0].Revision == 2) {
		t.Fatalf("explicit read consumed an unshown revision: shown=%v updates=%v pending=%v", shown, updates, pending)
	}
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
	inputs := []string{"", "inp_new"}
	fixture.next = func() *holdFakeRoom {
		id := inputs[0]
		inputs = inputs[1:]
		return newHoldFakeRoom(id)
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
	if frame, ok := nextDelivery(t, fixture.frames, 5*time.Second); !ok || frame.InputID != "inp_new" {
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
		room := newHoldFakeRoom("inp_first")
		room.following = &connectorchat.DeliveryInput{ID: "inp_second", Kind: "live", Priority: "normal", State: "executing", Revision: 2, DeliveryCount: 1}
		return room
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
	if first, ok := nextDelivery(t, fixture.frames, 5*time.Second); !ok || first.InputID != "inp_first" {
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
