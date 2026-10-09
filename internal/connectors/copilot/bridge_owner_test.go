package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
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

func ownerRoom(parent context.Context) (*copilotRoom, *instructionTransport, []instruction) {
	r, wire, initial := instructionRoom()
	r.ctx, r.cancel = context.WithCancel(parent)
	r.subject, r.attachment.NativeSubject = testCopilotSession, testCopilotSession
	r.attachment.AuthorityEpoch = 1
	return r, wire, initial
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
		for _, method := range []string{"bridge.ping", "chat.onboard", "chat.instruction_updates", "delivery.claim"} {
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
	if _, err := o.dispatch(context.Background(), "delivery.claim", json.RawMessage(`{"unexpected":true}`)); err == nil {
		t.Fatal("unattached poll accepted a malformed payload")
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
	o.factory = func(_, life context.Context) (*copilotRoom, error) { r, _, _ := ownerRoom(life); return r, nil }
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
	var late *copilotRoom
	o.factory = func(setup, life context.Context) (*copilotRoom, error) {
		close(entered)
		<-setup.Done()
		close(cancelled)
		<-release // deliberately returns a handle after cancellation
		late, _, _ = ownerRoom(life)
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
	if late == nil || !late.isClosed() {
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
		r, _, _ := ownerRoom(life)
		rooms = append(rooms, r)
		return r, nil
	}
	first := ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	if len(decodedInstructionUpdates(t, first)) != 1 {
		t.Fatal("initial context absent")
	}
	rooms[0].markFenced(localroom.ErrMemberDismissed)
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
	o.syncInstructionsLocked([]instruction{{ChannelID: "chn_global", Text: "changed", Revision: 2}})
	o.syncInstructionsLocked([]instruction{{ChannelID: "chn_global", Text: "latest", Revision: 3}})
	o.mu.Unlock()
	value := map[string]any{"accepted": true}
	o.decorate(value, true)
	if updates := decodedInstructionUpdates(t, value); len(updates) != 1 || updates[0].Revision != 3 {
		t.Fatalf("coalesced context: %#v", updates)
	}
	o.mu.Lock()
	o.syncInstructionsLocked(nil)
	o.mu.Unlock()
	removed := map[string]any{}
	o.decorate(removed, true)
	if updates := decodedInstructionUpdates(t, removed); len(updates) != 1 || !updates[0].Removed {
		t.Fatal("removal lost")
	}
}

func TestCopilotBridgeOwnerPresentationRetainsContextOnFailuresAndOverflow(t *testing.T) {
	for _, first := range []string{"chat.status", "chat.send", "chat.acknowledge"} {
		t.Run(first, func(t *testing.T) {
			o := ownerFixture(t)
			r, wire, initial := ownerRoom(o.ctx)
			o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
			wire.failSend = true
			if _, err := o.dispatch(context.Background(), "chat.send", instructionPayload("chat.send")); err == nil {
				t.Fatal("failed send succeeded")
			}
			wire.mu.Lock()
			wire.failSend = false
			wire.mu.Unlock()
			for _, private := range []string{"chat.instruction_updates", "chat.send_budget"} {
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
	o.mu.Lock()
	o.syncInstructionsLocked([]instruction{{ChannelID: "chn_global", Text: strings.Repeat("x", MaxBridgePayloadBytes)}})
	o.mu.Unlock()
	done := make(chan struct{})
	close(done)
	o.retired = append(o.retired, &bridgeAttachment{done: done, err: errors.New(strings.Repeat("y", MaxBridgePayloadBytes))})
	defer func() { o.retired = nil }() // presentation-only record, even on failure
	value := map[string]any{"accepted": true}
	o.decorate(value, true)
	if len(value) != 1 || len(o.pendingInstructions) != 1 || o.retired[0].reported {
		t.Fatal("overflow changed success or consumed pending context/diagnostic")
	}
}

func TestCopilotBridgeJoinDoesNotWaitForAnOldSDKInvocation(t *testing.T) {
	o := ownerFixture(t)
	oldWire := &deliveryTransport{finishStatus: http.StatusServiceUnavailable}
	old := deliveryTestRoom(oldWire)
	old.ctx, old.cancel = context.WithCancel(o.ctx)
	old.subject, old.attachment.NativeSubject = testCopilotSession, testCopilotSession
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return old, nil }
	ownerCall(t, o, "delivery.claim", json.RawMessage(`{}`)) // unattached: quiet
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	claim := ownerCall(t, o, "delivery.claim", json.RawMessage(`{}`)).(map[string]any)
	if claim["input"] == nil {
		t.Fatal("no native claim")
	}
	input := a.state.active.Input.ID
	begin, _ := json.Marshal(map[string]any{"generation": a.state.generation, "input_id": input})
	ownerCall(t, o, "delivery.effect_started", begin)
	old.markFenced(localroom.ErrMemberDismissed)
	o.mu.Lock()
	if o.active == a {
		o.retireLocked(a)
	}
	o.mu.Unlock()
	ownerAwait(t, a.done)
	// A repeated start after fencing must not erase the pending SDK invocation.
	if err := a.state.beginEffect(old, a.state.generation, input); err == nil || !a.state.nativePending() {
		t.Fatal("late start erased native drain")
	}
	fresh, freshContext, _ := ownerRoom(o.ctx)
	freshNative := &deliveryTransport{}
	fresh.session.client.Transport = ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/deliveries" || strings.Contains(req.URL.Path, "delivery-inputs") {
			return freshNative.RoundTrip(req)
		}
		return freshContext.RoundTrip(req)
	})
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return fresh, nil }
	o.enroll = func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: "mem_00000000000000000000000008", AuthorityEpoch: 1}, nil
	}
	joined := ownerCall(t, o, "chat.join", json.RawMessage(`{"idempotency_key":"J2"}`)).(map[string]any)
	if joined["outcome"] != "joined_offline" {
		t.Fatalf("join during native drain: %#v", joined)
	}
	if v := ownerCall(t, o, "delivery.claim", json.RawMessage(`{}`)).(map[string]any); v["input"] != nil {
		t.Fatal("native overlap")
	}
	bad, _ := json.Marshal(nativeFinishInput{Generation: a.state.generation, InputID: input, Outcome: "failed"})
	if _, err := o.dispatch(context.Background(), "delivery.finish", bad); err == nil || !a.state.nativePending() {
		t.Fatal("invalid finish released native drain")
	}
	good, _ := json.Marshal(nativeFinishInput{Generation: a.state.generation, InputID: input, Outcome: "succeeded", NativeMessageID: "native-old"})
	if _, err := o.dispatch(context.Background(), "delivery.finish", good); err == nil {
		t.Fatal("revoked core proof falsely succeeded")
	}
	o.mu.Lock()
	ready := o.nativeReadyLocked()
	o.mu.Unlock()
	if !ready || a.state.nativePending() {
		t.Fatal("valid SDK settlement did not release local drain despite proof failure")
	}
	newClaim := ownerCall(t, o, "delivery.claim", json.RawMessage(`{}`)).(map[string]any)
	if newClaim["input"] == nil {
		t.Fatal("next existing poll did not resume push after settlement")
	}
	oldWire.mu.Lock()
	calls := oldWire.finishCalls
	oldWire.mu.Unlock()
	if calls != 1 {
		t.Fatalf("proof writes=%d; native effect must not replay", calls)
	}
}

