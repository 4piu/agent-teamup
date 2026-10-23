//go:build acceptance

package at185

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestHeldReadExpiresToSummaryWithoutRetryOrMailEffects(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18500031-0000-4000-8000-000000000031", true)
	gate := p.hold("*/inbox", false)
	defer gate.open()
	const body = "AT185_TIMEOUT full task survives read deadline"
	id := r.send(h.member, body, "urgent")
	containsAll(t, awaitGate(t, gate), id, body)
	// Leave the successful response withheld. The shipping connector's existing
	// request bound must expire; this test neither changes nor invents that bound.
	hintOnly(t, h.wake(), body)
	stillUnread(t, r, h, id)
	h.quiet()
	if n := p.reads.Load(); n != 1 {
		t.Fatalf("expired preparation performed %d requests", n)
	}
	gate.open()
	containsAll(t, h.inbox(), id, body)
	h.ack(id)
}

func TestLostAcknowledgementReplyKeepsDurablePerIDResultAndLaterMail(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18500030-0000-4000-8000-000000000030", true)
	const body = "AT185_LOST_ACK complete handled task"
	id := r.send(h.member, body, "urgent")
	containsAll(t, h.wake(), id, body)
	p.mu.Lock()
	p.dropAckReply = true
	p.mu.Unlock()
	data, err := json.Marshal(map[string]any{"ids": []string{id}})
	if err != nil {
		t.Fatal(err)
	}
	handle := p.sessionHandle(t)
	path := "/v1/members/" + h.member + "/inbox:acknowledge"
	status, _ := r.wireSocket(filepath.Join(r.root, "relay.sock"), "POST", path, "application/json", handle, "", bytes.NewReader(data))
	if status != 502 {
		t.Fatalf("FIXTURE: successful upstream acknowledgement was not followed by controlled reply loss: %d", status)
	}
	before := r.observeDurable("ack-reply-lost").mail(t, id, h.member)
	if before["state"] != "acknowledged" {
		t.Fatalf("upstream acknowledgement did not commit before reply loss: %+v", before)
	}
	later := r.send(h.member, "AT185_LOST_ACK later independent task", "low")
	status, out := r.wire("POST", path, "application/json", handle, "", bytes.NewReader(data))
	if status != 200 {
		t.Fatalf("explicit retry failed: %d %s", status, out)
	}
	after := r.observeDurable("ack-reply-retried").mail(t, id, h.member)
	for _, field := range []string{"state", "acknowledged_at_us", "acknowledged_by_session_id"} {
		if !reflect.DeepEqual(before[field], after[field]) {
			t.Fatalf("per-ID retry changed durable %s: before=%v after=%v", field, before[field], after[field])
		}
	}
	stillUnread(t, r, h, later)
	h.ack(later)
}

func TestEmptyAndIncompleteReadResponsesKeepSummaryAndDurableMail(t *testing.T) {
	for _, mode := range []string{"empty", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			r := newRoom(t)
			p := r.faultProxy()
			h := r.join("18500022-0000-4000-8000-000000000022", true)
			p.mu.Lock()
			p.transformInbox = func(raw []byte) ([]byte, error) {
				var page map[string]any
				if err := json.Unmarshal(raw, &page); err != nil {
					return nil, err
				}
				messages, ok := page["messages"].([]any)
				if !ok || len(messages) == 0 {
					return nil, fmt.Errorf("FIXTURE: real inbox did not supply a message before fault")
				}
				if mode == "empty" {
					page["messages"] = []any{}
					page["notices"] = []any{}
					page["has_more"] = false
					page["next_after_sequence"] = 0
					page["unread_total"] = 0
					page["unread_priority"] = 0
					page["unread_notices"] = 0
				} else {
					message, ok := messages[0].(map[string]any)
					if !ok {
						return nil, fmt.Errorf("FIXTURE: message is not an object")
					}
					content, ok := message["content"].(map[string]any)
					if !ok {
						return nil, fmt.Errorf("FIXTURE: content is not an object")
					}
					content["text"] = "AT185_INCOMPLETE_PROXY_PREFIX"
					message["complete"] = false
				}
				return json.Marshal(page)
			}
			p.mu.Unlock()
			const body = "AT185_FAULT_BODY full original task survives preparation"
			id := r.send(h.member, body, "urgent")
			hintOnly(t, h.wake(), body, "AT185_INCOMPLETE_PROXY_PREFIX")
			stillUnread(t, r, h, id)
			h.quiet()
			if n := p.reads.Load(); n != 1 {
				t.Fatalf("one preparation performed %d requests", n)
			}
			containsAll(t, h.inbox(), id, body)
			h.ack(id)
		})
	}
}

