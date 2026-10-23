//go:build acceptance

package at185

import (
	"sync/atomic"
	"testing"
)

// The real server still supplies the page; the fault relay replaces the first
// successful response with one 503 and forwards all later requests unchanged.
func (r *room) interceptInbox() *atomic.Int32 {
	p := r.faultProxy()
	p.rejectFirst = true
	return &p.reads
}

func TestFailedContentReadFallsBackWithoutConsumingMailOrStartingLoop(t *testing.T) {
	r := newRoom(t)
	reads := r.interceptInbox()
	h := r.join("18500009-0000-4000-8000-000000000009", true)
	const failedBody = "AT185_READ_REFUSED_BODY"
	first := r.send(h.member, failedBody, "urgent")
	hintOnly(t, h.wake(), failedBody)
	if n := reads.Load(); n != 1 {
		t.Fatalf("fault fixture did not observe one content fetch: %d", n)
	}
	stillUnread(t, r, h, first)
	h.quiet()
	if n := reads.Load(); n != 1 {
		t.Fatalf("content failure caused an extra background read: %d", n)
	}
	const laterBody = "AT185_READ_RECOVERY_BODY"
	later := r.send(h.member, laterBody, "urgent")
	containsAll(t, h.wake(), first, failedBody, later, laterBody)
	stillUnread(t, r, h, first, later)
	h.ack(first, later)
}

func TestRetiredNativeSessionReceivesNoNewWakeAndMailRemainsDiscoverable(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	const subject = "18500010-0000-4000-8000-000000000010"
	h := r.join(subject, true)
	// Prevent automatic bootstrap from replacing the retired logical session
	// during this old-generation observation. A later fresh connector is allowed.
	p.mu.Lock()
	p.blockAgentBootstrap = true
	p.mu.Unlock()
	handle := r.operator()
	path := "/v1/members/" + h.member
	member := r.api("GET", path, nil, handle)
	r.api("POST", path+":detach-current-session", map[string]any{"expected_revision": member["revision"]}, handle)
	id := r.send(h.member, "AT185 after native session retirement", "urgent")
	h.quiet()
	if p.blockedBootstraps.Load() == 0 {
		t.Fatal("FIXTURE: old-generation observation did not isolate an attempted automatic reattach")
	}
	stillUnread(t, r, h, id)
	_ = h.session.Close()
	_ = h.listener.Close()
	p.mu.Lock()
	p.blockAgentBootstrap = false
	p.mu.Unlock()
	// A fresh controlled native process may reattach the same enrolled subject;
	// discoverability is asserted via an explicit inbox read, without promising
	// that best-effort native delivery must replay the covered old wake.
	resumed := r.join(subject, true)
	if resumed.member != h.member {
		t.Fatalf("native restart changed member: %s -> %s", h.member, resumed.member)
	}
	containsAll(t, resumed.inbox(), id, "AT185 after native session retirement")
	resumed.ack(id)
	if state := r.state(id, resumed.member); state.State != "acknowledged" {
		t.Fatalf("reattached acknowledgement failed: %+v", state)
	}
}
