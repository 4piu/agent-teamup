package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInstructionUpdatesCoalesceToChangedMarker(t *testing.T) {
	room, transport, _ := instructionRoom(t)
	room.takeInstructionUpdate() // the initial context
	room.mu.Lock()
	room.pendingInstructions = nil
	room.mu.Unlock()
	for revision := int64(2); revision <= 50; revision++ {
		transport.mu.Lock()
		transport.instructions = []instruction{{ChannelID: "chn_global", Text: "replacement", Revision: revision}}
		transport.mu.Unlock()
		if err := room.refreshContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !room.takeInstructionUpdate() {
		t.Fatal("instruction revisions did not set the changed marker")
	}
	if room.takeInstructionUpdate() {
		t.Fatal("instruction changed marker was not consumed")
	}
	if pending := pendingInstructionsOf(room); len(pending) != 1 || pending[0].Revision != 50 {
		t.Fatalf("unread revisions were not coalesced to current settings: %+v", pending)
	}
	transport.mu.Lock()
	transport.instructions = nil
	transport.mu.Unlock()
	if err := room.refreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !room.takeInstructionUpdate() {
		t.Fatal("instruction removal did not set the changed marker")
	}
	if pending := pendingInstructionsOf(room); len(pending) != 1 || !pending[0].Removed {
		t.Fatalf("removal did not replace the pending revision: %+v", pending)
	}
}

func TestCopilotNativeDeliveryBoundaries(t *testing.T) {
	tests := []struct {
		name          string
		begin         bool
		finish        *nativeFinishInput
		settle        bool
		finishStatus  int
		wantOutcome   string
		wantNativeID  string
		wantFinishErr bool
	}{
		{name: "pre-call failure", finish: &nativeFinishInput{Outcome: "failed"}, wantOutcome: "failed"},
		{name: "accepted receipt and lost private response", begin: true, finish: &nativeFinishInput{Outcome: "succeeded", NativeMessageID: "native-message-1"}, wantOutcome: "succeeded", wantNativeID: "native-message-1"},
		{name: "crash before receipt", begin: true, settle: true, wantOutcome: "outcome_unknown"},
		{name: "crash before effect fence", settle: true, wantOutcome: "failed"},
		{name: "dismissal fences result", begin: true, finish: &nativeFinishInput{Outcome: "succeeded", NativeMessageID: "native-message-2"}, finishStatus: http.StatusUnauthorized, wantNativeID: "native-message-2", wantFinishErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := &deliveryTransport{finishStatus: test.finishStatus}
			room := deliveryTestRoom(t, transport)
			state := newBridgeState()
			claimed, err := state.claim(context.Background(), room)
			if err != nil || claimed["input"] == nil {
				t.Fatalf("claim = %#v, %v", claimed, err)
			}
			active := state.active
			if test.begin {
				if err := state.beginEffect(room, state.generation, active.Input.ID); err != nil {
					t.Fatal(err)
				}
			}
			if test.finish != nil {
				test.finish.Generation, test.finish.InputID = state.generation, active.Input.ID
				err = state.finish(context.Background(), room, *test.finish)
				if (err != nil) != test.wantFinishErr {
					t.Fatalf("finish error = %v", err)
				}
			}
			if test.settle {
				state.settle(room)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			if test.wantOutcome != "" && transport.outcome != test.wantOutcome {
				t.Fatalf("outcome = %q, want %q", transport.outcome, test.wantOutcome)
			}
			if transport.nativeID != test.wantNativeID {
				t.Fatalf("native ID = %q, want %q", transport.nativeID, test.wantNativeID)
			}
			if test.name == "accepted receipt and lost private response" && state.active != nil {
				t.Fatal("committed success remained active after a hypothetically lost private response")
			}
			if test.name == "dismissal fences result" && state.active != nil {
				t.Fatal("dismissed delivery remained active")
			}
		})
	}
}

func TestCopilotDeliveryReplacementGenerationAndServerShutdownFence(t *testing.T) {
	transport := &deliveryTransport{finishStatus: http.StatusServiceUnavailable}
	room := deliveryTestRoom(t, transport)
	state := newBridgeState()
	if _, err := state.claim(context.Background(), room); err != nil {
		t.Fatal(err)
	}
	active := state.active
	if err := state.beginEffect(room, state.generation, active.Input.ID); err != nil {
		t.Fatal(err)
	}
	state.settle(room)
	if state.active == nil {
		t.Fatal("transient shutdown response incorrectly proved a terminal delivery")
	}
	replaceSession(t, room)
	if err := state.finish(context.Background(), room, nativeFinishInput{
		Generation: state.generation, InputID: active.Input.ID,
		Outcome: "succeeded", NativeMessageID: "late-native-receipt",
	}); err == nil || !strings.Contains(err.Error(), "must not be repeated") {
		t.Fatalf("late replacement-generation result = %v", err)
	}
	if state.nativePending() {
		t.Fatal("settled SDK receipt stayed locally pending after core proof failed")
	}
	transport.mu.Lock()
	transport.pending = false
	transport.mu.Unlock()
	if result, err := state.claim(context.Background(), room); err != nil || result["input"] != nil {
		t.Fatalf("claim after replacement generation = %#v, %v", result, err)
	}
	if state.active != nil {
		t.Fatal("replacement Teamup session did not fence the shutdown generation")
	}

	preEffectTransport := &deliveryTransport{}
	preEffectRoom := deliveryTestRoom(t, preEffectTransport)
	preEffectState := newBridgeState()
	if _, err := preEffectState.claim(context.Background(), preEffectRoom); err != nil {
		t.Fatal(err)
	}
	preEffectActive := preEffectState.active
	replaceSession(t, preEffectRoom)
	if err := preEffectState.beginEffect(preEffectRoom, preEffectState.generation, preEffectActive.Input.ID); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("replacement session entered native effect: %v", err)
	}
	if preEffectState.active != nil || preEffectState.effectStarted || preEffectState.terminal != nil {
		t.Fatalf("replacement session retained stale delivery state: %+v", preEffectState)
	}
}

