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

func TestReconnectableRoomErrorClassification(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want bool
	}{
		"transport":          {err: errors.New("broken pipe"), want: true},
		"unauthorized":       {err: &roomAPIError{status: http.StatusUnauthorized}, want: true},
		"server unavailable": {err: &roomAPIError{status: http.StatusServiceUnavailable}, want: true},
		"bad request":        {err: &roomAPIError{status: http.StatusBadRequest}, want: false},
		"oversized response": {err: errRoomResponseTooLarge, want: false},
		"invalid response":   {err: errors.Join(errors.New("decode response"), errRoomResponseInvalid), want: false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := reconnectableRoomError(test.err); got != test.want {
				t.Fatalf("reconnectableRoomError(%v) = %t, want %t", test.err, got, test.want)
			}
		})
	}
}

func TestRoomTransportErrorDoesNotExposePrivateCause(t *testing.T) {
	cause := errors.New("dial unix /private/project/socket: refused")
	failure := &roomTransportError{cause: cause}
	if failure.Error() != "Teamup API transport failed" {
		t.Fatalf("transport error = %q", failure.Error())
	}
	if !errors.Is(failure, cause) {
		t.Fatal("transport error did not retain its internal cause")
	}
}

func TestInstructionUpdatesCoalesceToChangedMarker(t *testing.T) {
	room := &copilotRoom{attachment: attachment{Instructions: []instruction{{ChannelID: "channel-1", Text: "old", Revision: 1}}}}
	for revision := int64(2); revision < 10_000; revision++ {
		room.recordInstructionChangesLocked([]instruction{{ChannelID: "channel-1", Text: "replacement", Revision: revision}})
		room.attachment.Instructions = []instruction{{ChannelID: "channel-1", Text: "replacement", Revision: revision}}
	}
	if !room.takeInstructionUpdate() {
		t.Fatal("instruction revisions did not set the changed marker")
	}
	if room.takeInstructionUpdate() {
		t.Fatal("instruction changed marker was not consumed")
	}
	if len(room.pendingInstructions) != 1 || room.pendingInstructions[0].Revision != 9999 {
		t.Fatalf("unread revisions were not coalesced to current settings: %+v", room.pendingInstructions)
	}
	room.recordInstructionChangesLocked(nil)
	if !room.takeInstructionUpdate() {
		t.Fatal("cohort removal did not set the changed marker")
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
			room := deliveryTestRoom(transport)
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
	room := deliveryTestRoom(transport)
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
	room.mu.Lock()
	room.session.generation++
	room.mu.Unlock()
	if err := state.finish(context.Background(), room, nativeFinishInput{
		Generation: state.generation, InputID: active.Input.ID,
		Outcome: "succeeded", NativeMessageID: "late-native-receipt",
	}); err == nil || !strings.Contains(err.Error(), "originating Copilot logical session retired") {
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
	preEffectRoom := deliveryTestRoom(preEffectTransport)
	preEffectState := newBridgeState()
	if _, err := preEffectState.claim(context.Background(), preEffectRoom); err != nil {
		t.Fatal(err)
	}
	preEffectActive := preEffectState.active
	preEffectRoom.mu.Lock()
	preEffectRoom.session.generation++
	preEffectRoom.mu.Unlock()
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
		room := deliveryTestRoom(transport)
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
		room := deliveryTestRoom(transport)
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
	room := &copilotRoom{
		attachment: attachment{MemberID: "mem_00000000000000000000000008", AuthorityEpoch: 1},
		session: roomSession{
			client: &http.Client{Transport: failingDeliveryTransport{}}, handle: "stale-handle", generation: 7,
		},
		projectRoot: "/must-not-be-ensured-by-background-delivery",
	}
	if _, err := newBridgeState().claim(context.Background(), room); err == nil || err.Error() != "Teamup API transport failed" {
		t.Fatalf("background claim error = %v", err)
	}
	if generation := room.currentSession().generation; generation != 7 {
		t.Fatalf("background claim replaced logical session generation: %d", generation)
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
	room := deliveryTestRoom(transport)
	at := time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC)
	room.status = nativeStatus{availability: "available", workState: "working", observedAt: at}
	var fresh map[string]any
	if err := json.Unmarshal(room.agentStatusBody(at.Add(time.Second)), &fresh); err != nil {
		t.Fatal(err)
	}
	support := fresh["native_support"].(map[string]any)
	if support["queue"] != true || support["steer"] != false || fresh["status"] != "busy" || fresh["methods"] != nil {
		t.Fatalf("fresh status = %#v", fresh)
	}
	var stale map[string]any
	if err := json.Unmarshal(room.agentStatusBody(at.Add(roomStatusFreshness)), &stale); err != nil {
		t.Fatal(err)
	}
	if stale["status"] != "unknown" || stale["observed_at"] != nil {
		t.Fatalf("stale status = %#v", stale)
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
		room.mu.RLock()
		got := room.status.reasonCode
		room.mu.RUnlock()
		if got != reason {
			t.Fatalf("%s reason = %q, want %q", errorType, got, reason)
		}
	}
	room.mu.RLock()
	errorEvidence := room.status.observedAt
	room.mu.RUnlock()
	if err := room.observeNativeSignal(context.Background(), "idle", "", at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	room.mu.RLock()
	retained := room.status
	room.mu.RUnlock()
	if retained.availability != "unavailable" || retained.reasonCode != "rate_limited" || retained.workState != "idle" || !retained.observedAt.Equal(errorEvidence) {
		t.Fatalf("idle cleared unavailable evidence: %+v", retained)
	}
	if err := room.observeNativeSignal(context.Background(), "working", "", at.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	room.mu.RLock()
	recovered := room.status
	room.mu.RUnlock()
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

func deliveryTestRoom(transport *deliveryTransport) *copilotRoom {
	return &copilotRoom{
		attachment: attachment{MemberID: "mem_00000000000000000000000008", AuthorityEpoch: 1},
		session:    roomSession{client: &http.Client{Transport: transport}, handle: "test-handle", generation: 1},
		status:     nativeStatus{availability: "unknown", workState: "unknown", observedAt: time.Now().UTC()},
	}
}
