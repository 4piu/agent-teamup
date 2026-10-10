package copilot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type instructionTransport struct {
	mu           sync.Mutex
	instructions []instruction
	failSend     bool
	sendPadding  string
	calls        int
}

func (transport *instructionTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	transport.calls++
	status := http.StatusOK
	var value any = map[string]any{}
	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/v1/snapshot":
		value = map[string]any{"through_sequence": 1, "send_wait_timeout_ms": 1000, "cohorts": []map[string]any{{"channel_id": "chn_global", "member_ids": []string{"mem_00000000000000000000000008"}}}, "instructions": transport.instructions}
	case request.Method == http.MethodPost && request.URL.Path == "/v1/messages":
		if transport.failSend {
			status, value = http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "test_failure"}}
		} else {
			value = map[string]any{"message": map[string]string{"id": "msg_sent"}}
			if transport.sendPadding != "" {
				value.(map[string]any)["padding"] = transport.sendPadding
			}
		}
	case request.Method == http.MethodPut && request.URL.Path == "/v1/members/mem_00000000000000000000000008/inbox-cursor":
		value = map[string]int{"through_sequence": 0}
	case request.Method == http.MethodDelete && request.URL.Path == "/v1/session":
		status = http.StatusNoContent
	default:
		status = http.StatusNotFound
		value = map[string]any{"error": map[string]string{"code": "not_found"}}
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
}

func instructionRoom(t *testing.T) (*copilotRoom, *instructionTransport, []instruction) {
	t.Helper()
	initial := []instruction{{ChannelID: "chn_global", Text: "Use exact evidence.", Revision: 1}}
	transport := &instructionTransport{instructions: append([]instruction(nil), initial...)}
	room := newTransportRoom(t, transport, sharedRoomOptions{instructions: initial})
	return room, transport, initial
}

func instructionPayload(method string) json.RawMessage {
	switch method {
	case "chat.send":
		return json.RawMessage(`{"idempotency_key":"first-send","channel_id":"chn_global","recipient_member_ids":["mem_human"],"text":"hello"}`)
	case "chat.acknowledge":
		return json.RawMessage(`{"through_sequence":0}`)
	default:
		return json.RawMessage(`{}`)
	}
}