func TestCopilotBridgeLeaseReplacementWithholdsPushUntilSDKSettlement(t *testing.T) {
	o := ownerFixture(t)
	r := deliveryTestRoom(&deliveryTransport{})
	r.ctx, r.cancel = context.WithCancel(o.ctx)
	r.subject, r.attachment.NativeSubject = testCopilotSession, testCopilotSession
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	ownerCall(t, o, "delivery.claim", json.RawMessage(`{}`))
	input := a.state.active.Input.ID
	if err := a.state.beginEffect(r, a.state.generation, input); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.session.generation++
	r.mu.Unlock()
	o.mu.Lock()
	ready := o.nativeReadyLocked()
	o.mu.Unlock()
	if ready {
		t.Fatal("a replacement lease advertised push with the old SDK promise pending")
	}
	_, err = o.dispatch(context.Background(), "delivery.finish", json.RawMessage(fmt.Sprintf(`{"generation":%q,"input_id":%q,"outcome":"outcome_unknown"}`, a.state.generation, input)))
	if err == nil {
		t.Fatal("old lease proof falsely recorded")
	}
	o.mu.Lock()
	ready = o.nativeReadyLocked()
	o.mu.Unlock()
	if !ready {
		t.Fatal("settled old lease blocked replacement indefinitely")
	}
}

