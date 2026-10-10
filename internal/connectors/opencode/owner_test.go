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
}

func newOwnerRoom(member string, instructions []connectorchat.Instruction) *ownerRoom {
	room := &persistentFakeRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID,
		ChannelIDs: []string{"chn_global"}, Instructions: instructions}}, generation: 1}
	return &ownerRoom{persistentFakeRoom: room, fence: make(chan struct{})}
}

func (r *ownerRoom) Fenced() <-chan struct{} { return r.fence }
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
	return map[string]any{"through_sequence": json.Number("0"), "send_wait_timeout_ms": json.Number("1000")}, nil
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

var initialInstructions = []connectorchat.Instruction{{ChannelID: "chn_global", Text: "coordinate", Revision: 1}}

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

const sendPayload = `{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_peer"],"text":"hi"}`

// An unjoined bridge serves its private channel without creating a member:
// hooks, signals and delivery polls never attach, and a room tool explains
// join after one lookup, which is then cached.
func TestOwnerUnjoinedIsQuietUntilExplicitJoin(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	for _, call := range []struct{ method, payload string }{
		{"bridge.ping", `{}`}, {"chat.onboard", `{}`}, {"chat.instruction_updates", `{}`},
		{"delivery.claim", `{}`}, {"session.signal", `{"kind":"working"}`},
	} {
		value, err := ownerCall(t, owner, call.method, call.payload)
		if err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
		if call.method == "delivery.claim" && value["input"] != nil {
			t.Fatal("an unjoined bridge claimed native input")
		}
		if call.method == "chat.onboard" && (value["attached"] != false || !strings.Contains(value["hint"].(string), "join")) {
			t.Fatalf("onboard = %v", value)
		}
	}
	if fixture.buildCount() != 0 {
		t.Fatal("a quiet path attached to core")
	}
	for i := 0; i < 2; i++ {
		_, err := ownerCall(t, owner, "chat.status", `{}`)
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
	if _, err := ownerCall(t, owner, "chat.send", sendPayload); err != nil {
		t.Fatalf("send after join: %v", err)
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
	if _, err := ownerCall(t, owner, "chat.send_budget", `{}`); err != nil {
		t.Fatal(err)
	}
	first, err := ownerCall(t, owner, "chat.send", sendPayload)
	if err != nil {
		t.Fatal(err)
	}
	updates, _ := first["instruction_updates"].([]connectorchat.Instruction)
	if len(updates) != 1 || updates[0].Text != "coordinate" {
		t.Fatalf("first result = %v", first)
	}
	if second, _ := ownerCall(t, owner, "chat.send", sendPayload); second["instruction_updates"] != nil {
		t.Fatal("instructions repeated")
	}
	fixture.room(0).fenceWith(nil) // transport loss: a fresh room with the same settings
	waitFor(t, "retirement", func() bool { owner.mu.Lock(); defer owner.mu.Unlock(); return owner.active == nil })
	if again, err := ownerCall(t, owner, "chat.send", sendPayload); err != nil || again["instruction_updates"] != nil {
		t.Fatalf("after replacement = %v, %v", again, err)
	}
	fixture.mu.Lock()
	fixture.instructions = []connectorchat.Instruction{{ChannelID: "chn_global", Text: "new rules", Revision: 2}}
	fixture.mu.Unlock()
	fixture.room(1).fenceWith(nil)
	waitFor(t, "second retirement", func() bool { owner.mu.Lock(); defer owner.mu.Unlock(); return owner.active == nil })
	changed, err := ownerCall(t, owner, "chat.send", sendPayload)
	updates, _ = changed["instruction_updates"].([]connectorchat.Instruction)
	if err != nil || len(updates) != 1 || updates[0].Text != "new rules" {
		t.Fatalf("changed instructions = %v, %v", changed, err)
	}
}

// A private budget lookup, a failed call and a hook never consume pending
// instructions; an oversized presentation stays pending.
func TestOwnerPresentationIsNotConsumedByPrivateOrOversizedResults(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	if _, err := ownerCall(t, owner, "chat.send_budget", `{}`); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerCall(t, owner, "chat.onboard", `{}`); err != nil {
		t.Fatal(err)
	}
	if value, _ := ownerCall(t, owner, "chat.send", sendPayload); value["instruction_updates"] == nil {
		t.Fatal("private calls consumed the first presentation")
	}
	fixture.mu.Lock()
	fixture.instructions = []connectorchat.Instruction{{ChannelID: "chn_global", Text: strings.Repeat("x", maximumPayloadBytes), Revision: 2}}
	fixture.mu.Unlock()
	fixture.room(0).fenceWith(nil)
	waitFor(t, "retirement", func() bool { owner.mu.Lock(); defer owner.mu.Unlock(); return owner.active == nil })
	value, err := ownerCall(t, owner, "chat.send", sendPayload)
	if err != nil || value["message_id"] != "msg_test" || value["instruction_updates"] != nil {
		t.Fatalf("oversized presentation changed the send: %v, %v", value, err)
	}
	owner.mu.Lock()
	pending := len(owner.presentation.pendingList())
	owner.mu.Unlock()
	if pending != 1 {
		t.Fatal("an oversized update was dropped instead of kept pending")
	}
}

// A dismissal fences the attachment: delivery stops, the cause is cached, and
// only an explicit join attaches a fresh room.
func TestOwnerFenceStopsDeliveryAndOnlyJoinReattaches(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	mustJoin(t, owner, "j1")
	fixture.room(0).fenceWith(localroom.ErrMemberDismissed)
	waitFor(t, "retirement", func() bool { return fixture.room(0).closeCount() == 1 })
	if value, _ := ownerCall(t, owner, "delivery.claim", `{}`); value["input"] != nil {
		t.Fatal("a fenced attachment claimed input")
	}
	builds := fixture.buildCount()
	if _, err := ownerCall(t, owner, "chat.status", `{}`); !errors.Is(err, localroom.ErrMemberDismissed) {
		t.Fatalf("status after dismissal = %v", err)
	}
	if fixture.buildCount() != builds {
		t.Fatal("a cached dismissal reached core again")
	}
	if value := mustJoin(t, owner, "j2"); value["outcome"] != "joined_ready" || fixture.buildCount() != builds+1 {
		t.Fatalf("rejoin = %v", value)
	}
}

// A native call that began on a retired attachment gates the next
// attachment's delivery until its finish arrives; join does not wait for it,
// and a finish whose old proof cannot be recorded still settles locally.
func TestOwnerOldNativeCallGatesNextDelivery(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	fixture.nextRoom = func() *ownerRoom {
		room := inputRoom("live", "normal", 1)
		room.started.Input.ID = fmt.Sprintf("inp_%d", len(fixture.rooms)+1)
		return &ownerRoom{persistentFakeRoom: room, fence: make(chan struct{})}
	}
	mustJoin(t, owner, "j1")
	claimed, err := ownerCall(t, owner, "delivery.claim", `{}`)
	if err != nil || claimed["input"] == nil {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	input := claimed["input"].(map[string]any)
	generation := input["generation"].(string)
	if _, err := ownerCall(t, owner, "delivery.effect_started", fmt.Sprintf(`{"generation":%q,"input_id":%q}`, generation, input["input_id"])); err != nil {
		t.Fatal(err)
	}
	old := fixture.room(0)
	old.finishErr = errors.New("old session revoked")
	old.fenceWith(nil)
	waitFor(t, "retirement", func() bool { return old.closeCount() == 1 })

	joined := mustJoin(t, owner, "j2")
	if joined["outcome"] != "joined_offline" || !strings.Contains(fmt.Sprint(joined["reason"]), "still finishing") {
		t.Fatalf("join during an unsettled native call = %v", joined)
	}
	if value, _ := ownerCall(t, owner, "delivery.claim", `{}`); value["input"] != nil {
		t.Fatal("a new delivery started before the old native call settled")
	}
	if _, err := ownerCall(t, owner, "delivery.effect_started", fmt.Sprintf(`{"generation":%q,"input_id":%q}`, generation, input["input_id"])); err == nil {
		t.Fatal("a retired attachment began a native effect")
	}
	finish := fmt.Sprintf(`{"generation":%q,"input_id":%q,"outcome":"succeeded","native_message_id":%q,"delivery":"queue"}`, generation, input["input_id"], input["native_message_id"])
	recorded, err := ownerCall(t, owner, "delivery.finish", finish)
	if err != nil || recorded["recorded"] != false {
		t.Fatalf("old finish = %v, %v", recorded, err)
	}
	next, err := ownerCall(t, owner, "delivery.claim", `{}`)
	if err != nil || next["input"] == nil || next["input"].(map[string]any)["input_id"] != "inp_2" {
		t.Fatalf("delivery after settlement = %v, %v", next, err)
	}
	// A finish naming an unknown generation releases nothing.
	if _, err := ownerCall(t, owner, "delivery.finish", `{"generation":"other","input_id":"inp_2","outcome":"failed"}`); err == nil {
		t.Fatal("an unknown generation was accepted")
	}
}

// A retired attachment can never begin a native effect, even for input it had
// claimed but not started; the plugin reports that as definitely not invoked.
func TestOwnerRetiredAttachmentCannotBeginAnEffect(t *testing.T) {
	owner, fixture := newOwnerFixture(t, false)
	fixture.nextRoom = func() *ownerRoom {
		return &ownerRoom{persistentFakeRoom: inputRoom("live", "normal", 1), fence: make(chan struct{})}
	}
	mustJoin(t, owner, "j1")
	claimed, err := ownerCall(t, owner, "delivery.claim", `{}`)
	if err != nil || claimed["input"] == nil {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	input := claimed["input"].(map[string]any)
	old := fixture.room(0)
	old.fenceWith(nil)
	waitFor(t, "retirement", func() bool { return old.closeCount() == 1 })
	if _, err := ownerCall(t, owner, "delivery.effect_started", fmt.Sprintf(`{"generation":%q,"input_id":%q}`, input["generation"], input["input_id"])); err == nil {
		t.Fatal("a retired attachment began a native effect")
	}
	owner.mu.Lock()
	ready := owner.nativeReadyLocked()
	owner.mu.Unlock()
	if !ready {
		t.Fatal("an input that never started gates delivery")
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
		_, err := ownerCall(t, owner, "chat.status", `{}`)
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
	if _, err := ownerCall(t, owner, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("detach failed")
	fixture.room(0).closeErr = failure
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := owner.Close(ctx)
		cancel()
		if !errors.Is(err, failure) {
			t.Fatalf("close %d = %v", i, err)
		}
	}
	if fixture.room(0).closeCount() != 1 {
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
	if _, err := ownerCall(t, owner, "chat.status", `{}`); err != nil || fixture.buildCount() != 3 {
		t.Fatalf("status after stopping = %v builds=%d", err, fixture.buildCount())
	}

	exhausted, always := newOwnerFixture(t, true)
	exhausted.stopping = owner.stopping
	always.buildHook = func(context.Context, int) error { return stoppingErr }
	if _, err := ownerCall(t, exhausted, "chat.status", `{}`); !errors.Is(err, stoppingErr) || always.buildCount() != stoppingRetries {
		t.Fatalf("exhausted = %v builds=%d", err, always.buildCount())
	}

	other, once := newOwnerFixture(t, true)
	other.stopping = owner.stopping
	once.buildHook = func(context.Context, int) error { return errors.New("forbidden") }
	if _, err := ownerCall(t, other, "chat.status", `{}`); err == nil || once.buildCount() != 1 {
		t.Fatalf("other error retried: builds=%d", once.buildCount())
	}
}

// The bridge reports ready while its startup attachment is still blocked.
func TestBYOCBridgeIsReadyBeforeAttachment(t *testing.T) {
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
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
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid())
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

// A retirement whose admitted operation is still running keeps the next
// attachment's delivery closed, even with no native call outstanding.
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
	if joined["outcome"] != "joined_offline" {
		t.Fatalf("join while the old attachment still drains = %v", joined)
	}
	if value, _ := ownerCall(t, owner, "delivery.claim", `{}`); value["input"] != nil {
		t.Fatal("delivery opened before the old attachment drained")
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

// An in-place lease replacement keeps an unsettled native call captured: no
// new input is offered until its finish arrives, which settles it even when
// its proof can no longer be written.
func TestOwnerLeaseChangeKeepsNativeDrain(t *testing.T) {
	for _, proofFails := range []bool{false, true} {
		owner, fixture := newOwnerFixture(t, true)
		fixture.nextRoom = func() *ownerRoom {
			return &ownerRoom{persistentFakeRoom: inputRoom("live", "normal", 1), fence: make(chan struct{})}
		}
		if _, err := ownerCall(t, owner, "chat.status", `{}`); err != nil {
			t.Fatal(err)
		}
		claimed, err := ownerCall(t, owner, "delivery.claim", `{}`)
		if err != nil || claimed["input"] == nil {
			t.Fatalf("claim = %v, %v", claimed, err)
		}
		input := claimed["input"].(map[string]any)
		if _, err := ownerCall(t, owner, "delivery.effect_started", fmt.Sprintf(`{"generation":%q,"input_id":%q}`, input["generation"], input["input_id"])); err != nil {
			t.Fatal(err)
		}
		room := fixture.room(0)
		room.generation++ // the logical session was replaced in place
		next := *room.started.Input
		next.ID = "inp_replacement"
		room.started.Input = &next
		if proofFails {
			room.finishErr = inputStartFailure("stale_session")
		}
		if value, _ := ownerCall(t, owner, "delivery.claim", `{}`); value["input"] != nil {
			t.Fatal("a lease replacement offered new input before the old call settled")
		}
		finish := fmt.Sprintf(`{"generation":%q,"input_id":%q,"outcome":"succeeded","native_message_id":%q,"delivery":"queue"}`, input["generation"], input["input_id"], input["native_message_id"])
		recorded, err := ownerCall(t, owner, "delivery.finish", finish)
		if err != nil || recorded["recorded"] != !proofFails {
			t.Fatalf("finish after lease change (proof fails=%v) = %v, %v", proofFails, recorded, err)
		}
		room.finishErr = nil
		next2, err := ownerCall(t, owner, "delivery.claim", `{}`)
		if err != nil || next2["input"] == nil || next2["input"].(map[string]any)["input_id"] != "inp_replacement" {
			t.Fatalf("claim after settlement = %v, %v", next2, err)
		}
	}
}

type changingSnapshotRoom struct{ *ownerRoom }

func (r *changingSnapshotRoom) Snapshot(context.Context) (map[string]any, error) {
	r.attachment.Instructions = []connectorchat.Instruction{{ChannelID: "chn_global", Text: "new", Revision: 2}}
	return map[string]any{"through_sequence": json.Number("0")}, nil
}

// An explicit read consumes exactly the settings it showed: a newer revision
// that arrived during the call stays pending.
func TestOwnerExplicitReadKeepsUnshownRevision(t *testing.T) {
	owner, _ := newOwnerFixture(t, true)
	room := &changingSnapshotRoom{newOwnerRoom("mem_00000000000000000000000004", initialInstructions)}
	owner.factory = func(context.Context, context.Context) (ownedRoom, error) { return room, nil }
	value, err := ownerCall(t, owner, "chat.status", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := value["instructions"].([]connectorchat.Instruction)
	if len(shown) != 1 || shown[0].Revision != 1 {
		t.Fatalf("status showed %v", shown)
	}
	updates, _ := value["instruction_updates"].([]connectorchat.Instruction)
	owner.mu.Lock()
	pending := owner.presentation.pendingList()
	owner.mu.Unlock()
	revision2 := len(pending) == 1 && pending[0].Revision == 2 || len(updates) == 1 && updates[0].Revision == 2
	if !revision2 {
		t.Fatalf("revision 2 was consumed unshown: updates=%v pending=%v", updates, pending)
	}
}

// An explicit read too large to deliver consumes nothing.
func TestOwnerOversizedExplicitReadKeepsPending(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	fixture.instructions = []connectorchat.Instruction{{ChannelID: "chn_global", Text: strings.Repeat("x", maximumPayloadBytes), Revision: 1}}
	response := encodeBridgeResult(bridgeFrame{Version: 1, Kind: "request", ID: "oversized"}, func() (any, error) {
		return owner.dispatch(context.Background(), "chat.read_instructions", json.RawMessage(`{}`))
	})
	if response.Error == nil || response.Error.Code != "response_too_large" {
		t.Fatalf("oversized read = %+v", response)
	}
	owner.mu.Lock()
	pending := owner.presentation.pendingList()
	owner.mu.Unlock()
	if len(pending) != 1 {
		t.Fatal("an undeliverable explicit read drained the pending instructions")
	}
}

// The first successful status, send or acknowledge presents the exact
// instructions once; the next result does not repeat them.
func TestOwnerFirstResultPresentsExactInstructions(t *testing.T) {
	for _, call := range []struct{ method, payload string }{
		{"chat.status", `{}`}, {"chat.send", sendPayload}, {"chat.acknowledge", `{"through_sequence":1}`},
	} {
		owner, _ := newOwnerFixture(t, true)
		first, err := ownerCall(t, owner, call.method, call.payload)
		if err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
		shown, _ := first["instruction_updates"].([]connectorchat.Instruction)
		if call.method == "chat.status" {
			shown, _ = first["instructions"].([]connectorchat.Instruction)
			if first["instruction_updates"] != nil {
				t.Fatal("status repeated the instructions it showed")
			}
		}
		if len(shown) != 1 || shown[0].ChannelID != "chn_global" || shown[0].Text != "coordinate" || shown[0].Revision != 1 {
			t.Fatalf("%s first result = %v", call.method, first)
		}
		again, _ := ownerCall(t, owner, "chat.send", sendPayload)
		if again["instruction_updates"] != nil {
			t.Fatalf("%s: instructions repeated", call.method)
		}
	}
}

// Join reports ready only after a live check of the attachment.
func TestOwnerJoinChecksACachedAttachmentLive(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	if _, err := ownerCall(t, owner, "chat.status", `{}`); err != nil {
		t.Fatal(err)
	}
	fixture.room(0).ensure = func() error { return errors.New("lease revoked") }
	joined := mustJoin(t, owner, "j1")
	if joined["outcome"] != "joined_offline" || !strings.Contains(fmt.Sprint(joined["reason"]), "lease revoked") {
		t.Fatalf("join over a revoked cached lease = %v", joined)
	}

	fenced, fencedFixture := newOwnerFixture(t, true)
	if _, err := ownerCall(t, fenced, "chat.status", `{}`); err != nil {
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
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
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
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid())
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
