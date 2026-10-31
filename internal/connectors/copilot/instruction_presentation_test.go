package copilot

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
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
	policy       *connectorchat.RoomInstructions
	policyReads  int
	onInbox      func()
	onFence      func()
	mailPaused   bool
}

func (transport *instructionTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	transport.calls++
	status := http.StatusOK
	var value any = map[string]any{}
	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/v1/snapshot":
		value = map[string]any{"members": []map[string]any{{"id": "mem_00000000000000000000000008", "mail_paused": transport.mailPaused, "membership": "active", "kind": "agent"}}, "through_sequence": 1, "send_wait_timeout_ms": 1000, "cohorts": []map[string]any{{"channel_id": "chn_00000000000000000000000040", "member_ids": []string{"mem_00000000000000000000000008"}}}, "instructions": transport.instructions}
		if transport.policy != nil {
			value.(map[string]any)["room_instructions"] = transport.policy
		}
	case request.Method == http.MethodGet && request.URL.Path == "/v1/room/instructions":
		transport.policyReads++
		value = transport.policy
	case request.Method == http.MethodGet && request.URL.Path == "/v1/members/mem_00000000000000000000000008/delivery-fence":
		if transport.onFence != nil {
			transport.onFence()
		}
		value = map[string]any{"fence": map[string]string{"state": "released"}}
	case request.Method == http.MethodGet && request.URL.Path == "/v1/members/mem_00000000000000000000000008/inbox":
		if transport.onInbox != nil {
			transport.onInbox()
		}
		value = map[string]any{"messages": []any{}, "notices": []any{}, "has_more": false, "next_after_sequence": 0, "unread_total": 1, "unread_priority": 0, "unread_notices": 0}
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

// ownerWithRoom installs one transport-backed room as the owner's only
// attachment.
func ownerWithRoom(t *testing.T) (*bridgeOwner, *copilotRoom, *instructionTransport, []instruction) {
	t.Helper()
	o := ownerFixture(t)
	r, wire, initial := ownerRoom(t, o.ctx)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return r, nil }
	return o, r, wire, initial
}

func TestCopilotInstructionChangesAndRemovalArePresentedOnce(t *testing.T) {
	o, _, wire, initial := ownerWithRoom(t)
	if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); !reflect.DeepEqual(got, initial) {
		t.Fatalf("initial context=%+v", got)
	}
	for _, current := range [][]instruction{
		{{ChannelID: "chn_00000000000000000000000040", Text: "", Revision: 2}},
		nil,
	} {
		wire.mu.Lock()
		wire.instructions = current
		wire.mu.Unlock()
		want := current
		if current == nil {
			// A removal carries the channel's last revision.
			want = []instruction{{ChannelID: "chn_00000000000000000000000040", Revision: 2, Removed: true}}
		}
		if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); !reflect.DeepEqual(got, want) {
			t.Fatalf("updates=%+v, want %+v", got, want)
		}
		if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); len(got) != 0 {
			t.Fatalf("change repeated: %+v", got)
		}
	}
}

func TestCopilotExplicitInstructionReadPresentsCurrentContext(t *testing.T) {
	o, _, _, initial := ownerWithRoom(t)
	for range 2 {
		text, _ := ownerCall(t, o, "chat.instructions", json.RawMessage(`{}`)).(string)
		for _, instruction := range initial {
			if !strings.Contains(text, instruction.Text) {
				t.Fatalf("explicit context=%q", text)
			}
		}
	}
	if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.send", instructionPayload("chat.send"))); len(got) != 0 {
		t.Fatalf("explicitly shown context repeated: %+v", got)
	}
}