func TestCopilotStoppingBootstrapRetryIsDefiniteBoundedAndCancellable(t *testing.T) {
	for _, test := range []struct {
		name     string
		err      error
		handle   string
		attempts int
	}{
		{"stopping", &roomAPIError{status: 503, code: "server_stopping"}, "", 5},
		{"uncertain", errors.New("connection reset"), "", 1},
		{"terminal", localroom.ErrNotEnrolled, "", 1},
		{"handle", &roomAPIError{status: 503, code: "server_stopping"}, "handle", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := 0
			_, _, err := bootstrapCopilotWithStoppingRetry(context.Background(), func(context.Context) (*http.Client, bootstrapResponse, error) {
				n++
				return nil, bootstrapResponse{SessionHandle: test.handle}, test.err
			})
			if !errors.Is(err, test.err) || n != test.attempts {
				t.Fatalf("attempts=%d error=%v", n, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	_, _, err := bootstrapCopilotWithStoppingRetry(ctx, func(context.Context) (*http.Client, bootstrapResponse, error) {
		n++
		cancel()
		return nil, bootstrapResponse{}, &roomAPIError{status: 503, code: "server_stopping"}
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("cancelled retry: %d %v", n, err)
	}
	n = 0
	_, _, err = bootstrapCopilotWithStoppingRetry(context.Background(), func(context.Context) (*http.Client, bootstrapResponse, error) {
		n++
		if n == 1 {
			return nil, bootstrapResponse{}, &roomAPIError{status: 503, code: "server_stopping"}
		}
		return nil, bootstrapResponse{SessionHandle: "new"}, nil
	})
	if err != nil || n != 2 {
		t.Fatal(fmt.Sprint("stopping then success: ", n, " ", err))
	}
}

type ownerRoundTrip func(*http.Request) (*http.Response, error)

func (fn ownerRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestCopilotBridgeConcurrentCloseRetainsCleanupAndReportsItOnce(t *testing.T) {
	o := newBridgeOwner(context.Background(), Hello{SessionID: testCopilotSession})
	r, wire, _ := ownerRoom(o.ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	var deletes atomic.Int32
	r.session.client.Transport = ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodDelete {
			return wire.RoundTrip(req)
		}
		deletes.Add(1)
		close(entered)
		<-release
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"cleanup_failed"}}`))}, nil
	})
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
	o.decorate(first, false)
	o.decorate(second, false)
	if first["attachment_cleanup"] == nil || second["attachment_cleanup"] != nil || deletes.Load() != 1 {
		t.Fatalf("cleanup reporting repeated or missing: %#v %#v DELETEs=%d", first, second, deletes.Load())
	}
}

func TestCopilotBridgeCommittedSendSurvivesFenceAndCleanup(t *testing.T) {
	o := ownerFixture(t)
	r, wire, _ := ownerRoom(o.ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	r.session.client.Transport = ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		response, err := wire.RoundTrip(req)
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages" {
			close(entered)
			<-release
		}
		return response, err
	})
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	done := make(chan struct{})
	var result any
	var sendErr error
	go func() {
		defer close(done)
		result, sendErr = o.dispatch(context.Background(), "chat.send", instructionPayload("chat.send"))
	}()
	ownerAwait(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := o.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("in-flight send Close: %v", err)
	}
	close(release)
	ownerAwait(t, done)
	if sendErr != nil || result.(map[string]any)["message"] == nil {
		t.Fatalf("committed send outcome changed: %#v %v", result, sendErr)
	}
	if !r.isClosed() || r.connectedForTest() {
		t.Fatal("late success resurrected attachment")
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
		r, _, _ := ownerRoom(life)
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
	old, wire, _ := ownerRoom(o.ctx)
	var deletes atomic.Int32
	old.session.client.Transport = ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			deletes.Add(1)
		}
		return wire.RoundTrip(req)
	})
	var calls atomic.Int32
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { calls.Add(1); return old, nil }
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	o.mu.Lock()
	previous := o.active
	o.mu.Unlock()
	old.markFenced(localroom.ErrMemberDismissed)
	ownerAwait(t, previous.done) // only the lifetime watcher can retire it here
	_, err := o.dispatch(context.Background(), "chat.status", json.RawMessage(`{}`))
	if !errors.Is(err, localroom.ErrMemberDismissed) || calls.Load() != 1 {
		t.Fatalf("fenced attachment reused: %v calls=%d", err, calls.Load())
	}
	fresh, _, _ := ownerRoom(o.ctx)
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
	if !unchanged || fresh.isClosed() || deletes.Load() != 1 {
		t.Fatal("late old watcher took replacement ownership or repeated cleanup")
	}
}

func TestCopilotBridgeAlreadyFencedSetupReturnsAndCachesItsTypedRefusal(t *testing.T) {
	o := ownerFixture(t)
	r, _, _ := ownerRoom(o.ctx)
	r.markFenced(localroom.ErrMemberDismissed)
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

func TestCopilotBridgeExplicitInstructionReadIsSizeSafeAndConsumesOnlyOnSuccess(t *testing.T) {
	o := ownerFixture(t)
	r, wire, initial := ownerRoom(o.ctx)
	large := []instruction{{ChannelID: "chn_global", Revision: 2, Text: strings.Repeat("x", MaxBridgePayloadBytes)}}
	r.attachment.Instructions = large
	wire.instructions = large
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	_, err := o.dispatch(context.Background(), "chat.instructions", json.RawMessage(`{}`))
	if !errors.Is(err, errBridgeResponseTooLarge) || len(o.pendingInstructions) != 1 {
		t.Fatalf("oversized explicit read consumed context: %v", err)
	}
	wire.mu.Lock()
	wire.instructions = initial
	wire.mu.Unlock()
	value := ownerCall(t, o, "chat.instructions", json.RawMessage(`{}`))
	data, _ := json.Marshal(value)
	var presented publicAttachment
	if json.Unmarshal(data, &presented) != nil || !reflect.DeepEqual(presented.Instructions, initial) {
		t.Fatalf("full explicit context: %s", data)
	}
	if updates := decodedInstructionUpdates(t, ownerCall(t, o, "chat.send", instructionPayload("chat.send"))); len(updates) != 0 {
		t.Fatal("successfully read context repeated on send")
	}
}

func TestCopilotBridgeCommittedSendOverflowKeepsOwnerContextForTheNextResult(t *testing.T) {
	o := ownerFixture(t)
	r, wire, initial := ownerRoom(o.ctx)
	wire.sendPadding = strings.Repeat("p", MaxBridgePayloadBytes-80)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	value := ownerCall(t, o, "chat.send", instructionPayload("chat.send"))
	if value.(map[string]any)["message"] == nil || len(decodedInstructionUpdates(t, value)) != 0 || len(o.pendingInstructions) != 1 {
		t.Fatal("instruction overflow changed committed send or drained pending context")
	}
	if checkBridgeResponseSize(value) != nil {
		t.Fatal("original committed result was made oversized")
	}
	if updates := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); !reflect.DeepEqual(updates, initial) {
		t.Fatalf("retained context: %#v", updates)
	}
}

func TestCopilotBridgeOlderExplicitReadCannotConsumeANewerInstruction(t *testing.T) {
	o := ownerFixture(t)
	old := []instruction{{ChannelID: "chn_global", Text: "old", Revision: 1}}
	newer := []instruction{{ChannelID: "chn_global", Text: "newer", Revision: 2}}
	o.mu.Lock()
	o.syncInstructionsLocked(old)
	o.syncInstructionsLocked(newer)
	o.consumePresentedLocked(old)
	pending := append([]instruction(nil), o.pendingInstructions...)
	o.mu.Unlock()
	if !reflect.DeepEqual(pending, newer) {
		t.Fatalf("old read consumed newer update: %#v", pending)
	}
	value := map[string]any{}
	o.decorate(value, true)
	if !reflect.DeepEqual(decodedInstructionUpdates(t, value), newer) {
		t.Fatal("newer instruction was not presented later")
	}
}

func TestCopilotBridgeCloseBoundsItsWaitForOwnedNativeSettlement(t *testing.T) {
	o := ownerFixture(t)
	wire := &deliveryTransport{}
	r := deliveryTestRoom(wire)
	r.ctx, r.cancel = context.WithCancel(o.ctx)
	r.subject, r.attachment.NativeSubject = testCopilotSession, testCopilotSession
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	r.session.client.Transport = ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, ":finish") {
			close(entered)
			<-release
		}
		return wire.RoundTrip(req)
	})
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	ownerCall(t, o, "delivery.claim", json.RawMessage(`{}`))
	if err := a.state.beginEffect(r, a.state.generation, a.state.active.Input.ID); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		closed <- o.Close(ctx)
	}()
	ownerAwait(t, entered)
	select {
	case err := <-closed:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("pending settlement Close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close waited outside its context on a native proof request")
	}
	close(release)
	ownerAwait(t, a.done)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := o.Close(ctx); err != nil {
		t.Fatal(err)
	}
	wire.mu.Lock()
	count := wire.finishCalls
	outcome := wire.outcome
	wire.mu.Unlock()
	if count != 1 || outcome != "outcome_unknown" {
		t.Fatalf("shutdown proof: calls=%d outcome=%s", count, outcome)
	}
}

func TestCopilotRoomWorkersOutliveTheirSetupRequest(t *testing.T) {
	life, cancelLife := context.WithCancel(context.Background())
	setup, cancelSetup := context.WithCancel(context.Background())
	r, wire, _ := ownerRoom(life)
	r.session = roomSession{}
	entered := make(chan context.Context, 1)
	client := &http.Client{Transport: ownerRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/session/agent-status" {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		if req.URL.Path == "/v1/events" {
			select {
			case entered <- req.Context():
			default:
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return wire.RoundTrip(req)
	})}
	r.bootstrapSession = func(context.Context) (*http.Client, bootstrapResponse, error) {
		value := bootstrapResponse{SessionHandle: "new"}
		value.Member.ID = "mem_00000000000000000000000008"
		value.Member.AuthorityEpoch = 1
		return client, value, nil
	}
	t.Cleanup(func() {
		cancelSetup()
		cancelLife()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Errorf("worker cleanup: %v", err)
		}
	})
	if err := r.initialize(setup); err != nil {
		t.Fatal(err)
	}
	var worker context.Context
	select {
	case worker = <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("event worker did not start")
	}
	cancelSetup()
	select {
	case <-worker.Done():
		t.Fatal("successful Room worker used the ended setup context")
	case <-time.After(30 * time.Millisecond):
	}
	cancelLife()
	ownerAwait(t, worker.Done())
}
