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
		value = map[string]any{"through_sequence": 1, "send_wait_timeout_ms": 1000, "cohorts": []map[string]any{{"channel_id": "chn_00000000000000000000000040", "member_ids": []string{"mem_00000000000000000000000008"}}}, "instructions": transport.instructions}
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
	initial := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "Use exact evidence.", Revision: 1}}
	transport := &instructionTransport{instructions: append([]instruction(nil), initial...)}
	room := newTransportRoom(t, transport, sharedRoomOptions{instructions: initial})
	return room, transport, initial
}

func instructionPayload(method string) json.RawMessage {
	switch method {
	case "chat.send":
		return json.RawMessage(`{"idempotency_key":"first-send","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_human"],"text":"hello"}`)
	default:
		return json.RawMessage(`{}`)
	}
}

// decodedInstructionUpdates reads the instruction changes a result carried:
// the text section of a rendered result, or a structured result's field.
func decodedInstructionUpdates(t *testing.T, value any) []instruction {
	t.Helper()
	if text, ok := value.(string); ok {
		_, section, found := strings.Cut(text, "\n\n# Channel instruction updates\n")
		if !found {
			return nil
		}
		section, _, _ = strings.Cut(section, "\n\n")
		var rendered []struct {
			ChannelID string `json:"channel_id"`
			State     string `json:"state"`
			Revision  int64  `json:"revision"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal([]byte(section), &rendered); err != nil {
			t.Fatalf("instruction updates %q: %v", section, err)
		}
		updates := make([]instruction, 0, len(rendered))
		for _, value := range rendered {
			updates = append(updates, instruction{ChannelID: value.ChannelID, Revision: value.Revision, Text: value.Text, Removed: value.State == "removed"})
		}
		return updates
	}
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
	for _, first := range []string{"chat.status", "chat.send"} {
		t.Run(first, func(t *testing.T) {
			room, transport, initial := instructionRoom(t)
			// Hook onboarding and the extension's hidden budget call are not
			// ordinary tool results and must leave context pending.
			for _, private := range []string{"chat.onboard", "chat.instruction_updates"} {
				if _, err := dispatchBridgeRequest(context.Background(), room, private, instructionPayload(private)); err != nil {
					t.Fatal(err)
				}
			}
			transport.mu.Lock()
			transport.failSend = true
			transport.mu.Unlock()
			if _, err := dispatchBridgeRequest(context.Background(), room, "chat.send", instructionPayload("chat.send")); err == nil {
				t.Fatal("injected failed send succeeded")
			}
			transport.mu.Lock()
			transport.failSend = false
			transport.mu.Unlock()
			value, err := dispatchBridgeRequest(context.Background(), room, first, instructionPayload(first))
			if err != nil {
				t.Fatal(err)
			}
			if updates := decodedInstructionUpdates(t, value); !reflect.DeepEqual(updates, initial) {
				t.Fatalf("first result updates=%+v, want %+v", updates, initial)
			}
			value, err = dispatchBridgeRequest(context.Background(), room, "chat.send", instructionPayload("chat.send"))
			if err != nil || len(decodedInstructionUpdates(t, value)) != 0 {
				t.Fatalf("initial context repeated: %v %+v", err, value)
			}
		})
	}
}

func TestCopilotInstructionChangesAndRemovalArePresentedOnce(t *testing.T) {
	room, transport, _ := instructionRoom(t)
	room.presentPendingInstructions(map[string]any{})
	for _, current := range [][]instruction{
		{{ChannelID: "chn_00000000000000000000000040", Text: "", Revision: 2}},
		nil,
	} {
		transport.mu.Lock()
		transport.instructions = current
		transport.mu.Unlock()
		value, err := dispatchBridgeRequest(context.Background(), room, "chat.status", instructionPayload("chat.status"))
		if err != nil {
			t.Fatal(err)
		}
		want := current
		if current == nil {
			want = []instruction{{ChannelID: "chn_00000000000000000000000040", Removed: true}}
		}
		if got := decodedInstructionUpdates(t, value); !reflect.DeepEqual(got, want) {
			t.Fatalf("updates=%+v, want %+v", got, want)
		}
		value, err = dispatchBridgeRequest(context.Background(), room, "chat.status", instructionPayload("chat.status"))
		if err != nil || len(decodedInstructionUpdates(t, value)) != 0 {
			t.Fatalf("change repeated: %v %+v", err, value)
		}
	}
}

func TestCopilotExplicitInstructionReadPresentsCurrentContext(t *testing.T) {
	room, _, initial := instructionRoom(t)
	for range 2 {
		value, err := dispatchBridgeRequest(context.Background(), room, "chat.instructions", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		text, _ := value.(string)
		for _, instruction := range initial {
			if !strings.Contains(text, instruction.Text) {
				t.Fatalf("explicit context=%q", text)
			}
		}
	}
	value, err := dispatchBridgeRequest(context.Background(), room, "chat.send", instructionPayload("chat.send"))
	if err != nil || len(decodedInstructionUpdates(t, value)) != 0 {
		t.Fatalf("explicitly shown context repeated: %v %+v", err, value)
	}
}

func TestCopilotConcurrentResultsConsumeOneInstructionBatch(t *testing.T) {
	room, _, initial := instructionRoom(t)
	start := make(chan struct{})
	results := make(chan Frame, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			results <- handleBridgeRequest(context.Background(), room, Frame{ID: "first", Method: "chat.status", Payload: instructionPayload("chat.status")})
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
	for _, method := range []string{"chat.send", "chat.status"} {
		if _, err := dispatchBridgeRequest(context.Background(), room, method, instructionPayload(method)); err == nil {
			t.Fatalf("%s reopened a closed room", method)
		}
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.calls != calls {
		t.Fatalf("closed room made %d requests", transport.calls-calls)
	}
}

// An explicit instruction read above the result budget returns the whole
// body marked oversized and consumes what it presented.
func TestCopilotOversizedExplicitInstructionReadIsWhole(t *testing.T) {
	room, transport, _ := instructionRoom(t)
	large := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: strings.Repeat("x", 100<<10), Revision: 2}}
	transport.mu.Lock()
	transport.instructions = large
	transport.mu.Unlock()
	frame := handleBridgeRequest(context.Background(), room, Frame{ID: "large", Method: "chat.instructions", Payload: json.RawMessage(`{}`)})
	var text string
	if frame.Error != nil || json.Unmarshal(frame.Payload, &text) != nil || !strings.Contains(text, "[oversized result") || !strings.Contains(text, large[0].Text) {
		t.Fatalf("explicit read result error=%+v", frame.Error)
	}
	if pending := pendingInstructionsOf(room); len(pending) != 0 {
		t.Fatalf("presented context stayed pending: %d", len(pending))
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
	frame := handleBridgeRequest(context.Background(), room, Frame{ID: "send", Method: "chat.send", Payload: instructionPayload("chat.send")})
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
	frame = handleBridgeRequest(context.Background(), room, Frame{ID: "ack", Method: "chat.status", Payload: instructionPayload("chat.status")})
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
	transport.instructions = []instruction{{ChannelID: "chn_00000000000000000000000040", Text: strings.Repeat("x", MaxBridgePayloadBytes), Revision: 2}}
	transport.mu.Unlock()
	if err := room.refreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	withheld := map[string]any{"accepted": true}
	room.presentPendingInstructions(withheld)
	if withheld["instruction_updates"] != nil || len(pendingInstructionsOf(room)) != 1 {
		t.Fatal("an oversized update was presented or dropped")
	}
	newer := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "newer", Revision: 3}}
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