func TestCopilotDeliveryLostStartAndFinishResponsesDoNotDuplicateEffect(t *testing.T) {
	t.Run("lost start response recovers exact input before native effect", func(t *testing.T) {
		transport := &deliveryTransport{startError: errors.New("lost start response")}
		room := deliveryTestRoom(t, transport)
		state := newBridgeState()
		if _, err := state.claim(context.Background(), room); err == nil {
			t.Fatal("lost start response was reported as a successful native claim")
		}
		transport.mu.Lock()
		outcome := transport.outcome
		transport.mu.Unlock()
		if outcome != "" || state.active == nil || state.effectStarted {
			t.Fatalf("lost start response outcome=%q active=%+v", outcome, state.active)
		}
		key := state.active.StartKey
		result, err := state.claim(context.Background(), room)
		if err != nil || result["input"] == nil || state.active.StartKey != key || state.effectStarted {
			t.Fatalf("lost start recovery=%#v active=%+v err=%v", result, state.active, err)
		}
	})

	t.Run("lost finish response retries terminal record only", func(t *testing.T) {
		transport := &deliveryTransport{finishFailures: 1}
		room := deliveryTestRoom(t, transport)
		state := newBridgeState()
		if _, err := state.claim(context.Background(), room); err != nil {
			t.Fatal(err)
		}
		active := state.active
		if err := state.beginEffect(room, state.generation, active.Input.ID); err != nil {
			t.Fatal(err)
		}
		finish := nativeFinishInput{
			Generation: state.generation, InputID: active.Input.ID,
			Outcome: "succeeded", NativeMessageID: "native-message-lost-response",
		}
		if err := state.finish(context.Background(), room, finish); err == nil || state.active == nil || state.terminal == nil {
			t.Fatalf("lost finish response err=%v active=%+v terminal=%+v", err, state.active, state.terminal)
		}
		result, err := state.claim(context.Background(), room)
		if err != nil || result["input"] != nil || state.active != nil {
			t.Fatalf("terminal retry result=%#v err=%v active=%+v", result, err, state.active)
		}
		transport.mu.Lock()
		defer transport.mu.Unlock()
		if transport.finishCalls != 2 || transport.outcome != "succeeded" || transport.nativeID != "native-message-lost-response" {
			t.Fatalf("terminal retries=%d outcome=%q native=%q", transport.finishCalls, transport.outcome, transport.nativeID)
		}
	})
}

