package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
)

func ownerFixture(t *testing.T) *bridgeOwner {
	t.Helper()
	o := newBridgeOwner(context.Background(), Hello{SessionID: testCopilotSession})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := o.Close(ctx); err != nil {
			t.Errorf("owner cleanup: %v", err)
		}
	})
	return o
}

type copilotOwnMemberFunc func() connectorchat.Member

func (fn copilotOwnMemberFunc) OwnMember() connectorchat.Member { return fn() }

func TestCopilotRetiredDuringOwnMemberPauseReadNeverSubmits(t *testing.T) {
	o := ownerFixture(t)
	calls := 0
	o.onWake = func(connectorchat.WakePrompt) { calls++ }
	r, _, _ := ownerRoom(t, o.ctx)
	read := false
	member := copilotOwnMemberFunc(func() connectorchat.Member { read = true; r.Fence(); return connectorchat.Member{Membership: "active"} })
	o.handoverWake(context.Background(), r, member, connectorchat.MailboxWake{Generation: r.SessionGeneration(), MailboxSummary: connectorchat.MailboxSummary{UnreadTotal: 1}})
	if !read || calls != 0 {
		t.Fatalf("pause read=%v native calls=%d", read, calls)
	}
}

func ownerRoom(t *testing.T, parent context.Context) (*copilotRoom, *instructionTransport, []instruction) {
	t.Helper()
	initial := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "Use exact evidence.", Revision: 1}}
	transport := &instructionTransport{instructions: append([]instruction(nil), initial...)}
	room := newTransportRoomWithLifetime(t, parent, transport, sharedRoomOptions{instructions: initial})
	return room, transport, initial
}

func ownerCall(t *testing.T, o *bridgeOwner, method string, payload json.RawMessage) any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	value, err := o.dispatch(ctx, method, payload)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return value
}

func ownerAwait(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bounded owner wait did not complete")
	}
}

func TestCopilotBridgeUnenrolledStartupAndPrivateCallsAreQuiet(t *testing.T) {
	o := ownerFixture(t)
	var calls atomic.Int32
	entered := make(chan struct{})
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		return nil, localroom.ErrNotEnrolled
	}
	o.start()
	ownerAwait(t, entered)
	for i := 0; i < 3; i++ {
		for _, method := range []string{"bridge.ping", "chat.onboard", "chat.instruction_updates"} {
			ownerCall(t, o, method, json.RawMessage(`{}`))
		}
		value := ownerCall(t, o, "session.signal", json.RawMessage(`{"kind":"idle"}`)).(map[string]any)
		if value["recorded"] != false {
			t.Fatal("unattached hook was recorded")
		}
		_, err := o.dispatch(context.Background(), "chat.send", instructionPayload("chat.send"))
		if !errors.Is(err, localroom.ErrNotEnrolled) || !strings.Contains(err.Error(), "teamup_join") {
			t.Fatalf("unenrolled ordinary call: %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("quiet calls made %d setups", calls.Load())
	}
	if _, err := o.dispatch(context.Background(), "chat.onboard", json.RawMessage(`{"unexpected":true}`)); err == nil {
		t.Fatal("unattached onboarding accepted a malformed payload")
	}
	o.mu.Lock()
	o.refusalUntil = time.Now().Add(-time.Second)
	o.mu.Unlock()
	_, _ = o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
	if calls.Load() != 2 {
		t.Fatal("foreground did not recheck after cache expiry")
	}
}

func TestCopilotBridgeJoinValidatesIdentityAndBypassesRefusal(t *testing.T) {
	o := ownerFixture(t)
	var enrolls atomic.Int32
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		enrolls.Add(1)
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: "mem_00000000000000000000000008", AuthorityEpoch: 1, EnrollmentRevision: 3}, nil
	}
	o.factory = func(_, life context.Context) (*copilotRoom, error) { r, _, _ := ownerRoom(t, life); return r, nil }
	for _, payload := range []string{
		`{"idempotency_key":"bad key"}`,
		`{"idempotency_key":"J1","session_id":"other"}`,
		`{"idempotency_key":"J1","session_id":""}`,
		`{"idempotency_key":"J1","subject":"other"}`,
	} {
		if _, err := o.dispatch(context.Background(), "chat.join", json.RawMessage(payload)); err == nil {
			t.Fatalf("accepted %s", payload)
		}
	}
	if enrolls.Load() != 0 {
		t.Fatal("invalid join reached enrollment")
	}
	o.mu.Lock()
	o.refusal = localroom.ErrNotEnrolled
	o.refusalUntil = time.Now().Add(time.Hour)
	o.mu.Unlock()
	joined := ownerCall(t, o, "chat.join", json.RawMessage(`{"idempotency_key":"J1","session_id":null}`)).(map[string]any)
	if joined["outcome"] != "joined_ready" || joined["access"] != "push" || joined["presence_scope"] != "extension_instance" || enrolls.Load() != 1 {
		t.Fatalf("join result: %#v", joined)
	}
	if len(decodedInstructionUpdates(t, joined)) != 0 {
		t.Fatal("join consumed ordinary instruction queue")
	}
	first := ownerCall(t, o, "chat.send", instructionPayload("chat.send"))
	if len(decodedInstructionUpdates(t, first)) != 1 {
		t.Fatal("first send did not present instructions")
	}
	if updates := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); len(updates) != 0 {
		t.Fatal("instructions repeated")
	}
}

