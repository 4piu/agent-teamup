//go:build acceptance

package at185

import "testing"

func TestPauseAfterSuccessfulFenceResponsePreventsStaleNativeHandover(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18500019-0000-4000-8000-000000000019", true)
	path := "/v1/members/" + h.member
	gate := p.hold(path+"/delivery-fence", true)
	defer gate.open()
	id := r.send(h.member, "AT185_FINAL_FENCE pause must suppress this native handover", "urgent")
	var served map[string]any
	decode(t, awaitGate(t, gate), &served)
	if _, ok := served["fence"].(map[string]any); !ok {
		t.Fatal("FIXTURE: did not hold a successful real delivery-fence response")
	}
	r.observeDurable("before-final-fence-pause")
	handle := r.operator()
	current := r.api("GET", path+"/delivery-fence", nil, handle)["fence"].(map[string]any)
	paused := r.api("POST", path+":fence-deliveries", map[string]any{"expected_revision": current["revision"], "operation_token": "at185-final-fence-pause"}, handle)["fence"].(map[string]any)
	gate.open()
	h.quiet()
	stillUnread(t, r, h, id)
	r.observeDurable("after-final-fence-pause")
	containsAll(t, h.inbox(), id)
	h.ack(id)
	r.api("POST", path+":release-deliveries", map[string]any{"expected_revision": paused["revision"], "operation_token": "at185-final-fence-pause"}, handle)
	const freshBody = "AT185_FINAL_FENCE fresh opportunity after release"
	fresh := r.send(h.member, freshBody, "urgent")
	containsAll(t, h.wake(), fresh, freshBody)
	h.ack(fresh)
}

func TestRetirementAfterSuccessfulFenceResponsePreventsStaleNativeHandover(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	const subject = "18500020-0000-4000-8000-000000000020"
	h := r.join(subject, true)
	gate := p.hold("/v1/members/"+h.member+"/delivery-fence", true)
	defer gate.open()
	const body = "AT185_FINAL_FENCE retirement must suppress stale handover"
	id := r.send(h.member, body, "urgent")
	var served map[string]any
	decode(t, awaitGate(t, gate), &served)
	if _, ok := served["fence"].(map[string]any); !ok {
		t.Fatal("FIXTURE: did not hold a successful real delivery-fence response")
	}
	r.observeDurable("before-final-fence-retirement")
	r.api("DELETE", "/v1/session", nil, p.sessionHandle(t))
	gate.open()
	h.quiet()
	stillUnread(t, r, h, id)
	r.observeDurable("after-final-fence-retirement")
	_ = h.session.Close()
	_ = h.listener.Close()
	resumed := r.join(subject, true)
	if resumed.member != h.member {
		t.Fatalf("fresh connector changed member: %s -> %s", h.member, resumed.member)
	}
	containsAll(t, resumed.inbox(), id, body)
	resumed.ack(id)
}