func decodedInstructionUpdates(t *testing.T, value any) []instruction {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Updates []instruction `json:"instruction_updates"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result.Updates
}

func TestCopilotFirstResultPresentsInstructionsWithoutPriorRead(t *testing.T) {
	for _, first := range []string{"chat.status", "chat.send", "chat.acknowledge"} {
		t.Run(first, func(t *testing.T) {
			room, transport, initial := instructionRoom(t)
			state := newBridgeState()
			// Hook onboarding and the extension's hidden budget call are not
			// ordinary tool results and must leave context pending.
			for _, private := range []string{"chat.onboard", "chat.instruction_updates", "chat.send_budget"} {
				if _, err := dispatchBridgeRequest(context.Background(), room, state, private, instructionPayload(private)); err != nil {
					t.Fatal(err)
				}
			}
			transport.mu.Lock()
			transport.failSend = true
			transport.mu.Unlock()
			if _, err := dispatchBridgeRequest(context.Background(), room, state, "chat.send", instructionPayload("chat.send")); err == nil {
				t.Fatal("injected failed send succeeded")
			}
			transport.mu.Lock()
			transport.failSend = false
			transport.mu.Unlock()
			value, err := dispatchBridgeRequest(context.Background(), room, state, first, instructionPayload(first))
			if err != nil {
				t.Fatal(err)
			}
			if updates := decodedInstructionUpdates(t, value); !reflect.DeepEqual(updates, initial) {
				t.Fatalf("first result updates=%+v, want %+v", updates, initial)
			}
			value, err = dispatchBridgeRequest(context.Background(), room, state, "chat.send", instructionPayload("chat.send"))
			if err != nil || len(decodedInstructionUpdates(t, value)) != 0 {
				t.Fatalf("initial context repeated: %v %+v", err, value)
			}
		})
	}
}

func TestCopilotInstructionChangesAndRemovalArePresentedOnce(t *testing.T) {
	room, transport, _ := instructionRoom(t)
	room.presentPendingInstructions(map[string]any{})
	state := newBridgeState()
	for _, current := range [][]instruction{
		{{ChannelID: "chn_global", Text: "", Revision: 2}},
		nil,
	} {
		transport.mu.Lock()
		transport.instructions = current
		transport.mu.Unlock()
		value, err := dispatchBridgeRequest(context.Background(), room, state, "chat.status", instructionPayload("chat.status"))
		if err != nil {
			t.Fatal(err)
		}
		want := current
		if current == nil {
			want = []instruction{{ChannelID: "chn_global", Removed: true}}
		}
		if got := decodedInstructionUpdates(t, value); !reflect.DeepEqual(got, want) {
			t.Fatalf("updates=%+v, want %+v", got, want)
		}
		value, err = dispatchBridgeRequest(context.Background(), room, state, "chat.status", instructionPayload("chat.status"))
		if err != nil || len(decodedInstructionUpdates(t, value)) != 0 {
			t.Fatalf("change repeated: %v %+v", err, value)
		}
	}
}

func TestCopilotExplicitInstructionReadPresentsCurrentContext(t *testing.T) {
	room, _, initial := instructionRoom(t)
	state := newBridgeState()
	for range 2 {
		value, err := dispatchBridgeRequest(context.Background(), room, state, "chat.instructions", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := value.(publicAttachment).Instructions; !reflect.DeepEqual(got, initial) {
			t.Fatalf("explicit context=%+v", got)
		}
	}
	value, err := dispatchBridgeRequest(context.Background(), room, state, "chat.send", instructionPayload("chat.send"))
	if err != nil || len(decodedInstructionUpdates(t, value)) != 0 {
		t.Fatalf("explicitly shown context repeated: %v %+v", err, value)
	}
}

func TestCopilotConcurrentResultsConsumeOneInstructionBatch(t *testing.T) {
	room, _, initial := instructionRoom(t)
	state := newBridgeState()
	start := make(chan struct{})
	results := make(chan Frame, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			results <- handleBridgeRequest(context.Background(), room, state, Frame{ID: "first", Method: "chat.acknowledge", Payload: instructionPayload("chat.acknowledge")})
		}()
	}
	close(start)
	group.Wait()
	close(results)
	batches := 0
	for result := range results {
		if result.Error != nil {
			t.Fatalf("failed result: %+v", result.Error)
		}
		var value map[string]any
		if err := json.Unmarshal(result.Payload, &value); err != nil {
			t.Fatal(err)
		}
		if got := decodedInstructionUpdates(t, value); len(got) != 0 {
			batches++
			if !reflect.DeepEqual(got, initial) {
				t.Fatalf("context=%+v", got)
			}
		}
	}
	if batches != 1 {
		t.Fatalf("presented batches=%d", batches)
	}
}

func TestCopilotClosedRoomRejectsFirstSendWithoutReattachment(t *testing.T) {
	room, transport, _ := instructionRoom(t)
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	calls := transport.calls
	transport.mu.Unlock()
	for _, method := range []string{"chat.send", "chat.acknowledge", "chat.send_budget", "chat.status"} {
		if _, err := dispatchBridgeRequest(context.Background(), room, newBridgeState(), method, instructionPayload(method)); err == nil {
			t.Fatalf("%s reopened a closed room", method)
		}
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.calls != calls {
		t.Fatalf("closed room made %d requests", transport.calls-calls)
	}
}

func TestCopilotResponseConstructionFailureKeepsInstructionsPending(t *testing.T) {
	room, transport, initial := instructionRoom(t)
	large := []instruction{{ChannelID: "chn_global", Text: strings.Repeat("x", MaxBridgePayloadBytes), Revision: 2}}
	transport.instructions = large
	for _, method := range []string{"chat.status", "chat.instructions"} {
		frame := handleBridgeRequest(context.Background(), room, newBridgeState(), Frame{ID: "large", Method: method, Payload: json.RawMessage(`{}`)})
		if method == "chat.instructions" {
			if frame.Error == nil || frame.Error.Code != "response_too_large" {
				t.Fatalf("explicit read result=%+v", frame)
			}
		} else if frame.Error != nil || strings.Contains(string(frame.Payload), "instruction_updates") {
			t.Fatalf("optional context changed status outcome: %+v", frame)
		}
		pending := pendingInstructionsOf(room)
		if !reflect.DeepEqual(pending, large) {
			t.Fatalf("oversized %s consumed pending context", method)
		}
	}
	transport.instructions = initial
	frame := handleBridgeRequest(context.Background(), room, newBridgeState(), Frame{ID: "small", Method: "chat.status", Payload: json.RawMessage(`{}`)})
	if frame.Error != nil {
		t.Fatalf("bounded successor failed: %+v", frame.Error)
	}
	var value map[string]any
	if err := json.Unmarshal(frame.Payload, &value); err != nil {
		t.Fatal(err)
	}
	if got := decodedInstructionUpdates(t, value); !reflect.DeepEqual(got, initial) {
		t.Fatalf("successor context=%+v", got)
	}
}

func TestCopilotContextOverflowDoesNotChangeCommittedSendOutcome(t *testing.T) {
	room, transport, initial := instructionRoom(t)
	// The operation result fits on its own, but not with the context batch.
	base := map[string]any{"message": map[string]string{"id": "msg_sent"}, "padding": "", "idempotency_key": "first-send"}
	encoded, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	transport.sendPadding = strings.Repeat("x", MaxBridgePayloadBytes-1-len(encoded))
	frame := handleBridgeRequest(context.Background(), room, newBridgeState(), Frame{ID: "send", Method: "chat.send", Payload: instructionPayload("chat.send")})
	if frame.Error != nil {
		t.Fatalf("committed send reported failure: %+v", frame.Error)
	}
	var value map[string]any
	if err := json.Unmarshal(frame.Payload, &value); err != nil {
		t.Fatal(err)
	}
	if value["message"] == nil || value["idempotency_key"] != "first-send" || value["instruction_updates"] != nil {
		t.Fatalf("operation receipt changed: keys=%v", value["idempotency_key"])
	}
	pending := pendingInstructionsOf(room)
	if !reflect.DeepEqual(pending, initial) {
		t.Fatalf("context lost: %+v", pending)
	}
	frame = handleBridgeRequest(context.Background(), room, newBridgeState(), Frame{ID: "ack", Method: "chat.acknowledge", Payload: instructionPayload("chat.acknowledge")})
	if frame.Error != nil {
		t.Fatalf("small successor failed: %+v", frame.Error)
	}
	if err := json.Unmarshal(frame.Payload, &value); err != nil {
		t.Fatal(err)
	}
	if got := decodedInstructionUpdates(t, value); !reflect.DeepEqual(got, initial) {
		t.Fatalf("successor context=%+v", got)
	}
}

func TestCopilotWithheldInstructionUpdateCoalescesWithANewerChange(t *testing.T) {
	room, transport, _ := instructionRoom(t)
	room.takeInstructionUpdate()
	room.mu.Lock()
	room.pendingInstructions = nil
	room.mu.Unlock()
	transport.mu.Lock()
	transport.instructions = []instruction{{ChannelID: "chn_global", Text: strings.Repeat("x", MaxBridgePayloadBytes), Revision: 2}}
	transport.mu.Unlock()
	if err := room.refreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	withheld := map[string]any{"accepted": true}
	room.presentPendingInstructions(withheld)
	if withheld["instruction_updates"] != nil || len(pendingInstructionsOf(room)) != 1 {
		t.Fatal("an oversized update was presented or dropped")
	}
	newer := []instruction{{ChannelID: "chn_global", Text: "newer", Revision: 3}}
	transport.mu.Lock()
	transport.instructions = newer
	transport.mu.Unlock()
	if err := room.refreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	presented := map[string]any{"accepted": true}
	room.presentPendingInstructions(presented)
	if got := decodedInstructionUpdates(t, presented); !reflect.DeepEqual(got, newer) {
		t.Fatalf("withheld update did not coalesce with the newer one: %+v", got)
	}
	if len(pendingInstructionsOf(room)) != 0 {
		t.Fatal("presented update stayed pending")
	}
}