func TestCopilotBridgeJoinReportsCurrentRefusalsWithoutAttaching(t *testing.T) {
	for _, outcome := range []localroom.JoinOutcome{localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned} {
		t.Run(string(outcome), func(t *testing.T) {
			o := ownerFixture(t)
			o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{Outcome: outcome, Replayed: true}, nil
			}
			o.factory = func(context.Context, context.Context) (*copilotRoom, error) {
				t.Error("refused join attached")
				return nil, errors.New("unexpected setup")
			}
			v := ownerCall(t, o, "chat.join", json.RawMessage(`{"idempotency_key":"J1"}`)).(map[string]any)
			if v["outcome"] != string(outcome) || v["replayed"] != true {
				t.Fatalf("%#v", v)
			}
		})
	}
}

func TestCopilotBridgeCloseCancelsActualSetupAndOwnsALateRoom(t *testing.T) {
	o := ownerFixture(t)
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	// A live room the cancelled setup deliberately returns late.
	late, _, _ := ownerRoom(t, context.Background())
	o.factory = func(setup, life context.Context) (*copilotRoom, error) {
		close(entered)
		<-setup.Done()
		close(cancelled)
		<-release
		return late, nil
	}
	o.start()
	ownerAwait(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := o.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unfinished close: %v", err)
	}
	ownerAwait(t, cancelled)
	close(release)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if err := o.Close(ctx2); err != nil {
		t.Fatal(err)
	}
	if !roomFenced(late) {
		t.Fatal("late handle was not fenced and cleaned")
	}
	if _, err := o.dispatch(context.Background(), "chat.join", json.RawMessage(`{"idempotency_key":"after-close"}`)); err == nil {
		t.Fatal("closed owner enrolled")
	}
}

func TestCopilotBridgeCloseCancelsJoinAndPreservesAnAppliedOutcome(t *testing.T) {
	o := ownerFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	o.enroll = func(ctx context.Context, _ string) (localroom.JoinResult, error) {
		close(entered)
		select {
		case <-ctx.Done():
		case <-release:
		}
		// The transaction committed before its cancellation was observed.
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: "mem_00000000000000000000000008", AuthorityEpoch: 1}, nil
	}
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) {
		t.Error("late join attached")
		return nil, errors.New("unexpected setup")
	}
	done := make(chan struct{})
	var result any
	var joinErr error
	go func() {
		defer close(done)
		result, joinErr = o.dispatch(context.Background(), "chat.join", json.RawMessage(`{"idempotency_key":"J1"}`))
	}()
	ownerAwait(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := o.Close(ctx); err != nil {
		t.Fatal(err)
	}
	ownerAwait(t, done)
	if joinErr != nil || result.(map[string]any)["outcome"] != "joined_offline" {
		t.Fatalf("committed join: %#v %v", result, joinErr)
	}
}