func TestConcurrentExplicitAckDoesNotConsumeLaterMailOrForbidStaleSnapshot(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18500023-0000-4000-8000-000000000023", true)
	gate := p.hold("*/inbox", false)
	defer gate.open()
	const oldBody = "AT185_CONCURRENT_ACK old complete task"
	old := r.send(h.member, oldBody, "urgent")
	containsAll(t, awaitGate(t, gate), old, oldBody)
	// A second HTTP connection explicitly acknowledges through the same actual
	// authorized recipient session while its preparation response is held.
	r.api("POST", "/v1/members/"+h.member+"/inbox:acknowledge", map[string]any{"ids": []string{old}}, p.sessionHandle(t))
	const laterBody = "AT185_CONCURRENT_ACK later independent task"
	later := r.send(h.member, laterBody, "low")
	gate.open()
	wake := h.wake()
	if strings.Contains(wake, later) || strings.Contains(wake, laterBody) {
		t.Fatalf("held snapshot mixed a later arrival: %s", wake)
	}
	// A stale snapshot may repeat the acknowledged item. Neither repetition nor
	// summary fallback may undo the explicit acknowledgement or consume later mail.
	if !strings.Contains(wake, oldBody) {
		hintOnly(t, wake, oldBody)
	}
	if state := r.state(old, h.member); state.State != "acknowledged" {
		t.Fatalf("completed concurrent ack lost: %+v", state)
	}
	stillUnread(t, r, h, later)
	const triggerBody = "AT185_CONCURRENT_ACK discovery trigger"
	trigger := r.send(h.member, triggerBody, "urgent")
	containsAll(t, h.wake(), later, laterBody, trigger, triggerBody)
	h.ack(old, later, trigger)
	stillAck := r.state(old, h.member)
	if stillAck.State != "acknowledged" {
		t.Fatalf("per-ID repeated ack changed state: %+v", stillAck)
	}
}

func TestInstructionUpdateDuringHeldReadRemainsForOrdinaryTool(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18500024-0000-4000-8000-000000000024", true)
	gate := p.hold("*/inbox", false)
	defer gate.open()
	const body = "AT185_POLICY_RACE complete task"
	id := r.send(h.member, body, "urgent")
	containsAll(t, awaitGate(t, gate), id, body)
	handle := r.operator()
	revision := r.api("GET", "/v1/room/instructions", nil, handle)["revision"]
	const instruction = "AT185_POLICY_RACE new room instruction must remain pending"
	r.api("PUT", "/v1/room/instructions", map[string]any{"expected_revision": revision, "text": instruction}, handle)
	gate.open()
	wake := h.wake()
	if strings.Contains(wake, instruction) {
		t.Fatalf("instruction injected into wake: %s", wake)
	}
	if strings.Contains(wake, body) {
		containsAll(t, wake, id, body)
	} else {
		hintOnly(t, wake, body)
	}
	// No public oracle proves when the event entered connector memory. Both
	// best-effort outcomes above are valid; the update must not be consumed.
	containsAll(t, h.call("status", map[string]any{"session_id": h.id}), instruction)
	stillUnread(t, r, h, id)
	h.ack(id)
}