func TestCopilotConcurrentResultsConsumeOneInstructionBatch(t *testing.T) {
	o, _, _, initial := ownerWithRoom(t)
	start := make(chan struct{})
	results := make(chan Frame, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			results <- encodeBridgeResult(Frame{ID: "first", Method: "chat.status", Payload: instructionPayload("chat.status")}, o.dispatch, context.Background())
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
		var text string
		if err := json.Unmarshal(result.Payload, &text); err != nil {
			t.Fatal(err)
		}
		if got := decodedInstructionUpdates(t, text); len(got) != 0 {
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

// A closed attachment is retired, never reopened: its setup is refused and
// no request reaches the room.
func TestCopilotClosedRoomRejectsFirstSendWithoutReattachment(t *testing.T) {
	o, r, wire, _ := ownerWithRoom(t)
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	wire.mu.Lock()
	calls := wire.calls
	wire.mu.Unlock()
	for _, method := range []string{"chat.send", "chat.status"} {
		if _, err := o.dispatch(context.Background(), method, instructionPayload(method)); err == nil {
			t.Fatalf("%s reopened a closed room", method)
		}
	}
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if wire.calls != calls {
		t.Fatalf("closed room made %d requests", wire.calls-calls)
	}
}

// A pending update too large for a result waits, and a newer change to the
// same channel replaces it rather than queueing behind it.
func TestCopilotWithheldInstructionUpdateCoalescesWithANewerChange(t *testing.T) {
	o, _, wire, _ := ownerWithRoom(t)
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`)) // the initial context
	wire.mu.Lock()
	wire.instructions = []instruction{{ChannelID: "chn_00000000000000000000000040", Text: strings.Repeat("x", MaxBridgePayloadBytes), Revision: 2}}
	wire.mu.Unlock()
	if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); len(got) != 0 {
		t.Fatal("an oversized update was presented")
	}
	o.mu.Lock()
	withheld := len(o.pendingInstructions)
	o.mu.Unlock()
	if withheld != 1 {
		t.Fatalf("an oversized update was dropped: pending=%d", withheld)
	}
	newer := []instruction{{ChannelID: "chn_00000000000000000000000040", Text: "newer", Revision: 3}}
	wire.mu.Lock()
	wire.instructions = newer
	wire.mu.Unlock()
	if got := decodedInstructionUpdates(t, ownerCall(t, o, "chat.status", json.RawMessage(`{}`))); !reflect.DeepEqual(got, newer) {
		t.Fatalf("withheld update did not coalesce with the newer one: %+v", got)
	}
	o.mu.Lock()
	pending := len(o.pendingInstructions)
	o.mu.Unlock()
	if pending != 0 {
		t.Fatal("presented update stayed pending")
	}
}

// A completed send can wait to present while its attachment is replaced. Its
// stale snapshot must not replace the current attachment's instructions.
func TestCopilotRetiredResultKeepsReplacementInstructions(t *testing.T) {
	o, _, _, _ := ownerWithRoom(t)
	ownerCall(t, o, "chat.status", json.RawMessage(`{}`))
	newer := []instruction{{ChannelID: "chn_00000000000000000000000040", Revision: 2, Text: "replacement guidance"}}
	fresh := newTransportRoom(t, &instructionTransport{instructions: newer}, sharedRoomOptions{lifetime: o.ctx, instructions: newer})
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	decorate := o.toolPresentation.decorate
	o.toolPresentation.decorate = func(value any) {
		decorate(value)
		close(paused)
		<-release
	}
	result := make(chan error, 1)
	go func() {
		_, err := o.dispatch(context.Background(), "chat.send", instructionPayload("chat.send"))
		result <- err
	}()
	ownerAwait(t, paused)
	o.mu.Lock()
	o.retireLocked(o.active)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) { return fresh, nil }
	o.mu.Unlock()
	a, err := o.borrow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.operations.Done()
	unblock()
	if err := <-result; err != nil {
		t.Fatalf("completed retired send: %v", err)
	}
	o.mu.Lock()
	o.toolPresentation.mu.Lock()
	got := append([]instruction(nil), o.currentInstructions...)
	o.toolPresentation.mu.Unlock()
	o.mu.Unlock()
	if !reflect.DeepEqual(got, newer) {
		t.Fatalf("retired result replaced current instructions: got=%+v want=%+v", got, newer)
	}
}