func TestCopilotBridgeReplacementKeepsInstructionsIndependentOfRoom(t *testing.T) {
	o := ownerFixture(t)
	var rooms []*copilotRoom
	o.factory = func(_, life context.Context) (*copilotRoom, error) {
		r, _, _ := ownerRoom(t, life)
		rooms = append(rooms, r)
		return r, nil
	}
	first := ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	if len(decodedInstructionUpdates(t, first)) != 1 {
		t.Fatal("initial context absent")
	}
	dismissRoom(t, rooms[0])
	o.mu.Lock()
	a := o.active
	if a != nil {
		o.retireLocked(a)
	}
	retired := o.retired[0]
	o.mu.Unlock()
	ownerAwait(t, retired.done)
	o.mu.Lock()
	o.refusalUntil = time.Now().Add(-time.Second)
	o.mu.Unlock()
	second := ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	if len(decodedInstructionUpdates(t, second)) != 0 {
		t.Fatal("replacement repeated initial context")
	}
	o.mu.Lock()
	o.syncInstructionsLocked([]instruction{{ChannelID: "chn_00000000000000000000000040", Text: "changed", Revision: 2}})
	o.syncInstructionsLocked([]instruction{{ChannelID: "chn_00000000000000000000000040", Text: "latest", Revision: 3}})
	o.mu.Unlock()
	o.mu.Lock()
	coalesced := append([]instruction(nil), o.pendingInstructions...)
	o.mu.Unlock()
	if len(coalesced) != 1 || coalesced[0].Revision != 3 {
		t.Fatalf("coalesced context: %#v", coalesced)
	}
	o.mu.Lock()
	o.syncInstructionsLocked(nil)
	removed := append([]instruction(nil), o.pendingInstructions...)
	o.mu.Unlock()
	if len(removed) != 1 || !removed[0].Removed {
		t.Fatal("removal lost")
	}
}

func TestCopilotBridgeOwnerPresentationRetainsContextOnFailuresAndOverflow(t *testing.T) {
	for _, first := range []string{"chat.status", "chat.send"} {
		t.Run(first, func(t *testing.T) {
			o := ownerFixture(t)
			r, wire, initial := ownerRoom(t, o.ctx)
			o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
			wire.failSend = true
			if _, err := o.dispatch(context.Background(), "chat.send", instructionPayload("chat.send")); err == nil {
				t.Fatal("failed send succeeded")
			}
			wire.mu.Lock()
			wire.failSend = false
			wire.mu.Unlock()
			for _, private := range []string{"chat.instruction_updates"} {
				ownerCall(t, o, private, json.RawMessage(`{}`))
			}
			if got := decodedInstructionUpdates(t, ownerCall(t, o, first, instructionPayload(first))); !reflect.DeepEqual(got, initial) {
				t.Fatalf("first context: %#v", got)
			}
			if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); len(got) != 0 {
				t.Fatal("context repeated")
			}
		})
	}
	o := ownerFixture(t)
	done := make(chan struct{})
	close(done)
	o.retired = append(o.retired, &bridgeAttachment{done: done, err: errors.New(strings.Repeat("y", MaxBridgePayloadBytes))})
	defer func() { o.retired = nil }() // presentation-only record, even on failure
	value := map[string]any{"accepted": true}
	o.decorate(value)
	if len(value) != 1 || o.retired[0].reported {
		t.Fatal("overflow changed success or consumed the cleanup diagnostic")
	}
}