func TestCopilotBackgroundDeliveryClaimDoesNotReattach(t *testing.T) {
	room := deliveryTestRoom(t, &deliveryTransport{})
	generation := room.SessionGeneration()
	setRoomTransport(t, room, failingDeliveryTransport{})
	if _, err := newBridgeState().claim(context.Background(), room); err == nil {
		t.Fatal("background claim hid a transport failure")
	}
	if room.SessionGeneration() != generation || fixtureOf(t, room).bootstrapCount() != 1 {
		t.Fatalf("background claim reattached: generation %d -> %d", generation, room.SessionGeneration())
	}
}

func TestRenderEnqueueMessageDoesNotDemandReply(t *testing.T) {
	message := connectorchat.DeliveryMessage{
		ID: "msg_peer", SenderMemberID: "mem_sender", ChannelID: "chn_global", Priority: "normal", RecipientIDs: []string{"mem_00000000000000000000000008"}, CreatedAt: time.Now().UTC(),
	}
	message.Content.Format = "text/plain"
	message.Content.Text = "C4_PEER_REPLY_OK"
	prompt, err := connectorchat.RenderDeliveryInput(connectorchat.DeliveryInput{ID: "inp_example", DeliveryCount: 1}, []connectorchat.InputMessage{{Index: 1, DeliveryID: "del_example", Message: message}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "does not itself require an acknowledgement or reply") ||
		!strings.Contains(prompt, "results, questions, or blockers") ||
		!strings.Contains(prompt, "Teamup tools with explicit recipients") {
		t.Fatalf("native prompt can induce an acknowledgement loop: %q", prompt)
	}
}

func TestCopilotStatusMethodAndReactiveFreshness(t *testing.T) {
	transport := &deliveryTransport{}
	room := deliveryTestRoom(t, transport)
	at := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	if err := room.observeNativeSignal(context.Background(), "working", "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	fresh := fixtureOf(t, room).lastStatus(t)
	support := fresh["native_support"].(map[string]any)
	if support["queue"] != true || support["steer"] != false || fresh["status"] != "busy" || fresh["methods"] != nil {
		t.Fatalf("fresh status = %#v", fresh)
	}
	room.mu.Lock()
	room.status = nativeStatus{availability: "available", workState: "working", observedAt: at}
	room.mu.Unlock()
	if busy := room.agentStatus(at.Add(time.Second)); busy.Status != "busy" || busy.ObservedAt == nil || !busy.ObservedAt.Equal(at) {
		t.Fatalf("fresh observation = %+v", busy)
	}
	if stale := room.agentStatus(at.Add(roomStatusFreshness)); stale.Status != "unknown" || stale.ObservedAt != nil {
		t.Fatalf("stale status = %+v", stale)
	}
	for _, mapping := range []struct{ errorType, reason string }{
		{errorType: "authentication", reason: "authentication_required"},
		{errorType: "authorization", reason: "authorization_required"},
		{errorType: "quota", reason: "quota_exhausted"},
		{errorType: "rate_limit", reason: "rate_limited"},
	} {
		errorType, reason := mapping.errorType, mapping.reason
		if err := room.observeNativeSignal(context.Background(), "error", errorType, at.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		room.mu.Lock()
		got := room.status.reasonCode
		room.mu.Unlock()
		if got != reason {
			t.Fatalf("%s reason = %q, want %q", errorType, got, reason)
		}
	}
	room.mu.Lock()
	errorEvidence := room.status.observedAt
	room.mu.Unlock()
	if err := room.observeNativeSignal(context.Background(), "idle", "", at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	retained := room.status
	room.mu.Unlock()
	if retained.availability != "unavailable" || retained.reasonCode != "rate_limited" || retained.workState != "idle" || !retained.observedAt.Equal(errorEvidence) {
		t.Fatalf("idle cleared unavailable evidence: %+v", retained)
	}
	if err := room.observeNativeSignal(context.Background(), "working", "", at.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	recovered := room.status
	room.mu.Unlock()
	if recovered.availability != "available" || recovered.reasonCode != "" || recovered.workState != "working" {
		t.Fatalf("healthy turn did not clear unavailable evidence: %+v", recovered)
	}
}

type failingDeliveryTransport struct{}

func (failingDeliveryTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial unix /private/teamup.sock: refused")
}

type deliveryTransport struct {
	mu             sync.Mutex
	pending        bool
	started        bool
	finishStatus   int
	startError     error
	finishFailures int
	finishCalls    int
	outcome        string
	nativeID       string
}

func (transport *deliveryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	status, body := http.StatusOK, `{}`
	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/v1/deliveries":
		body = `{"deliveries":[{"id":"del_native","message_id":"msg_native","recipient_member_id":"mem_00000000000000000000000008","priority":"normal","state":"pending","revision":1}]}`
	case request.Method == http.MethodPost && request.URL.Path == "/v1/session/delivery-inputs:start":
		if transport.started && !transport.pending {
			status = http.StatusNoContent
			body = ""
			break
		}
		transport.pending, transport.started = true, true
		if transport.startError != nil {
			err := transport.startError
			transport.startError = nil
			return nil, err
		}
		body = `{"input":{"id":"inp_native","recipient_member_id":"mem_00000000000000000000000008","kind":"backlog","priority":"normal","state":"executing","revision":1,"delivery_count":1,"created_at":"2026-10-02T12:00:00Z","receipt":null},"idempotency_replayed":false}`
	case request.Method == http.MethodGet && request.URL.Path == "/v1/delivery-inputs/inp_native/messages":
		body = `{"input_id":"inp_native","messages":[{"index":1,"delivery_id":"del_native","message":{"id":"msg_native","created_at":"2026-10-02T12:00:00Z","sender_member_id":"mem_sender","channel_id":"chn_global","priority":"normal","recipient_member_ids":["mem_00000000000000000000000008"],"content":{"format":"text/plain","text":"Do the next task."}}}],"next_after_index":null}`
	case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, ":finish"):
		transport.finishCalls++
		data, _ := io.ReadAll(request.Body)
		var finish connectorchat.FinishInputRequest
		_ = json.Unmarshal(data, &finish)
		transport.outcome = finish.Outcome
		if finish.NativeCorrelation != nil {
			transport.nativeID = *finish.NativeCorrelation
		}
		if transport.finishFailures > 0 {
			transport.finishFailures--
			return nil, errors.New("lost finish response")
		}
		if transport.finishStatus != 0 {
			status = transport.finishStatus
			body = `{"error":{"code":"server_stopping"}}`
			if status == http.StatusUnauthorized {
				body = `{"error":{"code":"stale_session"}}`
			}
		} else {
			result := connectorchat.FinishedInput{Input: connectorchat.DeliveryInput{ID: "inp_native", State: "finished", Receipt: &connectorchat.InputReceipt{Outcome: finish.Outcome, Boundary: finish.Boundary}}}
			encoded, _ := json.Marshal(result)
			body = string(encoded)
		}
	case request.Method == http.MethodPut && request.URL.Path == "/v1/session/agent-status":
	case request.Method == http.MethodDelete && request.URL.Path == "/v1/session":
		status, body = http.StatusNoContent, ""
	default:
		status = http.StatusNotFound
		body = `{"error":{"code":"not_found"}}`
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewBufferString(body)), Header: make(http.Header)}, nil
}

func deliveryTestRoom(t *testing.T, transport *deliveryTransport) *copilotRoom {
	t.Helper()
	return newTransportRoom(t, transport, sharedRoomOptions{})
}

// observeExpiring records a busy observation that expires after ttl and
// wakes the decay worker, as a signal would. A real signal cannot be
// backdated: an observation older than the current one is ignored.
func observeExpiring(room *copilotRoom, ttl time.Duration) {
	room.mu.Lock()
	room.status = nativeStatus{availability: "available", workState: "working", observedAt: time.Now().UTC().Add(ttl - roomStatusFreshness)}
	room.mu.Unlock()
	select {
	case room.statusWake <- struct{}{}:
	default:
	}
}

// waitStatus waits until the room has published a status of want.
func waitStatus(t *testing.T, room *copilotRoom, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for fixtureOf(t, room).lastStatus(t)["status"] != want {
		if time.Now().After(deadline) {
			t.Fatalf("status %q was not published: last %#v", want, fixtureOf(t, room).lastStatus(t))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCopilotStatusDecayIsKeptAcrossAFailedPublishAndReattach(t *testing.T) {
	transport := &deliveryTransport{}
	room := deliveryTestRoom(t, transport)
	observeExpiring(room, 300*time.Millisecond)
	if err := room.UpdateStatus(context.Background(), room.agentStatus(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, room, "busy")
	// The observation expires while the server is unreachable.
	setRoomTransport(t, room, ownerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/session/agent-status" {
			return nil, errors.New("server unreachable")
		}
		return transport.RoundTrip(r)
	}))
	waitStatus(t, room, "unknown")
	// The server returns; the dormant loop reattaches and republishes.
	fixture := fixtureOf(t, room)
	setRoomTransport(t, room, transport)
	published := fixture.statusCount()
	waitFor(t, "reattachment", func() bool { return room.Connected() && fixture.statusCount() > published })
	if last := fixture.lastStatus(t); last["status"] != "unknown" {
		t.Fatalf("reattach republished an expired observation: %#v", last)
	}
}

func TestCopilotFreshSignalIsPublishedAfterARacingDecay(t *testing.T) {
	transport := &deliveryTransport{}
	room := deliveryTestRoom(t, transport)
	decaying, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	setRoomTransport(t, room, ownerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/session/agent-status" {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"status":"unknown"`) {
				select {
				case <-decaying:
				default:
					close(decaying)
				}
				<-release
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		return transport.RoundTrip(r)
	}))
	observeExpiring(room, 50*time.Millisecond)
	select {
	case <-decaying:
	case <-time.After(5 * time.Second):
		t.Fatal("the observation did not decay")
	}
	signalled := make(chan error, 1)
	go func() { signalled <- room.observeNativeSignal(context.Background(), "working", "", time.Now().UTC()) }()
	select {
	case err := <-signalled:
		t.Fatalf("a fresh signal published while the decay was publishing: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	once.Do(func() { close(release) })
	if err := <-signalled; err != nil {
		t.Fatal(err)
	}
	if last := fixtureOf(t, room).lastStatus(t); last["status"] != "busy" {
		t.Fatalf("the decay overwrote the fresh signal: %#v", last)
	}
}

func TestCopilotBackgroundOperationsArePassive(t *testing.T) {
	for _, method := range []string{"chat.onboard", "delivery.claim", "delivery.effect_started", "delivery.finish", "session.signal"} {
		if !passiveBridgeOperation(method) {
			t.Errorf("%s is not passive", method)
		}
	}
	for _, method := range []string{"chat.status", "chat.send", "chat.history", "chat.inbox", "chat.acknowledge", "chat.instructions", "chat.send_budget", "chat.leave"} {
		if passiveBridgeOperation(method) {
			t.Errorf("tool %s is passive", method)
		}
	}
}