// The attachment passes each wake-up of its current session to the
// extension as the unread summary, and stops with its room.
func TestCopilotBridgePassesWakeUpsAsTheUnreadSummary(t *testing.T) {
	o := ownerFixture(t)
	prompts := make(chan connectorchat.WakePrompt, 4)
	o.onWake = func(prompt connectorchat.WakePrompt) { prompts <- prompt }
	r, _, _ := ownerRoom(t, o.ctx)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	fixtureOf(t, r).sendWake(t, r.Attachment().MemberID, "normal", "Alice")
	select {
	case prompt := <-prompts:
		if !strings.Contains(prompt.Summary, "1 unread") || !strings.Contains(prompt.Summary, "Alice") {
			t.Fatalf("wake prompt = %+v", prompt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no wake-up reached the extension")
	}
	o.mu.Lock()
	o.retireLocked(a)
	o.mu.Unlock()
	ownerAwait(t, a.done)
	select {
	case <-a.wakesDone:
	default:
		t.Fatal("a retired attachment kept its wake-ups running")
	}
}

func TestCopilotBridgeRetiredDuringWakePreparationNeverSubmits(t *testing.T) {
	o := ownerFixture(t)
	prompts := make(chan connectorchat.WakePrompt, 1)
	o.onWake = func(prompt connectorchat.WakePrompt) { prompts <- prompt }
	r, transport, _ := ownerRoom(t, o.ctx)
	transport.onInbox = r.Fence
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	fixtureOf(t, r).sendWake(t, r.Attachment().MemberID, "normal", "Alice")
	select {
	case prompt := <-prompts:
		t.Fatalf("retired room submitted after preparation: %+v", prompt)
	case <-time.After(100 * time.Millisecond):
	}
	o.mu.Lock()
	o.retireLocked(a)
	o.mu.Unlock()
	ownerAwait(t, a.done)
}

func TestCopilotBridgePausedOwnMemberNeverReadsLegacyFenceOrSubmits(t *testing.T) {
	o := ownerFixture(t)
	prompts := make(chan connectorchat.WakePrompt, 1)
	o.onWake = func(prompt connectorchat.WakePrompt) { prompts <- prompt }
	r, transport, _ := ownerRoom(t, o.ctx)
	transport.mu.Lock()
	transport.mailPaused = true
	transport.onFence = func() { t.Error("legacy delivery-fence read") }
	transport.mu.Unlock()
	if err := r.RefreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	fixtureOf(t, r).sendWake(t, r.Attachment().MemberID, "normal", "Alice")
	select {
	case prompt := <-prompts:
		t.Fatalf("paused member submitted: %+v", prompt)
	case <-time.After(100 * time.Millisecond):
	}
	o.mu.Lock()
	o.retireLocked(a)
	o.mu.Unlock()
	ownerAwait(t, a.done)
}

type ownerRoundTrip func(*http.Request) (*http.Response, error)

func (fn ownerRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestCopilotBridgeConcurrentCloseRetainsCleanupAndReportsItOnce(t *testing.T) {
	o := newBridgeOwner(context.Background(), Hello{SessionID: testCopilotSession})
	r, wire, _ := ownerRoom(t, o.ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	var deletes atomic.Int32
	setRoomTransport(t, r, ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodDelete {
			return wire.RoundTrip(req)
		}
		deletes.Add(1)
		close(entered)
		<-release
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"cleanup_failed"}}`))}, nil
	}))
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	results := make(chan error, 2)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		results <- o.Close(ctx)
	}()
	ownerAwait(t, entered)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		results <- o.Close(ctx)
	}()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = o.Close(ctx)
	})
	select {
	case err := <-results:
		t.Fatalf("Close completed before shared cleanup: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case err := <-results:
			if err == nil || !strings.Contains(err.Error(), "cleanup_failed") {
				t.Fatalf("stable cleanup: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent Close did not drain")
		}
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := o.Close(expired); err == nil || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "cleanup_failed") {
		t.Fatalf("completed Close with expired context: %v", err)
	}
	first, second := map[string]any{}, map[string]any{}
	o.decorate(first)
	o.decorate(second)
	if first["attachment_cleanup"] == nil || second["attachment_cleanup"] != nil || deletes.Load() != 1 {
		t.Fatalf("cleanup reporting repeated or missing: %#v %#v DELETEs=%d", first, second, deletes.Load())
	}
}

// Close cancels the operations it admitted, so a send still waiting for its
// response ends with a cancellation (its idempotency key makes a retry safe),
// and its late end cannot resurrect the fenced attachment.
func TestCopilotBridgeCloseCancelsAnInFlightSendWithoutResurrection(t *testing.T) {
	o := ownerFixture(t)
	r, wire, _ := ownerRoom(t, o.ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	setRoomTransport(t, r, ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		response, err := wire.RoundTrip(req)
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages" {
			close(entered)
			<-release
		}
		return response, err
	}))
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	done := make(chan struct{})
	var result any
	var sendErr error
	go func() {
		defer close(done)
		result, sendErr = o.dispatch(context.Background(), "chat.send", instructionPayload("chat.send"))
	}()
	ownerAwait(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := o.Close(ctx); err != nil {
		t.Fatalf("Close with an in-flight send: %v", err)
	}
	ownerAwait(t, done)
	if value, _ := result.(map[string]any); !errors.Is(sendErr, context.Canceled) || value != nil {
		t.Fatalf("in-flight send outcome: %#v %v", result, sendErr)
	}
	if !roomFenced(r) || r.Connected() {
		t.Fatal("late send end resurrected attachment")
	}
}

func TestCopilotBridgeStartupAndForegroundShareOneAttachment(t *testing.T) {
	o := ownerFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	var calls atomic.Int32
	o.factory = func(setup, life context.Context) (*copilotRoom, error) {
		calls.Add(1)
		close(entered)
		select {
		case <-release:
		case <-setup.Done():
			return nil, setup.Err()
		}
		r, _, _ := ownerRoom(t, life)
		return r, nil
	}
	o.start()
	ownerAwait(t, entered)
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
	}()
	close(release)
	ownerAwait(t, done)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("shared setup: calls=%d err=%v", calls.Load(), err)
	}
}

func TestCopilotBridgeLifetimeWatcherRetiresOnlyItsCurrentRoom(t *testing.T) {
	o := ownerFixture(t)
	old, wire, _ := ownerRoom(t, o.ctx)
	var deletes atomic.Int32
	setRoomTransport(t, old, ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			deletes.Add(1)
		}
		return wire.RoundTrip(req)
	}))
	var calls atomic.Int32
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { calls.Add(1); return old, nil }
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	o.mu.Lock()
	previous := o.active
	o.mu.Unlock()
	dismissRoom(t, old)
	ownerAwait(t, previous.done) // only the lifetime watcher can retire it here
	_, err := o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
	if !errors.Is(err, localroom.ErrMemberDismissed) || calls.Load() != 1 {
		t.Fatalf("fenced attachment reused: %v calls=%d", err, calls.Load())
	}
	fresh, _, _ := ownerRoom(t, o.ctx)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return fresh, nil }
	o.mu.Lock()
	o.refusalUntil = time.Now().Add(-time.Second)
	o.mu.Unlock()
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	o.mu.Lock()
	current := o.active
	o.retireLocked(previous)
	unchanged := o.active == current && o.refusal == nil
	o.mu.Unlock()
	if !unchanged || roomFenced(fresh) || deletes.Load() != 0 {
		t.Fatal("late old watcher took replacement ownership or deleted a retired session")
	}
}

func TestCopilotBridgeAlreadyFencedSetupReturnsAndCachesItsTypedRefusal(t *testing.T) {
	o := ownerFixture(t)
	r, _, _ := ownerRoom(t, o.ctx)
	dismissRoom(t, r)
	var calls atomic.Int32
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { calls.Add(1); return r, nil }
	for i := 0; i < 2; i++ {
		_, err := o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
		if !errors.Is(err, localroom.ErrMemberDismissed) || !strings.Contains(err.Error(), connectorchat.DismissedMembershipHint) {
			t.Fatalf("already fenced setup: %v", err)
		}
	}
	o.mu.Lock()
	current := o.active
	o.mu.Unlock()
	if current != nil || calls.Load() != 1 {
		t.Fatal("fenced setup was installed or retried inside refusal window")
	}
}

// An explicit instruction read returns a body above the result budget whole
// and marked oversized, and consumes only the pending updates it presented.
func TestCopilotBridgeExplicitInstructionReadPresentsWholeAndConsumesWhatItShowed(t *testing.T) {
	o := ownerFixture(t)
	r, wire, _ := ownerRoom(t, o.ctx)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	large := strings.Repeat("x", 100<<10)
	wire.mu.Lock()
	wire.instructions = []instruction{{ChannelID: "chn_00000000000000000000000040", Revision: 2, Text: large}}
	wire.mu.Unlock()
	text, ok := ownerCall(t, o, "chat.instructions", json.RawMessage(`{}`)).(string)
	if !ok || !strings.Contains(text, "[oversized result") || !strings.Contains(text, large) {
		t.Fatalf("explicit read was not whole and marked: %.200q", text)
	}
	if updates := decodedInstructionUpdates(t, ownerCall(t, o, "chat.send", instructionPayload("chat.send"))); len(updates) != 0 {
		t.Fatalf("presented context repeated on send: %v", updates)
	}
}

// A committed send whose receipt fills the result budget stays whole and
// successful; the pending context waits for the next result.
func TestCopilotBridgeCommittedSendOverflowKeepsOwnerContextForTheNextResult(t *testing.T) {
	o := ownerFixture(t)
	r, wire, initial := ownerRoom(t, o.ctx)
	wire.sendPadding = strings.Repeat("p", 70<<10)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	text, ok := ownerCall(t, o, "chat.send", instructionPayload("chat.send")).(string)
	if !ok || !strings.Contains(text, `"message"`) || len(decodedInstructionUpdates(t, text)) != 0 || len(o.pendingInstructions) != 1 {
		t.Fatal("instruction overflow changed committed send or drained pending context")
	}
	if updates := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); !reflect.DeepEqual(updates, initial) {
		t.Fatalf("retained context: %#v", updates)
	}
}

func TestCopilotBridgeOlderExplicitReadCannotConsumeANewerInstruction(t *testing.T) {
	o := ownerFixture(t)
	old := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "old", Revision: 1}}
	newer := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "newer", Revision: 2}}
	o.mu.Lock()
	o.syncInstructionsLocked(old)
	o.syncInstructionsLocked(newer)
	o.consumeSelectedLocked(old)
	pending := append([]instruction(nil), o.pendingInstructions...)
	o.mu.Unlock()
	if !reflect.DeepEqual(pending, newer) {
		t.Fatalf("old read consumed newer update: %#v", pending)
	}
}

func TestCopilotRoomOutlivesItsSetupRequest(t *testing.T) {
	setup, cancelSetup := context.WithCancel(connectorchat.Passive(context.Background()))
	r := newTransportRoom(t, &instructionTransport{}, sharedRoomOptions{setup: setup})
	cancelSetup()
	if _, err := r.snapshot(context.Background()); err != nil || roomFenced(r) {
		t.Fatalf("the ended setup request retired the room: %v", err)
	}
	if fixtureOf(t, r).bootstrapCount() != 1 {
		t.Fatal("the ended setup request forced a reattachment")
	}
}

// mailboxTransport answers the shared fixture's mailbox requests.
type mailboxTransport struct {
	mu           sync.Mutex
	messageID    string
	acknowledged []string
	seen         []string
}

func (transport *mailboxTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var value any
	switch {
	case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/inbox:seen"):
		if request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			return nil, errors.New("seen is not passive")
		}
		var body struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(request.Body).Decode(&body)
		transport.seen = append(transport.seen, body.IDs...)
		value = map[string]any{"items": []any{}}
	case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/inbox"):
		value = map[string]any{"messages": []map[string]any{{
			"id": transport.messageID, "accepted_sequence": 3, "sender_member_id": "mem_owner", "channel_id": "chn_00000000000000000000000040",
			"recipient_member_ids": []string{"mem_00000000000000000000000008"}, "priority": "normal", "complete": true, "created_at": "2026-10-11T01:00:00Z",
			"content":    map[string]any{"format": "text/plain", "text": "Review <this> & \"that\"."},
			"read_state": []map[string]any{{"member_id": "mem_00000000000000000000000008", "state": "unread"}},
		}}, "notices": []any{}, "has_more": false, "next_after_sequence": 3, "unread_total": 1, "unread_priority": 0, "unread_notices": 0}
	case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/inbox:acknowledge"):
		var body struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(request.Body).Decode(&body)
		transport.acknowledged = append(transport.acknowledged, body.IDs...)
		items := []map[string]any{}
		for _, id := range body.IDs {
			items = append(items, map[string]any{"id": id, "state": "acknowledged", "acknowledged_at": "2026-10-11T01:01:00Z"})
		}
		value = map[string]any{"items": items}
	default:
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"not_found"}}`)), Header: make(http.Header)}, nil
	}
	encoded, _ := json.Marshal(value)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(encoded)), Header: make(http.Header)}, nil
}

// The bridge's mailbox tools return the rendered text itself, which the
// extension shows verbatim; reading acknowledges nothing; acknowledge sends
// exactly the submitted IDs; invalid input never attaches.
func TestCopilotBridgeMailboxToolsRenderTextAndAcknowledgeExactIDs(t *testing.T) {
	messageID, err := identity.Generate("msg")
	if err != nil {
		t.Fatal(err)
	}
	o := ownerFixture(t)
	wire := &mailboxTransport{messageID: messageID}
	var builds atomic.Int32
	r := newTransportRoomWithLifetime(t, o.ctx, wire, sharedRoomOptions{})
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { builds.Add(1); return r, nil }
	if _, err := o.dispatch(context.Background(), "chat.acknowledge", json.RawMessage(`{"ids":[]}`)); err == nil || builds.Load() != 0 {
		t.Fatalf("invalid acknowledge: err=%v builds=%d", err, builds.Load())
	}
	value := ownerCall(t, o, "chat.inbox", json.RawMessage(`{}`))
	text, ok := value.(string)
	if !ok || !strings.Contains(text, "["+messageID+"]") || !strings.Contains(text, "Review <this> & \"that\".") {
		t.Fatalf("inbox result = %#v", value)
	}
	wire.mu.Lock()
	read := len(wire.acknowledged)
	seen := append([]string(nil), wire.seen...)
	wire.mu.Unlock()
	if len(seen) != 1 || seen[0] != messageID {
		t.Fatalf("presented IDs not reported seen: %v", seen)
	}
	if read != 0 {
		t.Fatal("reading the inbox acknowledged an entry")
	}
	receipt, ok := ownerCall(t, o, "chat.acknowledge", json.RawMessage(`{"ids":["`+messageID+`"]}`)).(string)
	wire.mu.Lock()
	acknowledged := append([]string(nil), wire.acknowledged...)
	wire.mu.Unlock()
	if !ok || len(acknowledged) != 1 || acknowledged[0] != messageID || !strings.Contains(receipt, `"acknowledged"`) {
		t.Fatalf("acknowledged %v, receipt %#v", acknowledged, receipt)
	}
}
